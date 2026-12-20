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
	if !strings.HasPrefix(stored, storagePrefix) {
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
	if stored := storedNotes(t, f, rec["id"].(string)); !strings.HasPrefix(stored, storagePrefix) {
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
	if stored := storedNotes(t, f, rec["id"].(string)); !strings.HasPrefix(stored, storagePrefix) {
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
	if _, err := openStorage(key, "patients", "name", rec["id"].(string), stored); err == nil {
		t.Fatal("ciphertext opened under a different field")
	}
	if plain, err := openStorage(key, "patients", "notes", rec["id"].(string), stored); err != nil || plain != "bound value" {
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
	if !validField(col, "secret") {
		t.Fatal("invalid fixture field")
	}
	if _, err := enroll(app, col, "secret"); err != nil {
		t.Fatal(err)
	}
	// writes fail loudly without a key rather than storing plaintext
	rec := core.NewRecord(col)
	rec.Set("secret", "x")
	if err := app.Save(rec); err == nil {
		t.Fatal("encrypted without a key")
	}
}

func TestModelPersistenceAndAuthenticatedStorageGuard(t *testing.T) {
	f := setup(t)
	col, err := f.app.FindCollectionByNameOrId("patients")
	if err != nil {
		t.Fatal(err)
	}
	if code, _ := do(t, f, "PUT", Base+"/rules", f.adminToken, map[string]string{"collection": col.Id, "field": "notes"}); code != 201 {
		t.Fatal(code)
	}
	rec := core.NewRecord(col)
	rec.Set("name", "fixture")
	rec.Set("notes", "enc:v1:literal fixture text")
	if err := f.app.SaveNoValidate(rec); err != nil {
		t.Fatal(err)
	}
	stored := storedNotes(t, f, rec.Id)
	if !strings.HasPrefix(stored, storagePrefix) || strings.Contains(stored, "literal") {
		t.Fatal("wrong storage envelope")
	}
	loaded, err := f.app.FindRecordById(col, rec.Id)
	if err != nil || loaded.GetString("notes") != "enc:v1:literal fixture text" {
		t.Fatal("model roundtrip failed", err)
	}
	loaded.Set("notes", "new synthetic note")
	if err := f.app.RunInTransaction(func(tx core.App) error { return tx.Save(loaded) }); err != nil {
		t.Fatal(err)
	}
	other := addPatient(t, f, "other", "other note")
	for _, rejected := range []string{"not encrypted", "enc:v2:invalid fixture", stored} {
		_, err := f.app.DB().Update("patients", dbx.Params{"notes": rejected}, dbx.HashExp{"id": other["id"]}).Execute()
		if err == nil {
			t.Fatal("database accepted a value without the destination row's authentication")
		}
	}
	if _, err := f.app.DB().Insert("patients", dbx.Params{"id": "fixtureinsert01", "name": "raw fixture", "notes": "not encrypted"}).Execute(); err == nil {
		t.Fatal("direct insert accepted plaintext")
	}
	if err := f.app.Bootstrap(); err != nil {
		t.Fatal(err)
	}
	key := "mock different key phrase number two"
	t.Setenv("NB_CRYPT_KEY", key)
	if err := f.app.Bootstrap(); err == nil {
		t.Fatal("restart with wrong key did not fail closed")
	}
}

func TestLegacyMigrationRollbackAndRetriableCompletion(t *testing.T) {
	f := setup(t)
	a := addPatient(t, f, "A", "first plaintext")
	b := addPatient(t, f, "B", "second plaintext")
	key, err := masterKey()
	if err != nil {
		t.Fatal(err)
	}
	legacy, err := seal(key, prefix, "patients.notes", "authentic old value")
	if err != nil {
		t.Fatal(err)
	}
	vals := []string{legacy, "enc:v1:invalid legacy fixture"}
	ids := []string{a["id"].(string), b["id"].(string)}
	for i, id := range ids {
		if _, err := f.app.DB().Update("patients", dbx.Params{"notes": vals[i]}, dbx.HashExp{"id": id}).Execute(); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := f.app.DB().NewQuery(`INSERT INTO _nb_crypt_rules (collection,field,created) VALUES ('patients','notes',1)`).Execute(); err != nil {
		t.Fatal(err)
	}
	if err := f.app.Bootstrap(); err == nil {
		t.Fatal("malformed prior value did not block migration")
	}
	for i, id := range ids {
		if storedNotes(t, f, id) != vals[i] {
			t.Fatal("a failed migration modified the fixture")
		}
	}
	if _, err := f.app.DB().Update("patients", dbx.Params{"notes": "approved synthetic legacy plaintext"}, dbx.HashExp{"id": ids[1]}).Execute(); err != nil {
		t.Fatal(err)
	}
	if err := f.app.Bootstrap(); err != nil {
		t.Fatal(err)
	}
	for i, want := range []string{"authentic old value", "approved synthetic legacy plaintext"} {
		rec, err := f.app.FindRecordById("patients", ids[i])
		if err != nil || rec.GetString("notes") != want {
			t.Fatalf("legacy roundtrip %d: %v", i, err)
		}
		if !strings.HasPrefix(storedNotes(t, f, ids[i]), storagePrefix) {
			t.Fatal("still using legacy storage")
		}
	}
}
