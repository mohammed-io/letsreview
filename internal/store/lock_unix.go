//go:build unix

package store

import (
	"os"
	"syscall"
)

// flockExclusive takes an exclusive, non-blocking POSIX flock on the lock
// file: the second opener fails immediately instead of waiting. darwin and
// linux are the release targets; the unix build tag covers them plus the
// other unix-likes.
func flockExclusive(f *os.File) error {
	return syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
}

// flockRelease drops the exclusive flock taken by flockExclusive.
func flockRelease(f *os.File) error {
	return syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
}
