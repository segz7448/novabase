package kms

import (
	"context"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"strings"
	"sync"

	"golang.org/x/oauth2"
	"golang.org/x/oauth2/clientcredentials"
	"golang.org/x/oauth2/jwt"
)

// token fetches and renews an OAuth access token.
type token struct {
	mu      sync.Mutex
	current *oauth2.Token
	fetch   func(context.Context) (*oauth2.Token, error)
}

func (t *token) header(ctx context.Context) (map[string]string, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if !t.current.Valid() {
		next, err := t.fetch(context.WithValue(ctx, oauth2.HTTPClient, client))
		if err != nil {
			// the library's error carries the server's whole answer
			return nil, errors.New("kms: signing in to the key manager was refused")
		}
		t.current = next
	}
	return map[string]string{"Authorization": "Bearer " + t.current.AccessToken}, nil
}

// gcpKMS signs in with the service account file in
// GOOGLE_APPLICATION_CREDENTIALS. NOVABASE_GCP_KMS_ENDPOINT overrides the address.
type gcpKMS struct {
	name, address string
	token         token
}

func newGCP(name string) (provider, error) {
	p := strings.Split(name, "/")
	if len(p) != 8 || p[0] != "projects" || p[2] != "locations" || p[4] != "keyRings" || p[6] != "cryptoKeys" {
		return nil, errors.New("kms: write a Google key as gcp-kms://projects/<p>/locations/<l>/keyRings/<r>/cryptoKeys/<k>")
	}
	address := os.Getenv("NOVABASE_GCP_KMS_ENDPOINT")
	if address == "" {
		address = "https://cloudkms.googleapis.com"
	}
	address, err := endpoint(address)
	if err != nil {
		return nil, err
	}
	file, err := env("GOOGLE_APPLICATION_CREDENTIALS")
	if err != nil {
		return nil, err
	}
	data, err := os.ReadFile(file)
	if err != nil {
		return nil, fmt.Errorf("kms: cannot read the Google credentials: %w", err)
	}
	var account struct {
		Type         string `json:"type"`
		ClientEmail  string `json:"client_email"`
		PrivateKey   string `json:"private_key"`
		PrivateKeyID string `json:"private_key_id"`
		TokenURI     string `json:"token_uri"`
	}
	if err := json.Unmarshal(data, &account); err != nil ||
		account.Type != "service_account" || account.ClientEmail == "" || account.PrivateKey == "" {
		return nil, errors.New("kms: GOOGLE_APPLICATION_CREDENTIALS is not a service account file")
	}
	if _, err := endpoint(account.TokenURI); err != nil {
		return nil, err
	}
	config := &jwt.Config{
		Email: account.ClientEmail, PrivateKey: []byte(account.PrivateKey), PrivateKeyID: account.PrivateKeyID,
		TokenURL: account.TokenURI, Scopes: []string{"https://www.googleapis.com/auth/cloudkms"},
	}
	g := &gcpKMS{name: name, address: address}
	g.token.fetch = func(ctx context.Context) (*oauth2.Token, error) { return config.TokenSource(ctx).Token() }
	return g, nil
}

func (g *gcpKMS) id() string { return "gcp:" + g.name }

func (g *gcpKMS) do(ctx context.Context, op string, body map[string]string) (map[string]any, error) {
	h, err := g.token.header(ctx)
	if err != nil {
		return nil, err
	}
	out := map[string]any{}
	return out, post(ctx, g.address+"/v1/"+g.name+":"+op, body, h, &out)
}

func (g *gcpKMS) wrap(ctx context.Context, dataKey, binding []byte) (string, []byte, error) {
	out, err := g.do(ctx, "encrypt", map[string]string{
		"plaintext":                   b64.EncodeToString(dataKey),
		"additionalAuthenticatedData": b64.EncodeToString(binding),
	})
	if err != nil {
		return "", nil, err
	}
	s, _ := out["ciphertext"].(string)
	blob, err := b64.DecodeString(s)
	if err != nil || len(blob) == 0 {
		return "", nil, errors.New("kms: Google returned no ciphertext")
	}
	return g.id(), blob, nil
}

func (g *gcpKMS) unwrap(ctx context.Context, keyID string, wrapped, binding []byte) ([]byte, error) {
	if keyID != g.id() {
		return nil, errOther
	}
	out, err := g.do(ctx, "decrypt", map[string]string{
		"ciphertext":                  b64.EncodeToString(wrapped),
		"additionalAuthenticatedData": b64.EncodeToString(binding),
	})
	if err != nil {
		return nil, err
	}
	s, _ := out["plaintext"].(string)
	return b64.DecodeString(s)
}

// azureKV signs in with AZURE_TENANT_ID, AZURE_CLIENT_ID and
// AZURE_CLIENT_SECRET and wraps with an RSA key in Key Vault.
type azureKV struct {
	base  string // https://<vault>/keys/<name>
	token token
}

const azureAPI = "?api-version=7.4"

func newAzure(path string) (provider, error) {
	scheme := "https://"
	if strings.HasPrefix(path, "127.0.0.1:") {
		scheme = "http://" // a stand-in on this machine
	}
	base, err := endpoint(scheme + path)
	if err != nil {
		return nil, err
	}
	u, _ := url.Parse(base)
	p := strings.Split(strings.Trim(u.Path, "/"), "/")
	if len(p) != 2 || p[0] != "keys" || p[1] == "" || u.RawQuery != "" {
		return nil, errors.New("kms: write an Azure key as azure-kv://<vault>.vault.azure.net/keys/<name>")
	}
	values := map[string]string{}
	for _, name := range []string{"AZURE_TENANT_ID", "AZURE_CLIENT_ID", "AZURE_CLIENT_SECRET"} {
		if values[name], err = env(name); err != nil {
			return nil, err
		}
	}
	authority := os.Getenv("AZURE_AUTHORITY_HOST")
	if authority == "" {
		authority = "https://login.microsoftonline.com"
	}
	if authority, err = endpoint(authority); err != nil {
		return nil, err
	}
	config := &clientcredentials.Config{
		ClientID: values["AZURE_CLIENT_ID"], ClientSecret: values["AZURE_CLIENT_SECRET"],
		TokenURL:  authority + "/" + url.PathEscape(values["AZURE_TENANT_ID"]) + "/oauth2/v2.0/token",
		Scopes:    []string{"https://vault.azure.net/.default"},
		AuthStyle: oauth2.AuthStyleInParams,
	}
	a := &azureKV{base: base}
	a.token.fetch = config.Token
	return a, nil
}

type azureAnswer struct {
	KID   string `json:"kid"`
	Value string `json:"value"`
}

func (a *azureKV) do(ctx context.Context, address string, value []byte) (*azureAnswer, error) {
	h, err := a.token.header(ctx)
	if err != nil {
		return nil, err
	}
	var out azureAnswer
	return &out, post(ctx, address+azureAPI, map[string]string{
		"alg": "RSA-OAEP-256", "value": base64.RawURLEncoding.EncodeToString(value),
	}, h, &out)
}

// version reports whether kid is a version of the configured key.
func (a *azureKV) version(kid string) (string, bool) {
	v, ok := strings.CutPrefix(kid, a.base+"/")
	if !ok || v == "" || strings.Trim(v, "0123456789abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ-") != "" {
		return "", false
	}
	return v, true
}

// RSA wrapping takes no additional data, so the binding is wrapped with the key.
func (a *azureKV) wrap(ctx context.Context, dataKey, binding []byte) (string, []byte, error) {
	out, err := a.do(ctx, a.base+"/wrapkey", append(append([]byte{}, dataKey...), binding...))
	if err != nil {
		return "", nil, err
	}
	blob, err := base64.RawURLEncoding.DecodeString(out.Value)
	if _, ok := a.version(out.KID); !ok || err != nil || len(blob) == 0 {
		return "", nil, errors.New("kms: Azure returned an unexpected key or no ciphertext")
	}
	return "azure:" + out.KID, blob, nil
}

func (a *azureKV) unwrap(ctx context.Context, keyID string, wrapped, binding []byte) ([]byte, error) {
	kid, ok := strings.CutPrefix(keyID, "azure:")
	if !ok {
		return nil, errOther
	}
	version, ok := a.version(kid)
	if !ok {
		return nil, errOther
	}
	out, err := a.do(ctx, a.base+"/"+version+"/unwrapkey", wrapped)
	if err != nil {
		return nil, err
	}
	plain, err := base64.RawURLEncoding.DecodeString(out.Value)
	if err != nil || len(plain) <= len(binding) {
		return nil, errors.New("kms: Azure returned no key")
	}
	key, got := plain[:len(plain)-len(binding)], plain[len(plain)-len(binding):]
	if subtle.ConstantTimeCompare(got, binding) != 1 {
		return nil, errors.New("kms: the wrapped key belongs to another file")
	}
	return key, nil
}
