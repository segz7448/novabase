package functions

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"os"
	"regexp"
	"sort"
	"strings"

	"github.com/segz7448/novabase/apis"
	"github.com/segz7448/novabase/core"
	"github.com/segz7448/novabase/plugins/audit"
)

// SecretsCollection holds secrets encrypted with AES-256-GCM. The master key
// comes from the NB_SECRETS_KEY environment variable (64 hex characters, or any
// passphrase which is hashed with SHA-256) and is never stored in the database.
// Plaintext values are never returned by the API. A function receives a stored
// secret in ctx.secrets only when it lists it in a header: // @secrets A,B
const SecretsCollection = "_nb_secrets"

var secretName = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_]{0,63}$`)

func masterKey() ([]byte, error) {
	v := os.Getenv("NB_SECRETS_KEY")
	if v == "" {
		return nil, errors.New("NB_SECRETS_KEY is not set on the server")
	}
	if b, err := hex.DecodeString(v); err == nil && len(b) == 32 {
		return b, nil
	}
	if len(v) < 16 {
		return nil, errors.New("NB_SECRETS_KEY must be 64 hex characters or a passphrase of at least 16 characters")
	}
	h := sha256.Sum256([]byte(v))
	return h2b(h), nil
}

func h2b(h [32]byte) []byte { return h[:] }

// seal encrypts value; the secret name is bound as additional data so a
// ciphertext cannot be moved to another name.
func seal(key []byte, name, value string) (string, error) {
	blk, err := aes.NewCipher(key)
	if err != nil {
		return "", err
	}
	g, err := cipher.NewGCM(blk)
	if err != nil {
		return "", err
	}
	nonce := make([]byte, g.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return "", err
	}
	return base64.StdEncoding.EncodeToString(g.Seal(nonce, nonce, []byte(value), []byte(name))), nil
}

func open(key []byte, name, enc string) (string, error) {
	raw, err := base64.StdEncoding.DecodeString(enc)
	if err != nil {
		return "", err
	}
	blk, err := aes.NewCipher(key)
	if err != nil {
		return "", err
	}
	g, err := cipher.NewGCM(blk)
	if err != nil {
		return "", err
	}
	if len(raw) < g.NonceSize() {
		return "", errors.New("ciphertext too short")
	}
	pt, err := g.Open(nil, raw[:g.NonceSize()], raw[g.NonceSize():], []byte(name))
	if err != nil {
		return "", errors.New("cannot decrypt (wrong NB_SECRETS_KEY or tampered value)")
	}
	return string(pt), nil
}

func (p *plugin) ensureSecrets() error {
	if _, err := p.app.FindCollectionByNameOrId(SecretsCollection); err == nil {
		return nil
	}
	c := core.NewBaseCollection(SecretsCollection)
	c.System = true
	c.Fields.Add(
		&core.TextField{Name: "name", Required: true},
		&core.TextField{Name: "value", Required: true, Max: 200000},
		&core.AutodateField{Name: "created", OnCreate: true},
		&core.AutodateField{Name: "updated", OnCreate: true, OnUpdate: true},
	)
	c.AddIndex("idx_nb_secrets_name", true, "name", "")
	return p.app.Save(c)
}

// secretsFor returns env secrets plus the stored secrets f asked for.
func (p *plugin) secretsFor(f *fn) map[string]string {
	out := make(map[string]string, len(p.secret)+len(f.secrets))
	for k, v := range p.secret {
		out[k] = v
	}
	if len(f.secrets) == 0 {
		return out
	}
	key, err := masterKey()
	if err != nil {
		p.app.Logger().Warn("functions: stored secrets requested but unavailable", "error", err.Error())
		return out
	}
	for _, name := range f.secrets {
		r, err := p.app.FindFirstRecordByData(SecretsCollection, "name", name)
		if err != nil {
			continue
		}
		if v, err := open(key, name, r.GetString("value")); err == nil {
			out[name] = v
		} else {
			p.app.Logger().Error("functions: secret decrypt failed", "secret", name, "error", err.Error())
		}
	}
	return out
}

func (p *plugin) bindSecretRoutes(e *core.ServeEvent) {
	g := e.Router.Group("/api/novabase/secrets").Bind(apis.RequireSuperuserAuth())
	g.GET("", func(re *core.RequestEvent) error {
		recs, err := p.app.FindAllRecords(SecretsCollection)
		if err != nil {
			return re.InternalServerError("", err)
		}
		items := []map[string]any{}
		for _, r := range recs {
			items = append(items, map[string]any{"name": r.GetString("name"), "updated": r.GetString("updated")})
		}
		sort.Slice(items, func(i, j int) bool { return items[i]["name"].(string) < items[j]["name"].(string) })
		_, kerr := masterKey()
		return re.JSON(200, map[string]any{"secrets": items, "encryption_ready": kerr == nil})
	})
	g.PUT("/{name}", func(re *core.RequestEvent) error {
		name := re.Request.PathValue("name")
		if !secretName.MatchString(name) {
			return re.BadRequestError("Secret names use letters, digits and underscore and start with a letter.", nil)
		}
		var in struct {
			Value string `json:"value"`
		}
		if err := re.BindBody(&in); err != nil || in.Value == "" {
			return re.BadRequestError("Body needs a non-empty value.", nil)
		}
		key, err := masterKey()
		if err != nil {
			return re.JSON(503, map[string]any{"status": 503, "message": err.Error(), "data": map[string]any{}})
		}
		enc, err := seal(key, name, in.Value)
		if err != nil {
			return re.InternalServerError("", err)
		}
		r, err := p.app.FindFirstRecordByData(SecretsCollection, "name", name)
		action := "update"
		if err != nil {
			col, _ := p.app.FindCachedCollectionByNameOrId(SecretsCollection)
			r = core.NewRecord(col)
			r.Set("name", name)
			action = "create"
		}
		r.Set("value", enc)
		if err := p.app.Save(r); err != nil {
			return re.InternalServerError("", err)
		}
		audit.Write(p.app, action, "_secret:"+name, r.Id, re.Auth.Id, "superuser", re.RealIP(), map[string]any{})
		return re.JSON(200, map[string]any{"name": name, "stored": true})
	})
	g.DELETE("/{name}", func(re *core.RequestEvent) error {
		name := re.Request.PathValue("name")
		r, err := p.app.FindFirstRecordByData(SecretsCollection, "name", name)
		if err != nil {
			return re.NotFoundError("", nil)
		}
		if err := p.app.Delete(r); err != nil {
			return re.InternalServerError("", err)
		}
		audit.Write(p.app, "delete", "_secret:"+name, r.Id, re.Auth.Id, "superuser", re.RealIP(), map[string]any{})
		return re.NoContent(204)
	})
}

func parseNames(s string) []string {
	var out []string
	for _, x := range strings.Split(s, ",") {
		if x = strings.TrimSpace(x); secretName.MatchString(x) {
			out = append(out, x)
		}
	}
	return out
}
