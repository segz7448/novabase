//go:build linux || darwin || dragonfly || freebsd || netbsd || openbsd

package recovery

import (
	"os"

	"golang.org/x/sys/unix"
)

// openOwnerLock locks the data directory itself, so no writable parent is
// needed and every user of the deployment contends on the same lock.
func openOwnerLock(data string) (*os.File, error) {
	if err := os.MkdirAll(data, os.ModePerm); err != nil {
		return nil, err
	}
	return os.Open(data)
}

func lockOwnerFile(f *os.File, exclusive bool) error {
	mode := unix.LOCK_SH
	if exclusive {
		mode = unix.LOCK_EX
	}
	return unix.Flock(int(f.Fd()), mode|unix.LOCK_NB)
}
