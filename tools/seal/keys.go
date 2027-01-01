package seal

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

const localKeySize = 32

// LocalKeys holds the owner's own keys. The first one protects new files and
// all of them open old ones, which is how a key is rotated.
type LocalKeys struct {
	ids   []string
	aeads map[string]cipher.AEAD
}

// NewLocalKeys builds a ring from 32 byte keys.
func NewLocalKeys(keys ...[]byte) (*LocalKeys, error) {
	if len(keys) == 0 {
		return nil, errors.New("seal: no key given")
	}
	ring := &LocalKeys{aeads: map[string]cipher.AEAD{}}
	for _, key := range keys {
		if len(key) != localKeySize {
			return nil, errors.New("seal: a key is exactly 32 bytes")
		}
		id, err := hkdf.Key(sha256.New, key, nil, "novabase/seal/key-id", 8)
		if err != nil {
			return nil, err
		}
		wrap, err := hkdf.Key(sha256.New, key, nil, "novabase/seal/wrap", 32)
		if err != nil {
			return nil, err
		}
		block, err := aes.NewCipher(wrap)
		clear(wrap)
		if err != nil {
			return nil, err
		}
		aead, err := cipher.NewGCMWithRandomNonce(block)
		if err != nil {
			return nil, err
		}
		name := "local-" + hex.EncodeToString(id)
		ring.ids = append(ring.ids, name)
		ring.aeads[name] = aead
	}
	return ring, nil
}

// ReadKeyFile reads a key written as 64 hex characters or as 32 raw bytes.
func ReadKeyFile(path string) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("seal: cannot open the key file: %w", err)
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, errors.New("seal: the key file is not a regular file")
	}
	if runtime.GOOS != "windows" && info.Mode().Perm()&0o077 != 0 {
		return nil, fmt.Errorf("seal: %s can be read by other accounts; run chmod 600 on it", path)
	}
	data, err := io.ReadAll(io.LimitReader(f, 128))
	if err != nil {
		return nil, err
	}
	if len(data) == localKeySize {
		return data, nil
	}
	key, err := hex.DecodeString(strings.TrimSpace(string(data)))
	if err != nil || len(key) != localKeySize {
		return nil, errors.New("seal: the key file must hold 64 hex characters or 32 raw bytes")
	}
	return key, nil
}

// WriteKeyFile creates a new random key. It never replaces a file.
func WriteKeyFile(path string) error {
	key := make([]byte, localKeySize)
	if _, err := rand.Read(key); err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	_, err = f.WriteString(hex.EncodeToString(key) + "\n")
	return errors.Join(err, f.Sync(), f.Close())
}

// Wrap implements Wrapper with the first key.
func (l *LocalKeys) Wrap(_ context.Context, dataKey, header []byte) (string, []byte, error) {
	id := l.ids[0]
	return id, l.aeads[id].Seal(nil, nil, dataKey, append(append([]byte{}, header...), id...)), nil
}

// Unwrap implements Wrapper with whichever key made the file.
func (l *LocalKeys) Unwrap(_ context.Context, keyID string, wrapped, header []byte) ([]byte, error) {
	aead, ok := l.aeads[keyID]
	if !ok {
		return nil, ErrNoKey
	}
	key, err := aead.Open(nil, nil, wrapped, append(append([]byte{}, header...), keyID...))
	if err != nil {
		return nil, ErrDamaged
	}
	return key, nil
}

// LoadKeys reads a comma separated list of key files into a ring.
func LoadKeys(paths []string) (*LocalKeys, error) {
	var keys [][]byte
	defer func() {
		for _, k := range keys {
			clear(k)
		}
	}()
	for _, path := range paths {
		key, err := ReadKeyFile(path)
		if err != nil {
			return nil, err
		}
		keys = append(keys, key)
	}
	return NewLocalKeys(keys...)
}

// SplitPaths turns the value of a key file setting into paths.
func SplitPaths(value string) (out []string) {
	for _, p := range strings.Split(value, ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

// Within reports whether path is dir or lies below it, following links.
func Within(path, dir string) bool {
	resolve := func(p string) string {
		p, _ = filepath.Abs(p)
		if r, err := filepath.EvalSymlinks(p); err == nil {
			return r
		}
		return p
	}
	rel, err := filepath.Rel(resolve(dir), resolve(path))
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}
