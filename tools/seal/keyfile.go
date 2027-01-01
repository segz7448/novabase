package seal

import (
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"os"
	"runtime"
	"strings"
)

const keyFilePrefix = "novabase-"

// WriteTypedKey writes a public key algorithm's key as one line of text. It
// never replaces a file; private ones are readable only by their owner.
func WriteTypedKey(path, kind, algorithm string, key []byte, private bool) error {
	mode := os.FileMode(0o644)
	if private {
		mode = 0o600
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(f, "%s%s %s %s\n", keyFilePrefix, kind, algorithm, base64.StdEncoding.EncodeToString(key))
	return errors.Join(err, f.Sync(), f.Close())
}

// ReadTypedKey reads a file made by WriteTypedKey. ok is false for a file of
// another form, such as a plain symmetric key.
func ReadTypedKey(path string) (kind, algorithm string, key []byte, ok bool, err error) {
	f, err := os.Open(path)
	if err != nil {
		return "", "", nil, false, fmt.Errorf("seal: cannot open the key file: %w", err)
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return "", "", nil, false, errors.New("seal: the key file is not a regular file")
	}
	data, err := io.ReadAll(io.LimitReader(f, 32<<10))
	if err != nil {
		return "", "", nil, false, err
	}
	rest, found := strings.CutPrefix(string(data), keyFilePrefix)
	if !found {
		return "", "", nil, false, nil
	}
	fields := strings.Fields(rest)
	if len(fields) != 3 {
		return "", "", nil, false, fmt.Errorf("seal: %s is not a readable key file", path)
	}
	if strings.HasSuffix(fields[0], "private") && runtime.GOOS != "windows" && info.Mode().Perm()&0o077 != 0 {
		return "", "", nil, false, fmt.Errorf("seal: %s can be read by other accounts; run chmod 600 on it", path)
	}
	if key, err = base64.StdEncoding.DecodeString(fields[2]); err != nil {
		return "", "", nil, false, fmt.Errorf("seal: %s is not a readable key file", path)
	}
	return fields[0], fields[1], key, true, nil
}
