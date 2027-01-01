package sealedfs_test

import (
	"bytes"
	"context"
	"crypto/rand"
	"io"
	"os"
	"path/filepath"
	"testing"

	"github.com/segz7448/novabase/tools/filesystem"
	"github.com/segz7448/novabase/tools/seal"
	"github.com/segz7448/novabase/tools/sealedfs"
)

func open(t *testing.T, dir string, c *sealedfs.Cipher) *filesystem.System {
	fsys, err := filesystem.NewLocal(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { fsys.Close() })
	if c != nil {
		fsys.WrapDriver(c.Wrap)
	}
	return fsys
}

func keys(t *testing.T) *seal.LocalKeys {
	k := make([]byte, 32)
	rand.Read(k)
	ring, err := seal.NewLocalKeys(k)
	if err != nil {
		t.Fatal(err)
	}
	return ring
}

func content(t *testing.T, f *filesystem.System, key string) ([]byte, error) {
	r, err := f.GetReader(key)
	if err != nil {
		return nil, err
	}
	defer r.Close()
	return io.ReadAll(r)
}

func TestReadsFromAnyOffset(t *testing.T) {
	ring := keys(t)
	for _, algorithm := range seal.Algorithms() {
		if seal.Available(algorithm) != nil {
			continue
		}
		dir := t.TempDir()
		f := open(t, dir, &sealedfs.Cipher{Algorithm: algorithm, Keys: ring})
		for _, size := range []int{0, 1, seal.ChunkSize, seal.ChunkSize + 1, 3*seal.ChunkSize + 77} {
			plain := make([]byte, size)
			rand.Read(plain)
			if err := f.Upload(plain, "a/b"); err != nil {
				t.Fatal(err)
			}
			raw, _ := os.ReadFile(filepath.Join(dir, "a", "b"))
			if !seal.IsSealed(raw) || (size > 32 && bytes.Contains(raw, plain[:32])) {
				t.Fatal("stored in the clear")
			}
			attrs, err := f.Attributes("a/b")
			if err != nil || attrs.Size != int64(size) {
				t.Fatal(algorithm, size, attrs, err)
			}
			r, err := f.GetReader("a/b")
			if err != nil {
				t.Fatal(err)
			}
			if r.Size() != int64(size) {
				t.Fatal("size", r.Size(), size)
			}
			// forwards, backwards and across chunk edges
			for _, at := range []int{size, size - 1, 0, 1, seal.ChunkSize - 1, seal.ChunkSize, seal.ChunkSize + 1, 2*seal.ChunkSize + 5, 2} {
				if at < 0 || at > size {
					continue
				}
				if _, err := r.Seek(int64(at), io.SeekStart); err != nil {
					t.Fatal(err)
				}
				got, err := io.ReadAll(io.LimitReader(r, 70000))
				if err != nil || !bytes.Equal(got, plain[at:min(size, at+70000)]) {
					t.Fatal(algorithm, size, "offset", at, len(got), err)
				}
			}
			r.Close()
			if err := f.Copy("a/b", "a/copy"); err != nil {
				t.Fatal(err)
			}
			if got, err := content(t, f, "a/copy"); err != nil || !bytes.Equal(got, plain) {
				t.Fatal("copy", err)
			}
		}
	}
}

func TestOldPlainFilesDamageAndTurningItOff(t *testing.T) {
	dir := t.TempDir()
	ring := keys(t)
	plain := bytes.Repeat([]byte("customer record "), 10000)
	if err := open(t, dir, nil).Upload(plain, "old"); err != nil {
		t.Fatal(err)
	}
	on := open(t, dir, &sealedfs.Cipher{Algorithm: seal.AES256GCM, Keys: ring})
	if got, err := content(t, on, "old"); err != nil || !bytes.Equal(got, plain) {
		t.Fatal("a file from before encryption", err)
	}
	if err := on.Upload(plain, "new"); err != nil {
		t.Fatal(err)
	}
	sealed, _ := os.ReadFile(filepath.Join(dir, "new"))

	off := open(t, dir, &sealedfs.Cipher{Keys: ring})
	if got, err := content(t, off, "new"); err != nil || !bytes.Equal(got, plain) {
		t.Fatal("turned off, old key kept", err)
	}
	if err := off.Upload(plain, "after"); err != nil {
		t.Fatal(err)
	}
	if raw, _ := os.ReadFile(filepath.Join(dir, "after")); !bytes.Equal(raw, plain) {
		t.Fatal("encrypted although off")
	}
	// a copied ciphertext must not be uploadable and then handed back open
	if err := off.Upload(sealed, "smuggled"); err == nil {
		t.Fatal("accepted")
	}
	if ok, _ := off.Exists("smuggled"); ok {
		t.Fatal("a refused file was left behind")
	}
	// with encryption on, such an upload is just content
	if err := on.Upload(sealed, "wrapped"); err != nil {
		t.Fatal(err)
	}
	if got, err := content(t, on, "wrapped"); err != nil || !bytes.Equal(got, sealed) {
		t.Fatal("double wrap", err)
	}

	stranger := open(t, dir, &sealedfs.Cipher{Keys: keys(t)})
	if _, err := content(t, stranger, "new"); err == nil {
		t.Fatal("opened with another key")
	}
	for name, bad := range map[string][]byte{
		"flipped": func() []byte { b := bytes.Clone(sealed); b[len(b)/2] ^= 1; return b }(),
		"cut":     sealed[:len(sealed)-300],
		"header":  sealed[:20],
	} {
		if err := os.WriteFile(filepath.Join(dir, "new"), bad, 0o600); err != nil {
			t.Fatal(err)
		}
		if got, err := content(t, on, "new"); err == nil {
			t.Fatal(name, "was read", len(got))
		}
	}
}

func TestCancelledWriteLeavesNothing(t *testing.T) {
	dir := t.TempDir()
	on := open(t, dir, &sealedfs.Cipher{Algorithm: seal.XChaCha20Poly1305, Keys: keys(t)})
	ctx, cancel := context.WithCancel(context.Background())
	on.SetContext(ctx)
	w, err := on.NewWriter("half", nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write(make([]byte, 3*seal.ChunkSize)); err != nil {
		t.Fatal(err)
	}
	cancel()
	if err := w.Close(); err == nil {
		t.Fatal("committed")
	}
	entries, _ := os.ReadDir(dir)
	if len(entries) != 0 {
		t.Fatal("left behind", entries)
	}
}
