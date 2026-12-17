package requestpolicy

import (
	"context"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rsa"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/golang-jwt/jwt/v5"
)

const maxBearerLen = 12 * 1024

// Issuer pins public signing keys locally; no remote keys or discovery are used.
type Issuer struct {
	Issuer string       `json:"issuer"`
	Keys   []SigningKey `json:"keys"`
}

type SigningKey struct {
	ID           string `json:"kid"`
	Algorithm    string `json:"algorithm"`
	PublicKeyPEM string `json:"publicKeyPem"`
}

// TokenGate requires a signed bearer token on matching paths and methods.
// The token must satisfy every gate that matches the request.
type TokenGate struct {
	ID       string   `json:"id"`
	Paths    []string `json:"paths"`
	Methods  []string `json:"methods,omitempty"`
	Issuers  []string `json:"issuers"`
	Audience string   `json:"audience"`
}

type verificationKey struct {
	alg    string
	public any
}

type compiledGate struct {
	config   TokenGate
	selector Selector
}

type trustPolicy struct {
	keys  map[string]map[string]verificationKey
	gates []compiledGate
}

// Identity contains authenticated token metadata; it is never a NovaBase
// record or superuser identity and is not written to logs or discovery.
type Identity struct {
	Issuer  string
	Subject string
}

type identityKey struct{}

// ServiceIdentity returns the verified identity, if the request passed a gate.
func ServiceIdentity(ctx context.Context) (Identity, bool) {
	identity, ok := ctx.Value(identityKey{}).(Identity)
	return identity, ok
}

func compileTrust(issuers []Issuer, gates []TokenGate) (trustPolicy, error) {
	out := trustPolicy{keys: make(map[string]map[string]verificationKey, len(issuers))}
	if len(issuers) > 32 || len(gates) > 100 {
		return out, errors.New("at most 32 issuers and 100 service token gates are allowed")
	}
	for i, issuer := range issuers {
		if !validClaimSetting(issuer.Issuer) || out.keys[issuer.Issuer] != nil || len(issuer.Keys) < 1 || len(issuer.Keys) > 16 {
			return out, fmt.Errorf("issuer %d requires a unique issuer and 1-16 keys", i+1)
		}
		keys := make(map[string]verificationKey, len(issuer.Keys))
		for j, sk := range issuer.Keys {
			if !identifier.MatchString(sk.ID) || keys[sk.ID].public != nil {
				return out, fmt.Errorf("issuer %d key %d requires a valid unique kid", i+1, j+1)
			}
			block, rest := pem.Decode([]byte(sk.PublicKeyPEM))
			if block == nil || len(block.Headers) != 0 || len(strings.TrimSpace(string(rest))) != 0 || block.Type != "PUBLIC KEY" {
				return out, fmt.Errorf("issuer %d key %d must contain one PKIX PUBLIC KEY PEM block", i+1, j+1)
			}
			key, err := x509.ParsePKIXPublicKey(block.Bytes)
			if err != nil || !validSigningKey(sk.Algorithm, key) {
				return out, fmt.Errorf("issuer %d key %d does not match a supported algorithm and key size", i+1, j+1)
			}
			keys[sk.ID] = verificationKey{alg: sk.Algorithm, public: key}
		}
		out.keys[issuer.Issuer] = keys
	}
	ids := make(map[string]bool, len(gates))
	for i, g := range gates {
		if !identifier.MatchString(g.ID) || ids[g.ID] {
			return out, fmt.Errorf("service token gate %d requires a valid unique ID", i+1)
		}
		if len(g.Paths) == 0 || len(g.Issuers) == 0 || len(g.Issuers) > 32 || !validClaimSetting(g.Audience) {
			return out, fmt.Errorf("service token gate %s requires paths, issuers and an audience", g.ID)
		}
		for _, issuer := range g.Issuers {
			if out.keys[issuer] == nil {
				return out, fmt.Errorf("service token gate %s references an unconfigured issuer", g.ID)
			}
		}
		s, err := compileSelector(Selector{Paths: g.Paths, Methods: g.Methods})
		if err != nil {
			return out, fmt.Errorf("service token gate %s: %w", g.ID, err)
		}
		ids[g.ID] = true
		g.Paths, g.Methods, g.Issuers = s.Paths, s.Methods, slices.Clone(g.Issuers)
		out.gates = append(out.gates, compiledGate{g, s})
	}
	return out, nil
}

func validClaimSetting(v string) bool {
	return v != "" && len(v) <= 512 && safeHeader(v) && v == strings.TrimSpace(v) && !strings.Contains(v, "\t")
}

func validSigningKey(alg string, v any) bool {
	switch k := v.(type) {
	case ed25519.PublicKey:
		return alg == "EdDSA" && len(k) == ed25519.PublicKeySize
	case *ecdsa.PublicKey:
		return alg == "ES256" && k.Curve == elliptic.P256() && k.Curve.IsOnCurve(k.X, k.Y)
	case *rsa.PublicKey:
		return alg == "RS256" && k.N.BitLen() >= 2048 && k.N.BitLen() <= 4096 && k.E >= 65537 && k.E <= (1<<31)-1 && k.E%2 == 1
	default:
		return false
	}
}

func (p trustPolicy) gatesFor(method string, paths []string) []compiledGate {
	var matched []compiledGate
	for _, gate := range p.gates {
		if gate.selector.matches("", method, paths, nil) {
			matched = append(matched, gate)
		}
	}
	return matched
}

func (p trustPolicy) verify(headers http.Header, gates []compiledGate) (Identity, bool) {
	values := headers.Values("Authorization")
	if len(values) != 1 || len(values[0]) > maxBearerLen+7 {
		return Identity{}, false
	}
	scheme, raw, ok := strings.Cut(values[0], " ")
	if !ok || !strings.EqualFold(scheme, "Bearer") || raw == "" || strings.ContainsAny(raw, " \t\r\n,") || strings.Count(raw, ".") != 2 {
		return Identity{}, false
	}
	claims := &jwt.RegisteredClaims{}
	token, err := jwt.ParseWithClaims(raw, claims, func(t *jwt.Token) (any, error) {
		kid, ok := t.Header["kid"].(string)
		key := p.keys[claims.Issuer][kid]
		if !ok || !identifier.MatchString(kid) || key.public == nil || key.alg != t.Method.Alg() {
			return nil, errors.New("key not trusted")
		}
		return key.public, nil
	}, jwt.WithValidMethods([]string{"EdDSA", "ES256", "RS256"}), jwt.WithExpirationRequired(), jwt.WithIssuedAt(), jwt.WithStrictDecoding())
	if err != nil || token == nil || !token.Valid || len(claims.Subject) > 512 || !safeHeader(claims.Subject) || strings.Contains(claims.Subject, "\t") {
		return Identity{}, false
	}
	for _, gate := range gates {
		if !slices.Contains(gate.config.Issuers, claims.Issuer) || !slices.Contains(claims.Audience, gate.config.Audience) {
			return Identity{}, false
		}
	}
	return Identity{Issuer: claims.Issuer, Subject: claims.Subject}, true
}
