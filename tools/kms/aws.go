package kms

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"slices"
	"strings"
	"time"
)

// awsKMS signs requests with AWS_ACCESS_KEY_ID, AWS_SECRET_ACCESS_KEY and an
// optional AWS_SESSION_TOKEN. AWS_ENDPOINT_URL_KMS overrides the address.
type awsKMS struct {
	arn, region, address string
}

func newAWS(arn string) (provider, error) {
	parts := strings.SplitN(arn, ":", 6)
	if len(parts) != 6 || parts[0] != "arn" || parts[2] != "kms" || parts[3] == "" {
		return nil, errors.New("kms: write an AWS key as aws-kms://arn:aws:kms:<region>:<account>:key/<id>")
	}
	address := os.Getenv("AWS_ENDPOINT_URL_KMS")
	if address == "" {
		address = "https://kms." + parts[3] + ".amazonaws.com"
		if strings.HasPrefix(parts[3], "cn-") {
			address += ".cn"
		}
	}
	address, err := endpoint(address)
	if err != nil {
		return nil, err
	}
	for _, name := range []string{"AWS_ACCESS_KEY_ID", "AWS_SECRET_ACCESS_KEY"} {
		if _, err := env(name); err != nil {
			return nil, err
		}
	}
	return &awsKMS{arn: arn, region: parts[3], address: address}, nil
}

func (a *awsKMS) id() string { return "aws:" + a.arn }

func hmacSHA256(key []byte, data string) []byte {
	m := hmac.New(sha256.New, key)
	m.Write([]byte(data))
	return m.Sum(nil)
}

func hexSHA256(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// sign adds an AWS Signature Version 4 to a POST of body to the root path.
func sign(req *http.Request, body []byte, region, accessKey, secret, session string, now time.Time) {
	date := now.UTC().Format("20060102T150405Z")
	req.Header.Set("X-Amz-Date", date)
	if session != "" {
		req.Header.Set("X-Amz-Security-Token", session)
	}
	headers := map[string]string{"host": req.URL.Host}
	for name := range req.Header {
		headers[strings.ToLower(name)] = strings.TrimSpace(req.Header.Get(name))
	}
	names := make([]string, 0, len(headers))
	for name := range headers {
		names = append(names, name)
	}
	slices.Sort(names)
	var canonical strings.Builder
	for _, name := range names {
		canonical.WriteString(name + ":" + headers[name] + "\n")
	}
	signed := strings.Join(names, ";")
	path := req.URL.EscapedPath()
	if path == "" {
		path = "/"
	}
	request := strings.Join([]string{req.Method, path, "", canonical.String(), signed, hexSHA256(body)}, "\n")
	scope := date[:8] + "/" + region + "/kms/aws4_request"
	key := []byte("AWS4" + secret)
	for _, part := range []string{date[:8], region, "kms", "aws4_request"} {
		key = hmacSHA256(key, part)
	}
	signature := hex.EncodeToString(hmacSHA256(key, "AWS4-HMAC-SHA256\n"+date+"\n"+scope+"\n"+hexSHA256([]byte(request))))
	req.Header.Set("Authorization", "AWS4-HMAC-SHA256 Credential="+accessKey+"/"+scope+
		", SignedHeaders="+signed+", Signature="+signature)
}

type awsAnswer struct {
	CiphertextBlob string `json:"CiphertextBlob"`
	Plaintext      string `json:"Plaintext"`
}

func (a *awsKMS) do(ctx context.Context, op string, body map[string]any, binding []byte) (*awsAnswer, error) {
	body["KeyId"] = a.arn
	body["EncryptionContext"] = map[string]string{"novabase-file": b64.EncodeToString(binding)}
	data, err := json.Marshal(body)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, a.address+"/", bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/x-amz-json-1.1")
	req.Header.Set("X-Amz-Target", "TrentService."+op)
	sign(req, data, a.region, os.Getenv("AWS_ACCESS_KEY_ID"), os.Getenv("AWS_SECRET_ACCESS_KEY"), os.Getenv("AWS_SESSION_TOKEN"), time.Now())
	var out awsAnswer
	return &out, call(req, &out)
}

func (a *awsKMS) wrap(ctx context.Context, dataKey, binding []byte) (string, []byte, error) {
	out, err := a.do(ctx, "Encrypt", map[string]any{"Plaintext": b64.EncodeToString(dataKey)}, binding)
	if err != nil {
		return "", nil, err
	}
	blob, err := b64.DecodeString(out.CiphertextBlob)
	if err != nil || len(blob) == 0 {
		return "", nil, errors.New("kms: AWS returned no ciphertext")
	}
	return a.id(), blob, nil
}

func (a *awsKMS) unwrap(ctx context.Context, keyID string, wrapped, binding []byte) ([]byte, error) {
	if keyID != a.id() {
		return nil, errOther
	}
	out, err := a.do(ctx, "Decrypt", map[string]any{"CiphertextBlob": b64.EncodeToString(wrapped)}, binding)
	if err != nil {
		return nil, err
	}
	return b64.DecodeString(out.Plaintext)
}
