//go:build !(linux || darwin || dragonfly || freebsd || netbsd || openbsd)

package recovery

import (
	"errors"
	"os"
	"path/filepath"
)

// Directory locks are unavailable here, so the lock is a file beside the data
// directory.
func openOwnerLockFile(data string) (*os.File, error) {
	parent := filepath.Dir(data)
	if err := os.MkdirAll(parent, 0700); err != nil {
		return nil, err
	}
	path := filepath.Join(parent, "."+filepath.Base(data)+"-nova.lock")
	if st, err := os.Lstat(path); err == nil && !st.Mode().IsRegular() {
		return nil, errors.New("deployment lock is not a regular file")
	}
	return os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0600)
}
