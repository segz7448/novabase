// Package fieldcrypt encrypts chosen text fields at rest with AES-256-GCM.
// Values are stored as ciphertext in SQLite (and therefore in backups and
// replicas), and decrypted transparently on API reads for anyone allowed to
// view the record. The key comes from NB_CRYPT_KEY (falling back to
// NB_SECRETS_KEY) and never touches the database. The protection is against
// copies of the database file: filtering and full-text search do not work on
// encrypted fields.
package fieldcrypt

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"net/http"
	"os"
	"strings"

	"github.com/pocketbase/dbx"
	"github.com/segz7448/novabase/apis"
	"github.com/segz7448/novabase/core"
	"github.com/segz7448/novabase/tools/hook"
	"github.com/segz7448/novabase/tools/router"
)

// Base is the URL prefix of the field encryption routes.
const Base = "/api/novabase/crypt"

const table = "_nb_crypt_rules"
const prefix = "enc:v1:"
const activeKey = "@novaFieldCryptEnabled"
const registeredKey = "@novaFieldCryptRegistered"

var errInput = errors.New("invalid encryption rule")

// Rule encrypts one text field of one collection.
type Rule struct {
	Collection string `db:"collection" json:"collection"`
	Field      string `db:"field" json:"field"`
	Created    int64  `db:"created" json:"createdMs"`
	Version    int    `db:"storage_version" json:"-"`
}

// Register binds the rules table, the admin API and the read/write hooks.
func Register(app core.App) {
	if app.Store().Get(registeredKey) != nil {
		return
	}
	app.Store().Set(registeredKey, true)
	app.OnBootstrap().Bind(&hook.Handler[*core.BootstrapEvent]{Priority: 9000, Func: func(e *core.BootstrapEvent) error {
		e.App.Store().Remove(activeKey)
		core.SetRecordStorageCodec(e.App, nil)
		if err := e.Next(); err != nil {
			return err
		}
		if err := provision(e.App); err != nil {
			return err
		}
		core.SetRecordStorageCodec(e.App, storageCodec{})
		e.App.Store().Set(activeKey, true)
		return nil
	}})
	protectSchema(app)
	app.OnServe().BindFunc(func(e *core.ServeEvent) error {
		e.Router.GET(Base+"/rules", listRules).Bind(apis.RequireSuperuserAuth())
		e.Router.PUT(Base+"/rules", putRule).Bind(apis.RequireSuperuserAuth(), apis.BodyLimit(1024))
		e.Router.DELETE(Base+"/rules", deleteRule).Bind(apis.RequireSuperuserAuth(), apis.BodyLimit(1024))
		return e.Next()
	})
}

// ---- key -----------------------------------------------------------------

func masterKey() ([]byte, error) {
	v := strings.TrimSpace(os.Getenv("NB_CRYPT_KEY"))
	if v == "" {
		v = strings.TrimSpace(os.Getenv("NB_SECRETS_KEY"))
	}
	if v == "" {
		return nil, errors.New("NB_CRYPT_KEY (or NB_SECRETS_KEY) is not set on the server")
	}
	if b, err := hex.DecodeString(v); err == nil && len(b) == 32 {
		return b, nil
	}
	if len(v) < 16 {
		return nil, errors.New("the key must be 64 hex characters or a passphrase of at least 16 characters")
	}
	h := sha256.Sum256([]byte(v))
	return h[:], nil
}

// seal encrypts with the field identity as additional data, so a ciphertext
// cannot be moved to another field or collection.
func seal(key []byte, envelope, aad, value string) (string, error) {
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
	return envelope + base64.StdEncoding.EncodeToString(g.Seal(nonce, nonce, []byte(value), []byte(aad))), nil
}

func open(key []byte, envelope, aad, enc string) (string, error) {
	if !strings.HasPrefix(enc, envelope) {
		return "", errInput
	}
	raw, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(enc, envelope))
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
	plain, err := g.Open(nil, raw[:g.NonceSize()], raw[g.NonceSize():], []byte(aad))
	if err != nil {
		return "", err
	}
	return string(plain), nil
}

// ---- rules ---------------------------------------------------------------

func validField(col *core.Collection, field string) bool {
	if col.IsView() || col.Name == core.CollectionNameSuperusers {
		return false
	}
	f := col.Fields.GetByName(field)
	if f == nil || f.GetSystem() {
		return false
	}
	if jsonEnvelope(col.Name, field) && f.Type() == "json" {
		return true
	}
	switch f.Type() {
	case "text", "email", "url", "editor":
		return true
	}
	return false
}

// ---- admin API -----------------------------------------------------------

func listRules(e *core.RequestEvent) error {
	e.Response.Header().Set("Cache-Control", "no-store")
	rows, err := allRules(e.App)
	if err != nil {
		return e.InternalServerError("Could not read encryption rules.", nil)
	}
	if rows == nil {
		rows = []Rule{}
	}
	return e.JSON(200, map[string]any{"items": rows, "keySet": masterKeyOK()})
}

func masterKeyOK() bool {
	_, err := masterKey()
	return err == nil
}

type ruleInput struct {
	Collection string `json:"collection"`
	Field      string `json:"field"`
}

func putRule(e *core.RequestEvent) error {
	e.Response.Header().Set("Cache-Control", "no-store")
	var in ruleInput
	if e.BindBody(&in) != nil || in.Collection == "" || in.Field == "" {
		return e.BadRequestError("Pass a collection and a text field.", nil)
	}
	col, err := e.App.FindCollectionByNameOrId(in.Collection)
	if err != nil || col.System || !validField(col, in.Field) {
		return e.BadRequestError("Choose a text, email, URL or editor field on a user collection.", nil)
	}
	if _, err := masterKey(); err != nil {
		return e.BadRequestError(err.Error(), nil)
	}
	n, err := enroll(e.App, col, in.Field)
	if err != nil {
		return e.InternalServerError("Could not encrypt the existing values; the rule was not changed.", nil)
	}

	return e.JSON(http.StatusCreated, map[string]any{"saved": true, "encrypted": n})
}

func deleteRule(e *core.RequestEvent) error {
	var in ruleInput
	if e.BindBody(&in) != nil || in.Collection == "" || in.Field == "" {
		return e.BadRequestError("Pass a collection and a field.", nil)
	}
	col, err := e.App.FindCollectionByNameOrId(in.Collection)
	if err != nil || col.System {
		return e.BadRequestError("Required system-field protection cannot be removed.", nil)
	}
	if _, err := masterKey(); err != nil {
		return e.BadRequestError(err.Error(), nil)
	}
	var n int
	err = e.App.RunInTransaction(func(tx core.App) error {
		r := Rule{Collection: col.Name, Field: in.Field}
		result, err := tx.DB().NewQuery("DELETE FROM " + table + " WHERE collection={:c} AND field={:f}").Bind(dbx.Params{"c": r.Collection, "f": r.Field}).Execute()
		if err != nil {
			return err
		}
		count, err := result.RowsAffected()
		if err != nil {
			return err
		}
		if count == 0 {
			return e.NotFoundError("Rule not found.", nil)
		}
		if err := guards(tx, r, false); err != nil {
			return err
		}
		n, err = rewrite(tx, r, false, "")
		return err
	})
	if err != nil {
		var api *router.ApiError
		if errors.As(err, &api) {
			return api
		}
		return e.InternalServerError("Could not authenticate all values; the rule was not changed.", nil)
	}
	return e.JSON(200, map[string]any{"deleted": true, "decrypted": n})
}
