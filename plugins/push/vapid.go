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
	if priv.D.Sign() == 0 || priv.D.Cmp(elliptic.P256().Params().N) >= 0 || priv.PublicKey.X == nil {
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
		return loadConfig(app) // use the key that actually won the first-writer race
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
	e.Response.Header().Set("Cache-Control", "no-store")
	cfg, err := loadConfig(e.App)
	if err != nil {
		return e.InternalServerError("VAPID keys are not available.", nil)
	}
	return e.JSON(200, map[string]any{"publicKey": cfg.pubB64})
}

// Resolve a subscription's original signing key, not the advertised active key.
func loadBoundConfig(app core.App, public string) (*vapidConfig, error) {
	current, err := loadConfig(app)
	if err == nil && (public == "" || current.pubB64 == public) {
		return current, nil
	}
	if public == "" {
		return nil, err
	}
	var raw string
	if err := app.DB().NewQuery(`SELECT private FROM _nb_push_vapid_keys WHERE public={:public}`).Bind(dbx.Params{"public": public}).Row(&raw); err != nil {
		return nil, err
	}
	priv, err := decodePrivate(raw)
	if err != nil || encodePublic(&priv.PublicKey) != public {
		return nil, errors.New("retired VAPID key is invalid")
	}
	subject := strings.TrimSpace(os.Getenv("NB_VAPID_SUBJECT"))
	if subject == "" {
		subject = "mailto:novabase@localhost"
	}
	return &vapidConfig{priv: priv, pubB64: public, subject: subject}, nil
}

// Rotate advertising to the new key, while keeping the old signing key for
// endpoints pinned to its public key. Do it in one transaction.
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
	err = e.App.RunInTransaction(func(tx core.App) error {
		if _, err := loadConfig(tx); err != nil {
			return err
		}
		if _, err := tx.DB().NewQuery(`INSERT OR IGNORE INTO _nb_push_vapid_keys(public,private,retired)
          SELECT vapid_public,vapid_private,{:now} FROM ` + cfgTable + ` WHERE id=1`).Bind(p).Execute(); err != nil {
			return err
		}
		if _, err := tx.DB().NewQuery(`UPDATE ` + subsTable + ` SET vapid_key=(SELECT vapid_public FROM ` + cfgTable + ` WHERE id=1) WHERE vapid_key=''`).Execute(); err != nil {
			return err
		}
		_, err := tx.DB().NewQuery(`UPDATE ` + cfgTable + ` SET vapid_private={:priv},vapid_public={:pub},created={:now} WHERE id=1`).Bind(p).Execute()
		return err
	})
	if err != nil {
		return e.InternalServerError("Could not store new keys.", nil)
	}
	return e.JSON(200, map[string]any{"publicKey": pubB64})
}
