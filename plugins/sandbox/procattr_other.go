//go:build !unix

package sandbox

import "os/exec"

// sandboxSupportedOS reports whether this platform can run the sandbox.
// bubblewrap and prlimit are Unix tools; non-Unix builds fail closed in
// Available before any command is started.
const sandboxSupportedOS = false

// configureSandboxProc is a no-op on unsupported platforms: Run fails closed
// in Available before a command is ever started, so no process-group or kill
// behavior is needed here.
func configureSandboxProc(cmd *exec.Cmd) {}
