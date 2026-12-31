//go:build !linux && !darwin && !dragonfly && !freebsd && !netbsd && !openbsd && !windows

package recovery

import "os"

func lockOwnerFile(f *os.File, exclusive bool) error {
	// The SQLite write reservation still serializes writes. The bundled server
	// is supported on Linux, Windows and macOS; other builds have no file lease.
	return nil
}

func openOwnerLock(data string) (*os.File, error) {
	return openOwnerLockFile(data)
}
