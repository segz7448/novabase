package recovery

import (
	"os"

	"golang.org/x/sys/windows"
)

func lockOwnerFile(f *os.File, exclusive bool) error {
	flags := uint32(windows.LOCKFILE_FAIL_IMMEDIATELY)
	if exclusive {
		flags |= windows.LOCKFILE_EXCLUSIVE_LOCK
	}
	return windows.LockFileEx(windows.Handle(f.Fd()), flags, 0, 1, 0, &windows.Overlapped{})
}

func openOwnerLock(data string) (*os.File, error) {
	return openOwnerLockFile(data)
}
