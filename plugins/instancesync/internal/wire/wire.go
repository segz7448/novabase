// Package wire carries a complete staged Turbo Engine X100 replication window
// to a single configured peer. It does not listen on its own or decide schema,
// enrollment or projection. Only HTTPS with normal certificate verification
// should be used; credentials are never placed in URLs.
package wire

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/segz7448/novabase/plugins/instancesync/internal/pair"
)

const (
	Limit   = 16 << 20
	media   = "application/vnd.novabase.instance-window+json"
	Path    = "/api/novabase/instance-sync/v1/windows"
	HubPath = "/api/novabase/instance-sync/v2/windows"
)

var ErrPeerWindow = errors.New("peer rejected the replication window")

type Ack struct {
	Sender   string `json:"sender"`
	Epoch    string `json:"epoch"`
	Head     int64  `json:"head"`
	Replayed bool   `json:"replayed"`
}

type Receiver struct {
	Sender      string
	Epoch       string
	Secret      func() string
	Apply       func(context.Context, pair.Window) (bool, error)
	ReportError func(error)
}

func (r Receiver) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if req.Method != http.MethodPost {
		w.Header().Set("Allow", "POST")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if req.TLS == nil || r.Secret == nil || r.Apply == nil {
		http.Error(w, "replication is not available", http.StatusServiceUnavailable)
		return
	}
	expected := r.Secret()
	offered, ok := strings.CutPrefix(req.Header.Get("Authorization"), "Bearer ")
	if !ok || !validSecret(expected) || !validSecret(offered) {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	a, b := sha256.Sum256([]byte(expected)), sha256.Sum256([]byte(offered))
	if subtle.ConstantTimeCompare(a[:], b[:]) != 1 {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	if req.Header.Get("Content-Type") != media {
		http.Error(w, "unsupported media type", http.StatusUnsupportedMediaType)
		return
	}
	req.Body = http.MaxBytesReader(w, req.Body, Limit)
	var payload pair.Window
	if err := decode(req.Body, &payload); err != nil {
		var large *http.MaxBytesError
		if errors.As(err, &large) {
			http.Error(w, "replication window too large", http.StatusRequestEntityTooLarge)
			return
		}
		http.Error(w, "invalid replication window", http.StatusBadRequest)
		return
	}
	if payload.Sender != r.Sender || payload.Epoch != r.Epoch {
		http.Error(w, "unexpected replica identity or incarnation", http.StatusConflict)
		return
	}
	replayed, err := r.Apply(req.Context(), payload)
	if err != nil {
		if r.ReportError != nil {
			r.ReportError(err)
		}
		if errors.Is(err, ErrPeerWindow) {
			http.Error(w, "replication window rejected", http.StatusConflict)
		} else {
			http.Error(w, "replication window was not acknowledged", http.StatusServiceUnavailable)
		}
		return
	}
	w.Header().Set("Content-Type", media)
	_ = json.NewEncoder(w).Encode(Ack{payload.Sender, payload.Epoch, payload.Head, replayed})
}

// Sender uses one fixed HTTPS base address. Normal trust applies unless a
// caller supplies a configured transport, e.g. for a private CA or test lab.
type Sender struct {
	target string
	client *http.Client
	secret func() string
}

func NewSender(base string, secret func() string, transport http.RoundTripper) (*Sender, error) {
	return newSender(base, Path, secret, transport)
}

// NewHubSender uses the local slot's route on the authenticated direct peer.
func NewHubSender(base string, slot uint8, secret func() string, transport http.RoundTripper) (*Sender, error) {
	return newSender(base, HubPath+"/"+strconv.Itoa(int(slot)), secret, transport)
}

func newSender(base, path string, secret func() string, transport http.RoundTripper) (*Sender, error) {
	u, err := url.Parse(base)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.Opaque != "" || u.Fragment != "" || u.RawQuery != "" || u.ForceQuery || u.RawPath != "" || u.Path != "" && u.Path != "/" || secret == nil {
		return nil, errors.New("replication requires a fixed HTTPS origin and credential")
	}
	u.Path = path
	return &Sender{u.String(), &http.Client{Transport: transport, Timeout: 45 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}, secret}, nil
}

func (s *Sender) Deliver(ctx context.Context, w pair.Window) (Ack, error) {
	token := s.secret()
	if !validSecret(token) {
		return Ack{}, errors.New("replication credential missing or invalid")
	}
	body, err := json.Marshal(w)
	if err != nil {
		return Ack{}, err
	}
	if len(body) > Limit {
		return Ack{}, errors.New("replication window exceeds wire limit")
	}
	r, err := http.NewRequestWithContext(ctx, http.MethodPost, s.target, bytes.NewReader(body))
	if err != nil {
		return Ack{}, err
	}
	r.Header.Set("Authorization", "Bearer "+token)
	r.Header.Set("Content-Type", media)
	resp, err := s.client.Do(r)
	if err != nil {
		return Ack{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return Ack{}, fmt.Errorf("replication endpoint did not acknowledge (HTTP %d)", resp.StatusCode)
	}
	if resp.Header.Get("Content-Type") != media {
		return Ack{}, errors.New("invalid acknowledgment type")
	}
	reply, err := io.ReadAll(io.LimitReader(resp.Body, 4097))
	if err != nil {
		return Ack{}, err
	}
	if len(reply) > 4096 {
		return Ack{}, errors.New("acknowledgment exceeds wire limit")
	}
	var ack Ack
	if err := decode(bytes.NewReader(reply), &ack); err != nil {
		return Ack{}, err
	}
	if ack.Sender != w.Sender || ack.Epoch != w.Epoch || ack.Head != w.Head {
		return Ack{}, errors.New("acknowledgment does not identify the submitted window")
	}
	return ack, nil
}

func decode(r io.Reader, dst any) error {
	dec := json.NewDecoder(r)
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		return err
	}
	if err := dec.Decode(new(any)); !errors.Is(err, io.EOF) {
		if err == nil {
			return errors.New("expected one replication message")
		}
		return err
	}
	return nil
}

func validSecret(s string) bool {
	if len(s) < 43 || len(s) > 128 {
		return false
	}
	for _, c := range []byte(s) {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-' || c == '_') {
			return false
		}
	}
	return true
}

// ValidateCredentials rejects empty and reused credentials before the server
// starts participating. Operators must generate independent random tokens.
func ValidateCredentials(inbound, outbound string) error {
	if !validSecret(inbound) || !validSecret(outbound) || inbound == outbound {
		return errors.New("instance sync requires different random bearer credentials in each direction")
	}
	return nil
}
