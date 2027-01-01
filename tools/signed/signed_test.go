package signed

import (
	"bytes"
	"errors"
	"io"
	"path/filepath"
	"testing"
)

func TestSignVerifyAndEveryChange(t *testing.T) {
	dir := t.TempDir()
	content := bytes.Repeat([]byte("ledger "), 20000)
	for _, algorithm := range Algorithms() {
		path := filepath.Join(dir, algorithm)
		if err := Generate(path, algorithm); err != nil {
			t.Fatal(algorithm, err)
		}
		private, err := ReadKey(path)
		if err != nil {
			t.Fatal(algorithm, err)
		}
		public, err := ReadKey(path + ".pub")
		if err != nil {
			t.Fatal(algorithm, err)
		}
		if private.id != public.id {
			t.Fatal(algorithm, "ids differ")
		}
		if _, err := NewWriter(io.Discard, public); err == nil {
			t.Fatal("signed with a public key")
		}
		var out bytes.Buffer
		w, err := NewWriter(&out, private)
		if err != nil {
			t.Fatal(err)
		}
		w.Write(content)
		if err := w.Close(); err != nil {
			t.Fatal(algorithm, err)
		}
		data := out.Bytes()
		read := func(d []byte, keys ...*Key) ([]byte, error) {
			r, err := Open(bytes.NewReader(d), keys)
			if err != nil {
				return nil, err
			}
			return io.ReadAll(r)
		}
		if got, err := read(data, public); err != nil || !bytes.Equal(got, content) {
			t.Fatal(algorithm, err)
		}
		for _, at := range []int{6, 8, 5000, 8 + len(content), len(data) - 30, len(data) - 12, len(data) - 1} {
			bad := bytes.Clone(data)
			bad[at] ^= 1
			if _, err := read(bad, public); err == nil {
				t.Fatal(algorithm, "changed byte accepted", at)
			}
		}
		for _, cut := range []int{1, 40, len(data) - 20} {
			if _, err := read(data[:len(data)-cut], public); err == nil {
				t.Fatal(algorithm, "cut accepted", cut)
			}
		}
		other := filepath.Join(dir, algorithm+"-other")
		Generate(other, algorithm)
		stranger, _ := ReadKey(other + ".pub")
		if _, err := read(data, stranger); !errors.Is(err, ErrUnknownSigner) {
			t.Fatal("stranger", err)
		}
	}
	if err := Generate(filepath.Join(dir, "x"), "rsa"); err == nil {
		t.Fatal("unknown algorithm")
	}
}
