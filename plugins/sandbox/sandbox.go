// Package sandbox runs shell commands for AI agents inside an operating system
// sandbox built on bubblewrap (bwrap) and prlimit. It never runs a command
// outside the sandbox: if bwrap is missing or the kernel refuses user
// namespaces, the call fails.
//
// Inside the sandbox a command gets
//
//   - new user, PID, IPC, UTS, cgroup and network namespaces (no network unless asked for)
//   - a read-only view of /usr and the system library and binary directories
//   - none of the host's /home, /etc, /root, /var, the NovaBase data directory or its secrets
//   - an empty writable /work and /tmp in memory, thrown away when the command ends
//   - no capabilities, a cleared environment, and a new session
//   - a CPU time limit, an address space limit, a file size limit, a wall-clock
//     timeout (whole process tree killed) and a 1 MiB output cap
//
// HTTP:
//
//	POST /api/novabase/sandbox/run   (superuser, or API key with the "sandbox" scope)
//	     {"argv":["sh","-c","echo hi"], "timeout":10, "network":false,
//	      "memory_mb":256, "cpu_seconds":10, "files":{"main.py":"print(1)"}}
//
// The MCP tool run_command calls the same code, so agent policies (see
// plugins/agentpolicy) can allow, deny or require approval for it.
package sandbox

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/segz7448/novabase/apis"
	"github.com/segz7448/novabase/core"
	"github.com/segz7448/novabase/plugins/apikeys"
	"github.com/segz7448/novabase/plugins/audit"
)

const outCap = 1 << 20

type Request struct {
	Argv       []string          `json:"argv"`
	Timeout    int               `json:"timeout"`     // seconds, default 10, max 60
	Network    bool              `json:"network"`     // default false
	MemoryMB   int               `json:"memory_mb"`   // address space, default 512, max 4096
	CPUSeconds int               `json:"cpu_seconds"` // default 10, max 60
	Files      map[string]string `json:"files"`       // written into /work before the command starts
}

type Result struct {
	ExitCode  int    `json:"exit_code"`
	Stdout    string `json:"stdout"`
	Stderr    string `json:"stderr"`
	TimedOut  bool   `json:"timed_out"`
	Truncated bool   `json:"truncated"`
	Ms        int64  `json:"ms"`
}

// Available reports whether sandboxing works on this machine.
func Available() error {
	if !sandboxSupportedOS {
		return errors.New("the command sandbox is only supported on Unix hosts (bubblewrap and prlimit)")
	}
	if runtime := os.Getenv("NB_SANDBOX_DISABLE"); runtime != "" {
		return errors.New("sandbox disabled by NB_SANDBOX_DISABLE")
	}
	if _, err := exec.LookPath("bwrap"); err != nil {
		return errors.New("bubblewrap (bwrap) is not installed on this server")
	}
	if _, err := exec.LookPath("prlimit"); err != nil {
		return errors.New("prlimit is not installed on this server")
	}
	out, err := exec.Command("bwrap", "--unshare-all", "--ro-bind", "/", "/", "--dev", "/dev", "--proc", "/proc", "true").CombinedOutput()
	if err != nil {
		return fmt.Errorf("the kernel does not allow unprivileged sandboxes here: %s", strings.TrimSpace(string(out)))
	}
	return nil
}

type capped struct {
	b   bytes.Buffer
	cut bool
}

func (c *capped) Write(p []byte) (int, error) {
	room := outCap - c.b.Len()
	if room <= 0 {
		c.cut = true
		return len(p), nil
	}
	if len(p) > room {
		c.b.Write(p[:room])
		c.cut = true
		return len(p), nil
	}
	return c.b.Write(p)
}

func clamp(v, def, max int) int {
	if v <= 0 {
		return def
	}
	if v > max {
		return max
	}
	return v
}

// Run executes req in the sandbox.
func Run(ctx context.Context, req Request) (*Result, error) {
	if len(req.Argv) == 0 || req.Argv[0] == "" {
		return nil, errors.New("argv is required")
	}
	if err := Available(); err != nil {
		return nil, err
	}
	timeout := time.Duration(clamp(req.Timeout, 10, 60)) * time.Second
	mem := int64(clamp(req.MemoryMB, 512, 4096)) << 20
	cpu := clamp(req.CPUSeconds, 10, 60)

	work, err := os.MkdirTemp("", "nb-sandbox-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(work)
	for name, content := range req.Files {
		clean := filepath.Clean(name)
		if filepath.IsAbs(clean) || strings.HasPrefix(clean, "..") || len(content) > 1<<20 {
			return nil, fmt.Errorf("bad file %q", name)
		}
		p := filepath.Join(work, clean)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			return nil, err
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			return nil, err
		}
	}

	args := []string{
		fmt.Sprintf("--cpu=%d", cpu), fmt.Sprintf("--as=%d", mem), "--fsize=" + fmt.Sprint(64<<20), "--core=0", "--",
		"bwrap", "--unshare-all", "--die-with-parent", "--new-session", "--cap-drop", "ALL", "--clearenv",
		"--setenv", "PATH", "/usr/local/bin:/usr/bin:/bin", "--setenv", "HOME", "/work", "--setenv", "LANG", "C.UTF-8",
		"--ro-bind", "/usr", "/usr",
	}
	for _, d := range []string{"bin", "sbin", "lib", "lib64", "lib32"} {
		if fi, err := os.Lstat("/" + d); err == nil && fi.Mode()&os.ModeSymlink != 0 {
			if t, err := os.Readlink("/" + d); err == nil {
				args = append(args, "--symlink", t, "/"+d)
			}
		} else if err == nil {
			args = append(args, "--ro-bind", "/"+d, "/"+d)
		}
	}
	if req.Network {
		args = append(args, "--share-net")
		if _, err := os.Stat("/etc/resolv.conf"); err == nil {
			args = append(args, "--ro-bind", "/etc/resolv.conf", "/etc/resolv.conf")
		}
	}
	args = append(args, "--proc", "/proc", "--dev", "/dev", "--tmpfs", "/tmp", "--bind", work, "/work", "--chdir", "/work")
	args = append(args, req.Argv...)

	cctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	cmd := exec.CommandContext(cctx, "prlimit", args...)
	// bwrap itself becomes PID 1 of the sandbox and its environment is readable at
	// /proc/1/environ from inside, so it must not inherit the server environment
	// (NB_SECRETS_KEY, API keys, ...). Give it only what it needs to run.
	cmd.Env = []string{"PATH=/usr/local/bin:/usr/bin:/bin"}
	// Process-group setup and kill behavior are platform specific; on
	// unsupported platforms Run fails closed in Available before this point.
	configureSandboxProc(cmd)
	var so, se capped
	cmd.Stdout, cmd.Stderr = &so, &se
	start := time.Now()
	runErr := cmd.Run()
	res := &Result{Stdout: so.b.String(), Stderr: se.b.String(), Truncated: so.cut || se.cut, Ms: time.Since(start).Milliseconds()}
	if cctx.Err() == context.DeadlineExceeded {
		res.TimedOut = true
	}
	var ee *exec.ExitError
	switch {
	case runErr == nil:
	case errors.As(runErr, &ee):
		res.ExitCode = ee.ExitCode()
		if res.ExitCode == -1 {
			res.ExitCode = 137
		}
	default:
		return nil, runErr
	}
	return res, nil
}

// MustRegister adds the HTTP endpoint.
func MustRegister(app core.App) {
	app.OnServe().BindFunc(func(e *core.ServeEvent) error {
		e.Router.POST("/api/novabase/sandbox/run", func(re *core.RequestEvent) error {
			caller, kind := "", ""
			if k := apikeys.FromRequest(re); k != nil && !re.HasSuperuserAuth() {
				if !k.Has("sandbox") {
					return re.ForbiddenError("This API key does not have the sandbox scope.", nil)
				}
				caller, kind = "key:"+k.ID, "apikey"
			} else if re.HasSuperuserAuth() {
				caller, kind = re.Auth.Id, "_superusers"
			} else {
				return re.UnauthorizedError("Superuser or an API key with the sandbox scope required.", nil)
			}
			var in Request
			if err := re.BindBody(&in); err != nil {
				return re.BadRequestError("Invalid body.", err)
			}
			res, err := Run(re.Request.Context(), in)
			if err != nil {
				return re.JSON(503, map[string]any{"status": 503, "message": "Sandbox: " + err.Error(), "data": map[string]any{}})
			}
			audit.Write(app, "create", "_sandbox", "", caller, kind, re.RealIP(), map[string]any{"argv": in.Argv, "network": in.Network, "exit_code": res.ExitCode, "timed_out": res.TimedOut})
			return re.JSON(200, res)
		}).Bind(apis.Gzip())
		return e.Next()
	})
}
