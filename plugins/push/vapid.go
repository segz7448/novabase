package push

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"database/sql"
	"encoding/base64"
	"errors"
	"math/big"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/pocketbase/dbx"
	"github.com/segz7448/novabase/core"
)

// vapidConfig is the sender identity for RFC 8292. Keys come from the
// NB_VAPID_PRIVATE_KEY / NB_VAPID_PUBLIC_KEY / NB_VAPID_SUBJECT environment
// variables when set, otherwise a pair is generated once and persisted in
// the database. The private key is never returned by any API.
type vapidConfig struct {
	priv    *ecdsa.PrivateKey
	pubB64  string // base64url uncompressed point
	subject string
}

func encodePublic(pub *ecdsa.PublicKey) string {
	return base64.RawURLEncoding.EncodeToString(elliptic.Marshal(elliptic.P256(), pub.X, pub.Y))
}

func decodePrivate(b64 string) (*ecdsa.PrivateKey, error) {
	raw, err := base64.RawURLEncoding.DecodeString(strings.TrimSpace(b64))
	if err != nil || len(raw) != 32 {
		return nil, errors.New("invalid VAPID private key")
	}
	priv := new(ecdsa.PrivateKey)
	priv.PublicKey.Curve = elliptic.P256()
	priv.D = new(big.Int).SetBytes(raw)
	priv.PublicKey.X, priv.PublicKey.Y = elliptic.P256().ScalarBaseMult(raw)
	if priv.PublicKey.X == nil {
		return nil, errors.New("invalid VAPID private key")
	}
	return priv, nil
}

func generateVapid() (*ecdsa.PrivateKey, error) {
	return ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
}

func loadConfig(app core.App) (*vapidConfig, error) {
	subject := strings.TrimSpace(os.Getenv("NB_VAPID_SUBJECT"))
	if subject == "" {
		subject = "mailto:novabase@localhost"
	}
	if raw := strings.TrimSpace(os.Getenv("NB_VAPID_PRIVATE_KEY")); raw != "" {
		priv, err := decodePrivate(raw)
		if err != nil {
			return nil, err
		}
		if pub := strings.TrimSpace(os.Getenv("NB_VAPID_PUBLIC_KEY")); pub != "" && pub != encodePublic(&priv.PublicKey) {
			return nil, errors.New("NB_VAPID_PUBLIC_KEY does not match NB_VAPID_PRIVATE_KEY")
		}
		return &vapidConfig{priv: priv, pubB64: encodePublic(&priv.PublicKey), subject: subject}, nil
	}
	var privB64, pubB64 string
	err := app.DB().NewQuery("SELECT vapid_private,vapid_public FROM "+cfgTable+" WHERE id=1").Row(&privB64, &pubB64)
	if errors.Is(err, sql.ErrNoRows) {
		priv, err := generateVapid()
		if err != nil {
			return nil, err
		}
		privB64 = base64.RawURLEncoding.EncodeToString(priv.D.FillBytes(make([]byte, 32)))
		pubB64 = encodePublic(&priv.PublicKey)
		p := dbx.Params{"priv": privB64, "pub": pubB64, "now": time.Now().UnixMilli()}
		if _, err := app.DB().NewQuery("INSERT OR IGNORE INTO " + cfgTable + "(id,vapid_private,vapid_public,created) VALUES(1,{:priv},{:pub},{:now})").Bind(p).Execute(); err != nil {
			return nil, err
		}
		return &vapidConfig{priv: priv, pubB64: pubB64, subject: subject}, nil
	}
	if err != nil {
		return nil, err
	}
	priv, err := decodePrivate(privB64)
	if err != nil || encodePublic(&priv.PublicKey) != pubB64 {
		return nil, errors.New("stored VAPID keys are corrupt; set NB_VAPID_* environment variables or rotate")
	}
	return &vapidConfig{priv: priv, pubB64: pubB64, subject: subject}, nil
}

// jwt signs the RFC 8292 voluntary identification token for one push
// service endpoint.
func (c *vapidConfig) jwt(endpoint string) (string, error) {
	u, err := url.Parse(endpoint)
	if err != nil || u.Host == "" {
		return "", errors.New("invalid subscription endpoint")
	}
	claims := jwt.MapClaims{
		"aud": u.Scheme + "://" + u.Host,
		"exp": time.Now().Add(12 * time.Hour).Unix(),
		"sub": c.subject,
	}
	return jwt.NewWithClaims(jwt.SigningMethodES256, claims).SignedString(c.priv)
}

func vapidKeyHTTP(e *core.RequestEvent) error {
	e.Response.Header().Set("Cache-Control", "public, max-age=300")
	cfg, err := loadConfig(e.App)
	if err != nil {
		return e.InternalServerError("VAPID keys are not available.", nil)
	}
	return e.JSON(200, map[string]any{"publicKey": cfg.pubB64})
}

// rotateHTTP replaces the stored key pair. Existing subscriptions keep
// working because VAPID only signs send requests, but clients should
// resubscribe so any service that pinned the old key still accepts sends;
// the browser module does this on the next app load.
func rotateHTTP(e *core.RequestEvent) error {
	e.Response.Header().Set("Cache-Control", "no-store")
	if strings.TrimSpace(os.Getenv("NB_VAPID_PRIVATE_KEY")) != "" {
		return e.BadRequestError("VAPID keys come from the environment; update NB_VAPID_PRIVATE_KEY instead.", nil)
	}
	priv, err := generateVapid()
	if err != nil {
		return e.InternalServerError("Could not generate new keys.", nil)
	}
	privB64 := base64.RawURLEncoding.EncodeToString(priv.D.FillBytes(make([]byte, 32)))
	pubB64 := encodePublic(&priv.PublicKey)
	p := dbx.Params{"priv": privB64, "pub": pubB64, "now": time.Now().UnixMilli()}
	_, err = e.App.DB().NewQuery(`INSERT INTO ` + cfgTable + `(id,vapid_private,vapid_public,created) VALUES(1,{:priv},{:pub},{:now})
  ON CONFLICT(id) DO UPDATE SET vapid_private={:priv},vapid_public={:pub}`).Bind(p).Execute()
	if err != nil {
		return e.InternalServerError("Could not store new keys.", nil)
	}
	return e.JSON(200, map[string]any{"publicKey": pubB64})
}
