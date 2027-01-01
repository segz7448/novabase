// Package kms lets an external key manager protect the data key of each sealed
// file, as a seal.Wrapper. The manager's own key never leaves it.
//
// A key is named by a URI:
//
//	vault://<mount>/<key>                      HashiCorp Vault transit
//	aws-kms://<key or alias ARN>               AWS KMS
//	gcp-kms://projects/.../cryptoKeys/<name>   Google Cloud KMS
//	azure-kv://<vault host>/keys/<name>        Azure Key Vault (RSA key)
//
// Only the keys the owner configured are ever called: the key id written in a
// file can select among them but cannot name a new destination.
package kms

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/segz7448/novabase/tools/seal"
)

const (
	timeout   = 10 * time.Second
	cacheSize = 1024
	cacheLife = 5 * time.Minute
)

// provider is one configured key.
type provider interface {
	// wrap returns the id to store in the file and the wrapped key.
	wrap(ctx context.Context, dataKey, binding []byte) (string, []byte, error)
	// unwrap returns errOther when keyID is not this provider's key.
	unwrap(ctx context.Context, keyID string, wrapped, binding []byte) ([]byte, error)
}

var errOther = errors.New("kms: another key")

// client never follows a redirect, which would carry credentials elsewhere.
var client = &http.Client{
	Timeout:       timeout,
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
}

// endpoint accepts https, and plain http only on this machine.
func endpoint(raw string) (string, error) {
	u, err := url.Parse(strings.TrimRight(raw, "/"))
	if err != nil || u.Host == "" || u.User != nil {
		return "", fmt.Errorf("kms: %q is not a usable address", raw)
	}
	ip := net.ParseIP(u.Hostname())
	local := u.Hostname() == "localhost" || (ip != nil && ip.IsLoopback())
	if u.Scheme != "https" && !(u.Scheme == "http" && local) {
		return "", fmt.Errorf("kms: %q must use https", raw)
	}
	return u.String(), nil
}

// call sends a request and decodes the JSON answer. Error answers report the
// status only: a manager may echo what it was sent.
func call(req *http.Request, out any) error {
	res, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("kms: cannot reach %s: %w", req.URL.Host, errors.Unwrap(err))
	}
	defer res.Body.Close()
	body, err := io.ReadAll(io.LimitReader(res.Body, 64<<10))
	if err != nil {
		return fmt.Errorf("kms: reading the answer of %s: %w", req.URL.Host, err)
	}
	if res.StatusCode != http.StatusOK {
		return fmt.Errorf("kms: %s answered %d", req.URL.Host, res.StatusCode)
	}
	if err := json.Unmarshal(body, out); err != nil {
		return fmt.Errorf("kms: %s sent an unreadable answer", req.URL.Host)
	}
	return nil
}

func post(ctx context.Context, address string, body any, headers map[string]string, out any) error {
	data, err := json.Marshal(body)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, address, bytes.NewReader(data))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	return call(req, out)
}

// Keys wraps new data keys with the first external key, and opens files made
// by any configured key, external or local.
type Keys struct {
	primary provider
	others  []provider
	local   seal.Wrapper

	mu    sync.Mutex
	cache map[[32]byte]cached
}

type cached struct {
	key   []byte
	until time.Time
}

// New builds the keys from URIs and optional local keys. With no URI the local
// keys do the wrapping.
func New(uris []string, local seal.Wrapper) (*Keys, error) {
	if ring, ok := local.(*seal.LocalKeys); ok && ring == nil {
		local = nil
	}
	k := &Keys{local: local, cache: map[[32]byte]cached{}}
	for _, uri := range uris {
		p, err := open(uri)
		if err != nil {
			return nil, err
		}
		if k.primary == nil {
			k.primary = p
		}
		k.others = append(k.others, p)
	}
	if k.primary == nil && local == nil {
		return nil, errors.New("kms: no key given")
	}
	return k, nil
}

func open(uri string) (provider, error) {
	scheme, rest, ok := strings.Cut(uri, "://")
	if !ok || rest == "" {
		return nil, fmt.Errorf("kms: %q is not a key address", uri)
	}
	switch scheme {
	case "vault":
		return newVault(rest)
	case "aws-kms":
		return newAWS(rest)
	case "gcp-kms":
		return newGCP(rest)
	case "azure-kv":
		return newAzure(rest)
	}
	return nil, fmt.Errorf("kms: unknown key manager %q", scheme)
}

// Wrap implements seal.Wrapper.
func (k *Keys) Wrap(ctx context.Context, dataKey, header []byte) (string, []byte, error) {
	if k.primary == nil {
		return k.local.Wrap(ctx, dataKey, header)
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	return k.primary.wrap(ctx, dataKey, binding(header))
}

// Unwrap implements seal.Wrapper. Opened data keys are remembered for a few
// minutes so that reading a file often does not call the manager each time.
func (k *Keys) Unwrap(ctx context.Context, keyID string, wrapped, header []byte) ([]byte, error) {
	if strings.HasPrefix(keyID, "local-") || strings.HasPrefix(keyID, "pq-") {
		if k.local == nil {
			return nil, seal.ErrNoKey
		}
		return k.local.Unwrap(ctx, keyID, wrapped, header)
	}
	h := sha256.New()
	fmt.Fprintf(h, "%d:%s%d:%s%s", len(keyID), keyID, len(wrapped), wrapped, header)
	id := [32]byte(h.Sum(nil))
	k.mu.Lock()
	hit, ok := k.cache[id]
	k.mu.Unlock()
	if ok && time.Now().Before(hit.until) {
		return bytes.Clone(hit.key), nil
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	for _, p := range k.others {
		key, err := p.unwrap(ctx, keyID, wrapped, binding(header))
		if errors.Is(err, errOther) {
			continue
		}
		if err != nil {
			return nil, err
		}
		k.mu.Lock()
		if len(k.cache) >= cacheSize {
			clear(k.cache)
		}
		k.cache[id] = cached{bytes.Clone(key), time.Now().Add(cacheLife)}
		k.mu.Unlock()
		return key, nil
	}
	return nil, seal.ErrNoKey
}

// binding ties a wrapped key to the format and algorithm of its file.
func binding(header []byte) []byte {
	sum := sha256.Sum256(header)
	return sum[:]
}

var b64 = base64.StdEncoding

func env(name string) (string, error) {
	v := strings.TrimSpace(os.Getenv(name))
	if v == "" {
		return "", fmt.Errorf("kms: set %s", name)
	}
	return v, nil
}

// FromEnv builds the wrapper the owner configured: key files named by
// keyFileVar and external keys named by kmsVar, each comma separated. It
// returns nil when neither is set.
func FromEnv(keyFileVar, kmsVar string) (seal.Wrapper, error) {
	paths, uris := seal.SplitPaths(os.Getenv(keyFileVar)), seal.SplitPaths(os.Getenv(kmsVar))
	var local seal.Wrapper
	if len(paths) > 0 {
		ring, err := seal.LoadRing(paths, nil)
		if err != nil {
			return nil, err
		}
		local = ring
	}
	if len(uris) == 0 {
		return local, nil
	}
	return New(uris, local)
}

// Probe proves that the wrapper can protect a key and open it again.
func Probe(ctx context.Context, w seal.Wrapper) error {
	keys, ok := w.(*Keys)
	if !ok {
		return nil
	}
	want := make([]byte, 32)
	if _, err := rand.Read(want); err != nil {
		return err
	}
	header := []byte("novabase-probe")
	id, wrapped, err := keys.Wrap(ctx, want, header)
	if err != nil {
		return err
	}
	keys.mu.Lock()
	clear(keys.cache)
	keys.mu.Unlock()
	got, err := keys.Unwrap(ctx, id, wrapped, header)
	if err != nil {
		return err
	}
	if !bytes.Equal(got, want) {
		return errors.New("kms: the key manager did not return the key it was given")
	}
	return nil
}
