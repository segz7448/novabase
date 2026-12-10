//go:build unix

package sandbox

import (
	"os/exec"
	"syscall"
	"time"
)

// sandboxSupportedOS reports whether this platform can run the sandbox.
// bubblewrap and prlimit are Unix tools; non-Unix builds fail closed.
const sandboxSupportedOS = true

// configureSandboxProc puts the prlimit/bwrap child in its own process group
// so the whole sandboxed process tree is killed on timeout, and bounds the
// wait for a killed tree to exit.
func configureSandboxProc(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.WaitDelay = 2 * time.Second
}
