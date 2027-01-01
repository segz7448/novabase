package seal

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/ericlagergren/aegis"
)

func ring(t testing.TB, n int) (*LocalKeys, [][]byte) {
	keys := make([][]byte, n)
	for i := range keys {
		keys[i] = make([]byte, 32)
		rand.Read(keys[i])
	}
	r, err := NewLocalKeys(keys...)
	if err != nil {
		t.Fatal(err)
	}
	return r, keys
}

func sealed(t testing.TB, a Algorithm, k Wrapper, plain []byte) []byte {
	var out bytes.Buffer
	w, err := NewWriter(context.Background(), &out, a, k)
	if err != nil {
		t.Fatal(err)
	}
	// uneven writes cross chunk boundaries
	for rest := plain; len(rest) > 0; {
		n := min(len(rest), 40000)
		if _, err := w.Write(rest[:n]); err != nil {
			t.Fatal(err)
		}
		rest = rest[n:]
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return out.Bytes()
}

func open(data []byte, k Wrapper) ([]byte, error) {
	r, err := NewReader(context.Background(), bytes.NewReader(data), k)
	if err != nil {
		return nil, err
	}
	return io.ReadAll(r)
}

func usable() (out []Algorithm) {
	for _, a := range Algorithms() {
		if Available(a) == nil {
			out = append(out, a)
		}
	}
	return out
}

// RFC 10032 appendix A.3, with the 128 bit tag.
func TestAEGIS256PublishedVectors(t *testing.T) {
	h := func(s string) []byte {
		b, err := hex.DecodeString(s)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	key := h("1001000000000000000000000000000000000000000000000000000000000000")
	iv := h("1000020000000000000000000000000000000000000000000000000000000000")
	a, err := aegis.New(key)
	if err != nil {
		t.Fatal(err)
	}
	long := "101112131415161718191a1b1c1d1e1f202122232425262728292a2b2c2d2e2f3031323334353637"
	for i, v := range []struct{ ad, msg, ct, tag string }{
		{"", "00000000000000000000000000000000", "754fc3d8c973246dcc6d741412a4b236", "3fe91994768b332ed7f570a19ec5896e"},
		{"", "", "", "e3def978a0f054afd1e761d7553afba3"},
		{"0001020304050607", "000102030405060708090a0b0c0d0e0f101112131415161718191a1b1c1d1e1f",
			"f373079ed84b2709faee373584585d60accd191db310ef5d8b11833df9dec711", "8d86f91ee606e9ff26a01b64ccbdd91d"},
		{"0001020304050607", "000102030405060708090a0b0c0d", "f373079ed84b2709faee37358458", "c60b9c2d33ceb058f96e6dd03c215652"},
		{"000102030405060708090a0b0c0d0e0f101112131415161718191a1b1c1d1e1f20212223242526272829", long,
			"57754a7d09963e7c787583a2e7b859bb24fa1e04d49fd550b2511a358e3bca252a9b1b8b30cc4a67", "ab8a7d53fd0e98d727accca94925e128"},
	} {
		got := a.Seal(nil, iv, h(v.msg), h(v.ad))
		if hex.EncodeToString(got) != v.ct+v.tag {
			t.Fatalf("vector %d: %x", i+1, got)
		}
		back, err := a.Open(nil, iv, got, h(v.ad))
		if err != nil || !bytes.Equal(back, h(v.msg)) {
			t.Fatalf("vector %d does not open: %v", i+1, err)
		}
		got[len(got)-1] ^= 1
		if _, err := a.Open(nil, iv, got, h(v.ad)); err == nil {
			t.Fatalf("vector %d opened with a wrong tag", i+1)
		}
	}
}

func TestRoundTripAndEveryKindOfDamage(t *testing.T) {
	keys, _ := ring(t, 1)
	for _, a := range usable() {
		for _, size := range []int{0, 1, chunkSize - 1, chunkSize, chunkSize + 1, 3 * chunkSize} {
			plain := make([]byte, size)
			rand.Read(plain)
			data := sealed(t, a, keys, plain)
			got, err := open(data, keys)
			if err != nil || !bytes.Equal(got, plain) {
				t.Fatal(a, size, err)
			}
			if size > 32 && bytes.Contains(data, plain[:32]) {
				t.Fatal(a, "plaintext in the output")
			}
		}
		plain := make([]byte, 3*chunkSize)
		data := sealed(t, a, keys, plain)
		body := len(data) - 3*(chunkSize+16)
		chunk := func(i int) []byte { return data[body+i*(chunkSize+16) : body+(i+1)*(chunkSize+16)] }
		join := func(parts ...[]byte) []byte { return bytes.Join(parts, nil) }
		damaged := map[string][]byte{
			"cut after a chunk":  data[:len(data)-(chunkSize+16)],
			"cut inside a chunk": data[:len(data)-5],
			"header only":        data[:body],
			"appended":           join(data, []byte{0}),
			"reordered":          join(data[:body], chunk(1), chunk(0), chunk(2)),
			"repeated":           join(data, chunk(2)),
		}
		for _, at := range []int{0, 8, 9, 12, body - 1, body, body + 70000, len(data) - 1} {
			changed := bytes.Clone(data)
			changed[at] ^= 1
			damaged["bit flip at "+string(rune('a'+len(damaged)))] = changed
		}
		for name, bad := range damaged {
			if _, err := open(bad, keys); err == nil {
				t.Fatal(a, name, "was accepted")
			}
		}
	}
}

func TestAlgorithmChangeAndKeyRotation(t *testing.T) {
	old, keys := ring(t, 1)
	plain := []byte("written before the owner changed anything")
	data := sealed(t, XChaCha20Poly1305, old, plain)

	_, fresh := ring(t, 1)
	rotated, err := NewLocalKeys(fresh[0], keys[0])
	if err != nil {
		t.Fatal(err)
	}
	if got, err := open(data, rotated); err != nil || !bytes.Equal(got, plain) {
		t.Fatal("old file does not open after rotation", err)
	}
	newer := sealed(t, AES256GCM, rotated, plain)
	if _, err := open(newer, old); !errors.Is(err, ErrNoKey) {
		t.Fatal("the retired key opened a new file", err)
	}
	h, err := ReadHeader(bytes.NewReader(newer))
	if err != nil || h.Algorithm != AES256GCM || h.KeyID != rotated.ids[0] {
		t.Fatal(h, err)
	}
}

func TestUnknownAlgorithm(t *testing.T) {
	keys, _ := ring(t, 1)
	if _, err := NewWriter(context.Background(), io.Discard, "rot13", keys); err == nil {
		t.Fatal("accepted")
	}
}

func TestKeyFiles(t *testing.T) {
	path := filepath.Join(t.TempDir(), "key")
	if err := WriteKeyFile(path); err != nil {
		t.Fatal(err)
	}
	first, err := ReadKeyFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := WriteKeyFile(path); err == nil {
		t.Fatal("a key file was replaced")
	}
	if again, _ := ReadKeyFile(path); !bytes.Equal(first, again) {
		t.Fatal("key changed")
	}
	if runtime.GOOS != "windows" {
		os.Chmod(path, 0o644)
		if _, err := ReadKeyFile(path); err == nil {
			t.Fatal("a readable key file was accepted")
		}
	}
	os.Chmod(path, 0o600)
	os.WriteFile(path, []byte("too short"), 0o600)
	if _, err := ReadKeyFile(path); err == nil {
		t.Fatal("a short key was accepted")
	}
}

func BenchmarkSeal(b *testing.B) {
	keys, _ := ring(b, 1)
	plain := make([]byte, 8<<20)
	for _, a := range usable() {
		b.Run(string(a), func(b *testing.B) {
			b.SetBytes(int64(len(plain)))
			for b.Loop() {
				w, err := NewWriter(context.Background(), io.Discard, a, keys)
				if err != nil {
					b.Fatal(err)
				}
				w.Write(plain)
				w.Close()
			}
		})
	}
}
