package kms

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/segz7448/novabase/tools/seal"
)

// Signatures produced by AWS's own SDK (botocore 1.44) for the same request.
func TestSignatureMatchesTheAWSSDK(t *testing.T) {
	body := []byte(`{"KeyId":"k","Plaintext":"aGVsbG8="}`)
	for token, want := range map[string]string{
		"":              "SignedHeaders=content-type;host;x-amz-date;x-amz-target, Signature=2130a4164a6b77fc80cc51b84404239823556b798dba6f74261770cb51f48769",
		"session-token": "SignedHeaders=content-type;host;x-amz-date;x-amz-security-token;x-amz-target, Signature=7cc727281460de75cb1ca736b09af38418b173da9c86f12a6cc19036d1ab86d1",
	} {
		req, _ := http.NewRequest("POST", "https://kms.eu-west-1.amazonaws.com/", bytes.NewReader(body))
		req.Header.Set("Content-Type", "application/x-amz-json-1.1")
		req.Header.Set("X-Amz-Target", "TrentService.Encrypt")
		sign(req, body, "eu-west-1", "AKIDEXAMPLE", "wJalrXUtnFEMI/K7MDENG+bPxRfiCYEXAMPLEKEY", token, time.Date(2027, 1, 2, 3, 4, 5, 0, time.UTC))
		full := "AWS4-HMAC-SHA256 Credential=AKIDEXAMPLE/20270102/eu-west-1/kms/aws4_request, " + want
		if got := req.Header.Get("Authorization"); got != full {
			t.Fatal(got)
		}
	}
}

// manager stands in for all four services with their request and answer
// shapes. "Wrapping" records what was bound to the key and checks it again.
func manager(t *testing.T, calls *atomic.Int32, down *atomic.Bool) *httptest.Server {
	type entry struct{ plain, bound string }
	stored := map[string]entry{}
	var n int
	var address string
	put := func(plain, bound string) string {
		n++
		id := "vault:v1:" + base64.RawURLEncoding.EncodeToString([]byte{byte(n), byte(n >> 8), 7})
		stored[id] = entry{plain, bound}
		return id
	}
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		answer := func(v any) { json.NewEncoder(w).Encode(v) }
		if strings.Contains(r.URL.Path, "token") {
			w.Header().Set("Content-Type", "application/json")
			answer(map[string]any{"access_token": "bearer-ok", "token_type": "Bearer", "expires_in": 3600})
			return
		}
		calls.Add(1)
		if down.Load() {
			http.Error(w, "the secret you sent was "+string(raw), http.StatusServiceUnavailable)
			return
		}
		body := map[string]any{}
		json.Unmarshal(raw, &body)
		str := func(k string) string { v, _ := body[k].(string); return v }
		open := func(id, bound string) (string, bool) {
			e, ok := stored[id]
			if !ok || e.bound != bound {
				http.Error(w, "no", http.StatusBadRequest)
				return "", false
			}
			return e.plain, true
		}
		switch target, path := r.Header.Get("X-Amz-Target"), r.URL.Path; {
		case path == "/v1/transit/encrypt/app" && r.Header.Get("X-Vault-Token") == "root-token":
			answer(map[string]any{"data": map[string]string{"ciphertext": put(str("plaintext"), str("associated_data"))}})
		case path == "/v1/transit/decrypt/app" && r.Header.Get("X-Vault-Token") == "root-token":
			if p, ok := open(str("ciphertext"), str("associated_data")); ok {
				answer(map[string]any{"data": map[string]string{"plaintext": p}})
			}
		case strings.HasPrefix(target, "TrentService.") && strings.HasPrefix(r.Header.Get("Authorization"), "AWS4-HMAC-SHA256 Credential=AKIDEXAMPLE/"):
			bound, _ := json.Marshal(body["EncryptionContext"])
			if target == "TrentService.Encrypt" {
				id := put(str("Plaintext"), string(bound))
				answer(map[string]string{"CiphertextBlob": base64.StdEncoding.EncodeToString([]byte(id))})
				return
			}
			id, _ := base64.StdEncoding.DecodeString(str("CiphertextBlob"))
			if p, ok := open(string(id), string(bound)); ok {
				answer(map[string]string{"Plaintext": p})
			}
		case strings.HasSuffix(path, "/cryptoKeys/app:encrypt") && r.Header.Get("Authorization") == "Bearer bearer-ok":
			id := put(str("plaintext"), str("additionalAuthenticatedData"))
			answer(map[string]string{"ciphertext": base64.StdEncoding.EncodeToString([]byte(id))})
		case strings.HasSuffix(path, "/cryptoKeys/app:decrypt") && r.Header.Get("Authorization") == "Bearer bearer-ok":
			id, _ := base64.StdEncoding.DecodeString(str("ciphertext"))
			if p, ok := open(string(id), str("additionalAuthenticatedData")); ok {
				answer(map[string]string{"plaintext": p})
			}
		case path == "/keys/app/wrapkey" && r.URL.Query().Get("api-version") == "7.4" && str("alg") == "RSA-OAEP-256":
			answer(map[string]string{"kid": address + "/keys/app/v1abc", "value": base64.RawURLEncoding.EncodeToString([]byte(put(str("value"), "")))})
		case path == "/keys/app/v1abc/unwrapkey":
			id, _ := base64.RawURLEncoding.DecodeString(str("value"))
			if p, ok := open(string(id), ""); ok {
				answer(map[string]string{"value": p})
			}
		default:
			http.Error(w, "unexpected "+path, http.StatusForbidden)
		}
	}))
	address = s.URL
	t.Cleanup(s.Close)
	return s
}

func configure(t *testing.T, address string) []string {
	t.Setenv("VAULT_ADDR", address)
	t.Setenv("VAULT_TOKEN", "root-token")
	t.Setenv("AWS_ENDPOINT_URL_KMS", address)
	t.Setenv("AWS_ACCESS_KEY_ID", "AKIDEXAMPLE")
	t.Setenv("AWS_SECRET_ACCESS_KEY", "secret")
	private, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	der, _ := x509.MarshalPKCS8PrivateKey(private)
	account, _ := json.Marshal(map[string]string{
		"type": "service_account", "client_email": "nb@example.iam.gserviceaccount.com", "token_uri": address + "/token",
		"private_key": string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})),
	})
	file := filepath.Join(t.TempDir(), "account.json")
	os.WriteFile(file, account, 0o600)
	t.Setenv("GOOGLE_APPLICATION_CREDENTIALS", file)
	t.Setenv("NOVABASE_GCP_KMS_ENDPOINT", address)
	t.Setenv("AZURE_TENANT_ID", "tenant")
	t.Setenv("AZURE_CLIENT_ID", "client")
	t.Setenv("AZURE_CLIENT_SECRET", "secret")
	t.Setenv("AZURE_AUTHORITY_HOST", address)
	return []string{
		"vault://transit/app",
		"aws-kms://arn:aws:kms:eu-west-1:111122223333:key/1234",
		"gcp-kms://projects/p/locations/global/keyRings/r/cryptoKeys/app",
		"azure-kv://" + strings.TrimPrefix(address, "http://") + "/keys/app",
	}
}

func TestEveryManager(t *testing.T) {
	var calls atomic.Int32
	var down atomic.Bool
	s := manager(t, &calls, &down)
	ctx, header := context.Background(), []byte("header")
	key := bytes.Repeat([]byte{9}, 32)
	for _, uri := range configure(t, s.URL) {
		k, err := New([]string{uri}, nil)
		if err != nil {
			t.Fatal(uri, err)
		}
		if err := Probe(ctx, k); err != nil {
			t.Fatal(uri, err)
		}
		id, wrapped, err := k.Wrap(ctx, key, header)
		if err != nil {
			t.Fatal(uri, err)
		}
		before := calls.Load()
		for range 3 {
			got, err := k.Unwrap(ctx, id, wrapped, header)
			if err != nil || !bytes.Equal(got, key) {
				t.Fatal(uri, err)
			}
		}
		if calls.Load() != before+1 {
			t.Fatal(uri, "an opened key is not remembered")
		}
		// a changed header or wrapped key is refused
		if _, err := k.Unwrap(ctx, id, wrapped, []byte("other")); err == nil {
			t.Fatal(uri, "opened under another header")
		}
		// a file cannot send the server to a key the owner did not configure
		before = calls.Load()
		for _, other := range []string{"vault:transit/theirs", "aws:arn:aws:kms:eu-west-1:1:key/x", "gcp:projects/x",
			"azure:https://evil.example/keys/app/v1", id + "/../../x", "local-0000"} {
			if _, err := k.Unwrap(ctx, other, wrapped, header); err == nil {
				t.Fatal(uri, other)
			}
		}
		if calls.Load() != before {
			t.Fatal(uri, "called for a foreign key id")
		}
		down.Store(true)
		fresh, err := New([]string{uri}, nil)
		if err != nil {
			t.Fatal(err)
		}
		_, _, wrapErr := fresh.Wrap(ctx, key, header)
		_, unwrapErr := fresh.Unwrap(ctx, id, wrapped, header)
		down.Store(false)
		for _, err := range []error{wrapErr, unwrapErr} {
			if err == nil || strings.Contains(err.Error(), "secret you sent") {
				t.Fatal(uri, err)
			}
		}
	}
}

func TestSealThroughAManagerAndMoveFromALocalKey(t *testing.T) {
	var calls atomic.Int32
	var down atomic.Bool
	s := manager(t, &calls, &down)
	uris := configure(t, s.URL)
	local, _ := seal.NewLocalKeys(bytes.Repeat([]byte{1}, 32))
	ctx := context.Background()
	write := func(w seal.Wrapper) []byte {
		var out bytes.Buffer
		wc, err := seal.NewWriter(ctx, &out, seal.AES256GCM, w)
		if err != nil {
			t.Fatal(err)
		}
		wc.Write([]byte("content"))
		wc.Close()
		return out.Bytes()
	}
	old := write(local)
	both, err := New(uris, local)
	if err != nil {
		t.Fatal(err)
	}
	newer := write(both)
	for _, data := range [][]byte{old, newer} {
		r, err := seal.NewReader(ctx, bytes.NewReader(data), both)
		if err != nil {
			t.Fatal(err)
		}
		if got, err := io.ReadAll(r); err != nil || string(got) != "content" {
			t.Fatal(err)
		}
	}
	h, err := seal.ReadHeader(bytes.NewReader(newer))
	if err != nil || h.KeyID != "vault:transit/app" {
		t.Fatal(h, err)
	}
}

func TestUnsafeAddressesAndRedirects(t *testing.T) {
	var stolen atomic.Int32
	thief := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { stolen.Add(1) }))
	defer thief.Close()
	redirect := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, thief.URL, http.StatusTemporaryRedirect)
	}))
	defer redirect.Close()
	t.Setenv("VAULT_TOKEN", "root-token")
	for _, bad := range []string{"http://vault.example.com", "ftp://127.0.0.1", "https://user:pass@vault.example.com", "vault"} {
		t.Setenv("VAULT_ADDR", bad)
		if _, err := New([]string{"vault://transit/app"}, nil); err == nil {
			t.Fatal("accepted", bad)
		}
	}
	t.Setenv("VAULT_ADDR", redirect.URL)
	k, err := New([]string{"vault://transit/app"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := k.Wrap(context.Background(), make([]byte, 32), nil); err == nil || stolen.Load() != 0 {
		t.Fatal("followed a redirect", err)
	}
	for _, uri := range []string{"", "vault://app", "aws-kms://1234", "gcp-kms://projects/p", "azure-kv://v.vault.azure.net/secrets/x", "nope://x"} {
		if _, err := New([]string{uri}, nil); err == nil {
			t.Fatal("accepted", uri)
		}
	}
}
