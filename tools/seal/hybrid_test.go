package seal

import (
	"bytes"
	"crypto/tls"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestHybridRecipients(t *testing.T) {
	dir := t.TempDir()
	plain := bytes.Repeat([]byte("for the owner only "), 9000)
	for _, algorithm := range HybridAlgorithms() {
		path := filepath.Join(dir, algorithm)
		if err := GenerateHybridKey(path, algorithm); err != nil {
			t.Fatal(algorithm, err)
		}
		if err := GenerateHybridKey(path, algorithm); err == nil {
			t.Fatal("a key was replaced")
		}
		writer, err := LoadRing(nil, []string{path + ".pub"})
		if err != nil {
			t.Fatal(algorithm, err)
		}
		data := sealed(t, AES256GCM, writer, plain)
		// the machine that wrote it cannot read it
		if _, err := open(data, writer); err == nil || !strings.Contains(err.Error(), "private key") {
			t.Fatal(algorithm, err)
		}
		reader, err := LoadRing([]string{path}, nil)
		if err != nil {
			t.Fatal(err)
		}
		if got, err := open(data, reader); err != nil || !bytes.Equal(got, plain) {
			t.Fatal(algorithm, err)
		}
		both, err := LoadRing([]string{path}, []string{path + ".pub"})
		if err != nil {
			t.Fatal(err)
		}
		if got, err := open(data, both); err != nil || !bytes.Equal(got, plain) {
			t.Fatal("both halves", err)
		}
		other := filepath.Join(dir, algorithm+"-other")
		GenerateHybridKey(other, algorithm)
		stranger, _ := LoadRing([]string{other}, nil)
		if _, err := open(data, stranger); !errors.Is(err, ErrNoKey) {
			t.Fatal("another key", err)
		}
		h, _ := ReadHeader(bytes.NewReader(data))
		for _, at := range []int{len(h.raw) - 1, len(h.raw) - len(h.wrapped), 8} {
			bad := bytes.Clone(data)
			bad[at] ^= 1
			if _, err := open(bad, reader); err == nil {
				t.Fatal(algorithm, "changed header byte", at)
			}
		}
		if _, err := LoadRing([]string{path + ".pub"}, nil); err == nil {
			t.Fatal("a public key was taken as a key file")
		}
		os.Chmod(path, 0o644)
		if _, err := LoadRing([]string{path}, nil); err == nil {
			t.Fatal("a readable private key was accepted")
		}
		os.Chmod(path, 0o600)
	}
	if err := GenerateHybridKey(filepath.Join(dir, "x"), "rsa"); err == nil {
		t.Fatal("unknown algorithm")
	}
}

// NovaBase leaves the TLS key exchange to the Go defaults; this shows that
// they negotiate the post-quantum hybrid with the server's settings.
func TestDefaultTLSUsesAHybridKeyExchange(t *testing.T) {
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	server.TLS = &tls.Config{MinVersion: tls.VersionTLS12}
	server.StartTLS()
	defer server.Close()
	res, err := server.Client().Get(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.TLS.CurveID != tls.X25519MLKEM768 {
		t.Fatal(res.TLS.CurveID)
	}
}
