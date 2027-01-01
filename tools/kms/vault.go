package kms

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"strings"
)

// vault uses the transit secrets engine, with VAULT_ADDR and VAULT_TOKEN (or
// VAULT_TOKEN_FILE, read on every call so that an agent can renew it).
type vault struct {
	address, mount, key, namespace string
}

func newVault(path string) (provider, error) {
	i := strings.LastIndex(path, "/")
	if i <= 0 || i == len(path)-1 {
		return nil, errors.New("kms: write a Vault key as vault://<mount>/<key>")
	}
	addr, err := env("VAULT_ADDR")
	if err != nil {
		return nil, err
	}
	if addr, err = endpoint(addr); err != nil {
		return nil, err
	}
	v := &vault{address: addr, mount: path[:i], key: path[i+1:], namespace: os.Getenv("VAULT_NAMESPACE")}
	if _, err := v.headers(); err != nil {
		return nil, err
	}
	return v, nil
}

func (v *vault) id() string { return "vault:" + v.mount + "/" + v.key }

func (v *vault) headers() (map[string]string, error) {
	token := strings.TrimSpace(os.Getenv("VAULT_TOKEN"))
	if file := os.Getenv("VAULT_TOKEN_FILE"); token == "" && file != "" {
		data, err := os.ReadFile(file)
		if err != nil {
			return nil, fmt.Errorf("kms: cannot read VAULT_TOKEN_FILE: %w", err)
		}
		token = strings.TrimSpace(string(data))
	}
	if token == "" {
		return nil, errors.New("kms: set VAULT_TOKEN or VAULT_TOKEN_FILE")
	}
	h := map[string]string{"X-Vault-Token": token}
	if v.namespace != "" {
		h["X-Vault-Namespace"] = v.namespace
	}
	return h, nil
}

type vaultAnswer struct {
	Data struct {
		Ciphertext string `json:"ciphertext"`
		Plaintext  string `json:"plaintext"`
	} `json:"data"`
}

func (v *vault) do(ctx context.Context, op string, body map[string]string) (*vaultAnswer, error) {
	h, err := v.headers()
	if err != nil {
		return nil, err
	}
	var out vaultAnswer
	address := v.address + "/v1/" + (&url.URL{Path: v.mount}).EscapedPath() + "/" + op + "/" + url.PathEscape(v.key)
	return &out, post(ctx, address, body, h, &out)
}

func (v *vault) wrap(ctx context.Context, dataKey, binding []byte) (string, []byte, error) {
	out, err := v.do(ctx, "encrypt", map[string]string{
		"plaintext":       b64.EncodeToString(dataKey),
		"associated_data": b64.EncodeToString(binding),
	})
	if err != nil {
		return "", nil, err
	}
	if !strings.HasPrefix(out.Data.Ciphertext, "vault:") {
		return "", nil, errors.New("kms: Vault returned no ciphertext")
	}
	return v.id(), []byte(out.Data.Ciphertext), nil
}

func (v *vault) unwrap(ctx context.Context, keyID string, wrapped, binding []byte) ([]byte, error) {
	if keyID != v.id() {
		return nil, errOther
	}
	out, err := v.do(ctx, "decrypt", map[string]string{
		"ciphertext":      string(wrapped),
		"associated_data": b64.EncodeToString(binding),
	})
	if err != nil {
		return nil, err
	}
	return b64.DecodeString(out.Data.Plaintext)
}
