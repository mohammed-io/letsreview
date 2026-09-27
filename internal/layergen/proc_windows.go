//go:build windows

package layergen

import (
	"errors"
	"syscall"
)

// setProcessGroup is a no-op on windows: job objects are not wired up, so
// descendant cleanup is unavailable there.
func setProcessGroup(_ *syscall.SysProcAttr) {}

// killProcessGroup reports unsupported on windows; the fail-closed runner
// path surfaces this before launch rather than leaking descendants.
func killProcessGroup(pid int) error {
	return errors.New("process-group cleanup unsupported on windows")
}

// terminateProcessGroup mirrors killProcessGroup on windows: unsupported.
// exec's WaitDelay escalation falls back to the direct-child kill.
func terminateProcessGroup(pid int) error {
	return errors.New("process-group cleanup unsupported on windows")
}
