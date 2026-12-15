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
	"time"

	"github.com/pocketbase/dbx"
	"github.com/segz7448/novabase/apis"
	"github.com/segz7448/novabase/core"
	"github.com/segz7448/novabase/tools/hook"
)

// Base is the URL prefix of the field encryption routes.
const Base = "/api/novabase/crypt"

const table = "_nb_crypt_rules"
const prefix = "enc:v1:"

var errInput = errors.New("invalid encryption rule")

// Rule encrypts one text field of one collection.
type Rule struct {
	Collection string `db:"collection" json:"collection"`
	Field      string `db:"field" json:"field"`
	Created    int64  `db:"created" json:"createdMs"`
}

// Register binds the rules table, the admin API and the read/write hooks.
func Register(app core.App) {
	app.OnBootstrap().BindFunc(func(e *core.BootstrapEvent) error {
		if err := e.Next(); err != nil {
			return err
		}
		_, err := app.DB().NewQuery(`CREATE TABLE IF NOT EXISTS _nb_crypt_rules (
   collection TEXT NOT NULL,field TEXT NOT NULL,created INTEGER NOT NULL,
   PRIMARY KEY(collection,field));`).Execute()
		return err
	})
	app.OnServe().BindFunc(func(e *core.ServeEvent) error {
		e.Router.GET(Base+"/rules", listRules).Bind(apis.RequireSuperuserAuth())
		e.Router.PUT(Base+"/rules", putRule).Bind(apis.RequireSuperuserAuth(), apis.BodyLimit(1024))
		e.Router.DELETE(Base+"/rules", deleteRule).Bind(apis.RequireSuperuserAuth(), apis.BodyLimit(1024))
		return e.Next()
	})
	encryptHook := func(e *core.RecordRequestEvent) error {
		if err := encryptRecord(e.App, e.Record); err != nil {
			return err
		}
		return e.Next()
	}
	app.OnRecordCreateRequest().Bind(&hook.Handler[*core.RecordRequestEvent]{Priority: -999, Func: encryptHook})
	app.OnRecordUpdateRequest().Bind(&hook.Handler[*core.RecordRequestEvent]{Priority: -999, Func: encryptHook})
	// every API response (create, update, view, list) passes through
	// EnrichRecord: restore the plaintext there, after the ciphertext
	// was safely stored
	app.OnRecordEnrich().BindFunc(func(e *core.RecordEnrichEvent) error {
		decryptRecord(e.App, e.Record)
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
func seal(key []byte, aad, value string) (string, error) {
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
	return prefix + base64.StdEncoding.EncodeToString(g.Seal(nonce, nonce, []byte(value), []byte(aad))), nil
}

func open(key []byte, aad, enc string) (string, error) {
	raw, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(enc, prefix))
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

// Rules returns the current rules.
func Rules(app core.App) []Rule {
	rows := []Rule{}
	_ = app.DB().NewQuery("SELECT collection,field,created FROM " + table + " ORDER BY collection,field").All(&rows)
	return rows
}

func rulesFor(app core.App, collection string) []Rule {
	out := []Rule{}
	for _, r := range Rules(app) {
		if r.Collection == collection {
			out = append(out, r)
		}
	}
	return out
}

func validateRule(app core.App, collection, field string) error {
	col, err := app.FindCachedCollectionByNameOrId(collection)
	if err != nil || col.Name == core.CollectionNameSuperusers {
		return errInput
	}
	f := col.Fields.GetByName(field)
	if f == nil || f.GetSystem() {
		return errInput
	}
	switch f.Type() {
	case "text", "email", "url", "editor":
		return nil
	}
	return errInput
}

func encryptRecord(app core.App, rec *core.Record) error {
	rules := rulesFor(app, rec.Collection().Name)
	if len(rules) == 0 {
		return nil
	}
	key, err := masterKey()
	if err != nil {
		return err
	}
	for _, r := range rules {
		v := rec.GetString(r.Field)
		if v == "" || strings.HasPrefix(v, prefix) {
			continue
		}
		enc, err := seal(key, r.Collection+"."+r.Field, v)
		if err != nil {
			return err
		}
		rec.Set(r.Field, enc)
	}
	return nil
}

func decryptRecord(app core.App, rec *core.Record) {
	rules := rulesFor(app, rec.Collection().Name)
	if len(rules) == 0 {
		return
	}
	key, err := masterKey()
	if err != nil {
		return
	}
	for _, r := range rules {
		v := rec.GetString(r.Field)
		if !strings.HasPrefix(v, prefix) {
			continue
		}
		if plain, err := open(key, r.Collection+"."+r.Field, v); err == nil {
			rec.Set(r.Field, plain)
		}
	}
}

// rewrite converts stored values one way (encrypt=true) or back.
func rewrite(app core.App, collection, field string, encrypt bool) (int, error) {
	key, err := masterKey()
	if err != nil {
		return 0, err
	}
	col, err := app.FindCachedCollectionByNameOrId(collection)
	if err != nil {
		return 0, errInput
	}
	rows := []struct {
		ID    string `db:"id"`
		Value string `db:"v"`
	}{}
	if err := app.DB().NewQuery("SELECT id," + field + " AS v FROM " + col.Name + " LIMIT 10000").All(&rows); err != nil {
		return 0, err
	}
	aad := collection + "." + field
	n := 0
	for _, row := range rows {
		var nv string
		if encrypt {
			if row.Value == "" || strings.HasPrefix(row.Value, prefix) {
				continue
			}
			if nv, err = seal(key, aad, row.Value); err != nil {
				return n, err
			}
		} else {
			if !strings.HasPrefix(row.Value, prefix) {
				continue
			}
			if nv, err = open(key, aad, row.Value); err != nil {
				continue // leave undecryptable values (wrong key) untouched
			}
		}
		if _, err := app.DB().NewQuery("UPDATE " + col.Name + " SET " + field + "={:v} WHERE id={:id}").Bind(dbx.Params{"v": nv, "id": row.ID}).Execute(); err != nil {
			return n, err
		}
		n++
	}
	return n, nil
}

// ---- admin API -----------------------------------------------------------

func listRules(e *core.RequestEvent) error {
	e.Response.Header().Set("Cache-Control", "no-store")
	return e.JSON(200, map[string]any{"items": Rules(e.App), "keySet": masterKeyOK()})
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
	if err := validateRule(e.App, in.Collection, in.Field); err != nil {
		return e.BadRequestError("The collection must exist and the field must be a text, email, url or editor field.", nil)
	}
	if _, err := masterKey(); err != nil {
		return e.BadRequestError(err.Error(), nil)
	}
	p := dbx.Params{"c": in.Collection, "f": in.Field, "now": time.Now().UnixMilli()}
	if _, err := e.App.DB().NewQuery("INSERT OR IGNORE INTO " + table + "(collection,field,created) VALUES({:c},{:f},{:now})").Bind(p).Execute(); err != nil {
		return e.InternalServerError("Could not save the rule.", nil)
	}
	// encrypt the existing backlog
	n, err := rewrite(e.App, in.Collection, in.Field, true)
	if err != nil {
		return e.InternalServerError("Saved the rule but the backlog encryption failed: values write encrypted from now on.", nil)
	}
	return e.JSON(http.StatusCreated, map[string]any{"saved": true, "encrypted": n})
}

func deleteRule(e *core.RequestEvent) error {
	var in ruleInput
	if e.BindBody(&in) != nil || in.Collection == "" || in.Field == "" {
		return e.BadRequestError("Pass a collection and a field.", nil)
	}
	result, err := e.App.DB().NewQuery("DELETE FROM " + table + " WHERE collection={:c} AND field={:f}").Bind(dbx.Params{"c": in.Collection, "f": in.Field}).Execute()
	if err != nil {
		return e.InternalServerError("Could not delete the rule.", nil)
	}
	if n, _ := result.RowsAffected(); n == 0 {
		return e.NotFoundError("Rule not found.", nil)
	}
	// restore stored values to plaintext; anything encrypted under a
	// different key is left as ciphertext
	decrypted, _ := rewrite(e.App, in.Collection, in.Field, false)
	return e.JSON(200, map[string]any{"deleted": true, "decrypted": decrypted})
}
