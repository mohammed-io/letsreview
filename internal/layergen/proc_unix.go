//go:build !windows

package layergen

import (
	"fmt"
	"syscall"
)

// setProcessGroup puts the child in its own process group so the whole
// descendant tree can be signalled together.
func setProcessGroup(sys *syscall.SysProcAttr) {
	sys.Setpgid = true
}

// killProcessGroup terminates the child's whole process group. Descendant
// cleanup matters: a cancelled pass must not leave orphaned harness
// processes running outside our timeout.
func killProcessGroup(pid int) error {
	if pid <= 0 {
		return fmt.Errorf("invalid pid %d", pid)
	}
	return syscall.Kill(-pid, syscall.SIGKILL)
}

// terminateProcessGroup asks the child's whole process group to exit
// gracefully (SIGTERM). Escalation to killProcessGroup is the caller's
// job (execBounded via cmd.WaitDelay).
func terminateProcessGroup(pid int) error {
	if pid <= 0 {
		return fmt.Errorf("invalid pid %d", pid)
	}
	return syscall.Kill(-pid, syscall.SIGTERM)
}
