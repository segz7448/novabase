package fieldcrypt

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/pocketbase/dbx"

	"github.com/segz7448/novabase"
	"github.com/segz7448/novabase/apis"
	"github.com/segz7448/novabase/core"
)

type fixture struct {
	app        *novabase.NovaBase
	h          http.Handler
	adminToken string
	userToken  string
	user       *core.Record
}

func setup(t *testing.T) *fixture {
	t.Helper()
	t.Setenv("NB_CRYPT_KEY", "test-passphrase-for-fieldcrypt-0123456789")
	app := novabase.NewWithConfig(novabase.Config{DefaultDataDir: t.TempDir(), HideStartBanner: true})
	Register(app)
	if err := app.Bootstrap(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { app.ResetBootstrapState() })

	col := core.NewCollection("base", "patients")
	col.Fields.Add(
		&core.TextField{Name: "name", Required: true},
		&core.TextField{Name: "notes"},
		&core.NumberField{Name: "age"},
	)
	if err := app.Save(col); err != nil {
		t.Fatal(err)
	}

	supers, _ := app.FindCollectionByNameOrId(core.CollectionNameSuperusers)
	su := core.NewRecord(supers)
	su.Set("email", "crypt-admin@b.test")
	su.SetPassword("password123456")
	if err := app.Save(su); err != nil {
		t.Fatal(err)
	}
	at, _ := su.NewAuthToken()
	users, _ := app.FindCollectionByNameOrId("users")
	u := core.NewRecord(users)
	u.Set("email", "crypt@b.test")
	u.SetPassword("password123456")
	if err := app.Save(u); err != nil {
		t.Fatal(err)
	}
	ut, _ := u.NewAuthToken()

	r, err := apis.NewRouter(app)
	if err != nil {
		t.Fatal(err)
	}
	if err := app.OnServe().Trigger(&core.ServeEvent{App: app, Router: r}); err != nil {
		t.Fatal(err)
	}
	h, err := r.BuildMux()
	if err != nil {
		t.Fatal(err)
	}
	return &fixture{app: app, h: h, adminToken: at, userToken: ut, user: u}
}

func do(t *testing.T, f *fixture, method, path, token string, body any) (int, map[string]any) {
	t.Helper()
	var reader io.Reader
	if body != nil {
		raw, _ := json.Marshal(body)
		reader = strings.NewReader(string(raw))
	}
	req := httptest.NewRequest(method, path, reader)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if token != "" {
		req.Header.Set("Authorization", token)
	}
	rec := httptest.NewRecorder()
	f.h.ServeHTTP(rec, req)
	var out map[string]any
	if rec.Body.Len() > 0 {
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
	}
	return rec.Code, out
}

func addPatient(t *testing.T, f *fixture, name, notes string) map[string]any {
	t.Helper()
	code, out := do(t, f, "POST", "/api/collections/patients/records", f.adminToken, map[string]any{"name": name, "notes": notes, "age": 42})
	if code != 200 {
		t.Fatalf("create: %d %v", code, out)
	}
	return out
}

func storedNotes(t *testing.T, f *fixture, id string) string {
	t.Helper()
	var v string
	if err := f.app.DB().Select("notes").From("patients").Where(dbx.HashExp{"id": id}).Row(&v); err != nil {
		t.Fatal(err)
	}
	return v
}

func TestWriteEncryptsReadDecrypts(t *testing.T) {
	f := setup(t)
	if code, _ := do(t, f, "PUT", Base+"/rules", f.adminToken, map[string]string{"collection": "patients", "field": "notes"}); code != 201 {
		t.Fatalf("rule: %d", code)
	}
	rec := addPatient(t, f, "Ann", "secret diagnosis")
	// API response is plaintext
	if rec["notes"] != "secret diagnosis" {
		t.Fatalf("response: %v", rec["notes"])
	}
	// the database holds ciphertext
	stored := storedNotes(t, f, rec["id"].(string))
	if !strings.HasPrefix(stored, prefix) {
		t.Fatalf("stored plaintext: %q", stored)
	}
	// reads decrypt: view
	code, out := do(t, f, "GET", "/api/collections/patients/records/"+rec["id"].(string), f.adminToken, nil)
	if code != 200 || out["notes"] != "secret diagnosis" {
		t.Fatalf("view: %d %v", code, out)
	}
	// reads decrypt: list
	code, out = do(t, f, "GET", "/api/collections/patients/records", f.adminToken, nil)
	if code != 200 || out["items"].([]any)[0].(map[string]any)["notes"] != "secret diagnosis" {
		t.Fatalf("list: %d %v", code, out)
	}
	// updates re-encrypt
	code, out = do(t, f, "PATCH", "/api/collections/patients/records/"+rec["id"].(string), f.adminToken, map[string]any{"notes": "updated secret"})
	if code != 200 || out["notes"] != "updated secret" {
		t.Fatalf("update: %d %v", code, out)
	}
	if stored := storedNotes(t, f, rec["id"].(string)); !strings.HasPrefix(stored, prefix) {
		t.Fatalf("update stored plaintext: %q", stored)
	}
	// untouched fields stay normal
	if stored := storedNotes(t, f, rec["id"].(string)); strings.Contains(stored, "updated secret") {
		t.Fatal("plaintext leaked")
	}
}

func TestBacklogEncryptOnRuleCreate(t *testing.T) {
	f := setup(t)
	// rows exist before the rule
	rec := addPatient(t, f, "Bob", "pre-existing note")
	if stored := storedNotes(t, f, rec["id"].(string)); !strings.HasPrefix(stored, "pre-existing") {
		t.Fatalf("pre-rule stored: %q", stored)
	}
	code, out := do(t, f, "PUT", Base+"/rules", f.adminToken, map[string]string{"collection": "patients", "field": "notes"})
	if code != 201 || out["encrypted"] != float64(1) {
		t.Fatalf("rule: %d %v", code, out)
	}
	if stored := storedNotes(t, f, rec["id"].(string)); !strings.HasPrefix(stored, prefix) {
		t.Fatalf("backlog not encrypted: %q", stored)
	}
	// deleting the rule restores plaintext
	code, out = do(t, f, "DELETE", Base+"/rules", f.adminToken, map[string]string{"collection": "patients", "field": "notes"})
	if code != 200 || out["decrypted"] != float64(1) {
		t.Fatalf("delete rule: %d %v", code, out)
	}
	if stored := storedNotes(t, f, rec["id"].(string)); stored != "pre-existing note" {
		t.Fatalf("after delete: %q", stored)
	}
}

func TestCiphertextBoundToField(t *testing.T) {
	f := setup(t)
	do(t, f, "PUT", Base+"/rules", f.adminToken, map[string]string{"collection": "patients", "field": "notes"})
	rec := addPatient(t, f, "Cid", "bound value")
	stored := storedNotes(t, f, rec["id"].(string))
	// move the ciphertext to another field identity: decryption must fail
	key, err := masterKey()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := open(key, "patients.name", stored); err == nil {
		t.Fatal("ciphertext opened under a different field")
	}
	if plain, err := open(key, "patients.notes", stored); err != nil || plain != "bound value" {
		t.Fatalf("open: %v %q", err, plain)
	}
}

func TestRuleValidationAndAuthz(t *testing.T) {
	f := setup(t)
	// number field rejected
	code, _ := do(t, f, "PUT", Base+"/rules", f.adminToken, map[string]string{"collection": "patients", "field": "age"})
	if code != 400 {
		t.Fatalf("number field: %d", code)
	}
	// unknown field
	code, _ = do(t, f, "PUT", Base+"/rules", f.adminToken, map[string]string{"collection": "patients", "field": "nope"})
	if code != 400 {
		t.Fatalf("unknown field: %d", code)
	}
	// unknown collection
	code, _ = do(t, f, "PUT", Base+"/rules", f.adminToken, map[string]string{"collection": "nope", "field": "notes"})
	if code != 400 {
		t.Fatalf("unknown collection: %d", code)
	}
	// non-superuser
	code, _ = do(t, f, "PUT", Base+"/rules", f.userToken, map[string]string{"collection": "patients", "field": "notes"})
	if code != 401 && code != 403 {
		t.Fatalf("user rule: %d", code)
	}
	code, out := do(t, f, "GET", Base+"/rules", f.adminToken, nil)
	if code != 200 || out["keySet"] != true {
		t.Fatalf("list: %d %v", code, out)
	}
}

func TestMissingKey(t *testing.T) {
	t.Setenv("NB_CRYPT_KEY", "")
	t.Setenv("NB_SECRETS_KEY", "")
	app := novabase.NewWithConfig(novabase.Config{DefaultDataDir: t.TempDir(), HideStartBanner: true})
	Register(app)
	if err := app.Bootstrap(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { app.ResetBootstrapState() })
	col := core.NewCollection("base", "things")
	col.Fields.Add(&core.TextField{Name: "secret"})
	if err := app.Save(col); err != nil {
		t.Fatal(err)
	}
	if err := validateRule(app, "things", "secret"); err != nil {
		t.Fatal(err)
	}
	if _, err := app.DB().NewQuery("INSERT INTO " + table + "(collection,field,created) VALUES('things','secret',1)").Execute(); err != nil {
		t.Fatal(err)
	}
	// writes fail loudly without a key rather than storing plaintext
	rec := core.NewRecord(col)
	rec.Set("secret", "x")
	if err := encryptRecord(app, rec); err == nil {
		t.Fatal("encrypted without a key")
	}
}
