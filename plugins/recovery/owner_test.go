package recovery

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/pocketbase/dbx"
	"github.com/segz7448/novabase"
	"github.com/segz7448/novabase/core"
	"github.com/segz7448/novabase/plugins/audit"
	"github.com/segz7448/novabase/plugins/sqlitereplica"
	"github.com/segz7448/novabase/tools/archive"
)

type ownerFixture struct {
	service                 *ownerService
	kit                     string
	code                    ownerProof
	file                    ownerProof
	admin, record, password string
}

func ta(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func fixture(t *testing.T) ownerFixture {
	t.Helper()
	var settingsKey [16]byte
	rand.Read(settingsKey[:])
	t.Setenv("NB_SETTINGS_KEY", hex.EncodeToString(settingsKey[:]))
	var fieldKey [32]byte
	rand.Read(fieldKey[:])
	t.Setenv("NB_CRYPT_KEY", hex.EncodeToString(fieldKey[:]))
	t.Setenv("NB_SECRETS_KEY", "")
	t.Setenv("NB_AUDIT_KEY", randomProof())
	base := t.TempDir()
	app := novabase.NewWithConfig(novabase.Config{DefaultDataDir: filepath.Join(base, "data")})
	audit.MustRegister(app, audit.Config{})
	ta(t, app.Bootstrap())
	t.Cleanup(func() { _ = app.ClearBootstrap() })
	c := core.NewBaseCollection("recovery_notes")
	c.Fields.Add(&core.TextField{Name: "title"})
	ta(t, app.Save(c))
	note := core.NewRecord(c)
	note.Set("title", "durable fixture note")
	ta(t, app.Save(note))
	admins, err := app.FindCollectionByNameOrId(core.CollectionNameSuperusers)
	ta(t, err)
	admin := core.NewRecord(admins)
	admin.SetEmail("owner@example.invalid")
	password := admin.SetRandomPassword()
	ta(t, app.Save(admin))
	service := &ownerService{app: app, version: "recovery-tests", root: filepath.Join(base, "rescue")}
	kit, err := service.createKit(t.Context(), filepath.Join(base, "kit"), false, ownerProof{})
	ta(t, err)
	code, err := os.ReadFile(filepath.Join(kit, "recovery-code.txt"))
	ta(t, err)
	file, err := os.ReadFile(filepath.Join(kit, "nova-recovery.json"))
	ta(t, err)
	return ownerFixture{service: service, kit: kit, code: ownerProof{Code: strings.TrimSpace(string(code))}, file: ownerProof{Signed: file}, admin: admin.Id, record: note.Id, password: password}
}

func (f ownerFixture) ensureSurvives(t *testing.T, dir string, checkAudit bool) {
	t.Helper()
	app := novabase.NewWithConfig(novabase.Config{DefaultDataDir: dir})
	audit.MustRegister(app, audit.Config{})
	service := ownerService{app: app, version: f.service.version, root: f.service.root}
	r, err := service.inspect(t.Context())
	ta(t, err)
	if r.fault != "" || r.admins != 1 || r.records != 1 {
		t.Fatalf("unexpected health or counts: %q, %d admins, %d records", r.fault, r.admins, r.records)
	}
	if r.state.keyID != "" {
		core.SetManagedSettingsKey(app, r.settingsKey)
	}
	if r.state.auditKeyID != "" {
		audit.SetManagedRecoveryKey(app, r.auditKey)
	}
	ta(t, app.Bootstrap())
	defer app.ClearBootstrap()
	note, err := app.FindRecordById("recovery_notes", f.record)
	ta(t, err)
	if note.GetString("title") != "durable fixture note" {
		t.Fatal("record contents changed")
	}
	admin, err := app.FindRecordById(core.CollectionNameSuperusers, f.admin)
	ta(t, err)
	if !admin.ValidatePassword(f.password) {
		t.Fatal("the same superuser password no longer works")
	}
	if checkAudit {
		count, _, gap, err := audit.Verify(app)
		ta(t, err)
		if count != 1 || gap != "" {
			t.Fatal("new audit chain is not valid")
		}
	}
}

func fixtureAudit(t *testing.T, f ownerFixture) (string, string) {
	t.Helper()
	app := f.service.app
	var id, hash string
	ta(t, app.DB().NewQuery(`SELECT id,hash FROM _nb_audit WHERE collection='recovery_notes' LIMIT 1`).Row(&id, &hash))
	key, err := hex.DecodeString(os.Getenv("NB_CRYPT_KEY"))
	ta(t, err)
	b, err := aes.NewCipher(key)
	ta(t, err)
	g, err := cipher.NewGCM(b)
	ta(t, err)
	nonce := make([]byte, g.NonceSize())
	rand.Read(nonce)
	sealed := g.Seal(nonce, nonce, []byte(`{"fixture":{"new":"example"}}`), []byte("_nb_audit\x00diff\x00"+id))
	value := strconv.Quote("enc:v2:" + base64.StdEncoding.EncodeToString(sealed))
	_, err = app.DB().NewQuery(`UPDATE _nb_audit SET diff={:v} WHERE id={:id}`).Bind(dbx.Params{"v": value, "id": id}).Execute()
	ta(t, err)
	return id, hash
}

func TestOwnerRecoveryMatrix(t *testing.T) {
	for _, tc := range []struct {
		name                      string
		settingsFault, auditFault bool
		signed                    bool
	}{
		{"MissingSettingsKey", true, false, false},
		{"WrongSettingsKey", true, false, true},
		{"UnreadableSettings", true, false, false},
		{"UnreadableAuditValue", false, true, true},
		{"MissingSettingsAndAuditKeys", true, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := fixture(t)
			var auditID, hash string
			if tc.auditFault {
				auditID, hash = fixtureAudit(t, f)
			}
			if tc.name == "UnreadableSettings" {
				_, err := f.service.app.DB().NewQuery(`UPDATE _params SET value='{"meta":41}' WHERE id='settings'`).Execute()
				ta(t, err)
			}
			ta(t, f.service.app.ClearBootstrap())
			switch tc.name {
			case "MissingSettingsKey", "MissingSettingsAndAuditKeys":
				t.Setenv("NB_SETTINGS_KEY", "")
			case "WrongSettingsKey":
				t.Setenv("NB_SETTINGS_KEY", randomID())
			}
			if tc.auditFault {
				t.Setenv("NB_CRYPT_KEY", "")
			}
			r, err := f.service.inspect(t.Context())
			ta(t, err)
			if !r.repairable || r.settingsFault != tc.settingsFault || r.auditFault != tc.auditFault {
				t.Fatalf("incorrect startup diagnosis %q", r.fault)
			}
			handler, err := f.service.Prepare(t.Context())
			ta(t, err)
			if handler == nil {
				t.Fatal("normal routes would have started")
			}
			if _, err = f.service.repair(t.Context(), ownerProof{Code: randomProof()}, r.plan); !errors.Is(err, errProof) {
				t.Fatalf("invalid proof did not fail: %v", err)
			}
			if hasSnapshot(f.service.root) {
				t.Fatal("a denied repair wrote a rescue snapshot")
			}
			p := f.code
			if tc.signed {
				p = f.file
			}
			result, err := f.service.repair(t.Context(), p, r.plan)
			ta(t, err)
			if tc.settingsFault != result.SettingsReset {
				t.Fatal("incorrect settings reset report")
			}
			if tc.auditFault && result.Quarantined != 1 {
				t.Fatal("expected one quarantined audit value")
			}
			verified, err := verifySnapshot(t.Context(), result.Snapshot)
			ta(t, err)
			proofDB, err := sqlitereplica.OpenReadOnly(filepath.Join(result.Snapshot, "data.db"))
			ta(t, err)
			t.Cleanup(func() { _ = proofDB.Close() })
			var old []byte
			ta(t, proofDB.QueryRow(`SELECT CAST(value AS TEXT) FROM _params WHERE id='settings'`).Scan(&old))
			if !bytes.Equal(old, r.rawSettings) || verified.Reason != "owner-repair" {
				t.Fatal("rescue snapshot did not retain the original settings row")
			}
			if tc.auditFault {
				db, err := sqlitereplica.OpenReadOnly(f.service.path("data.db"))
				ta(t, err)
				defer db.Close()
				var saved string
				ta(t, db.QueryRow(`SELECT original_hash FROM _nb_owner_quarantine WHERE original_id=? AND unreadable=1`, auditID).Scan(&saved))
				if saved != hash {
					t.Fatal("original audit ID/hash were not retained")
				}
			}
			f.ensureSurvives(t, f.service.app.DataDir(), tc.auditFault)
		})
	}
}

func TestOwnerRecoveryFromEmptyDeployment(t *testing.T) {
	f := fixture(t)
	ta(t, f.service.app.ClearBootstrap())
	r, err := f.service.inspect(t.Context())
	ta(t, err)
	snap, err := f.service.snapshot(t.Context(), "test-empty-deployment", r)
	ta(t, err)
	displaced := f.service.app.DataDir() + "-original"
	ta(t, os.Rename(f.service.app.DataDir(), displaced))
	ta(t, os.Mkdir(f.service.app.DataDir(), 0700))
	r, err = f.service.inspect(t.Context())
	ta(t, err)
	if r.fresh || r.fault == "" {
		t.Fatal("empty deployment was mistaken for a fresh install")
	}
	ta(t, f.service.restoreSnapshot(t.Context(), filepath.Base(snap), f.file))
	if err = f.service.restoreSnapshot(t.Context(), filepath.Base(snap), f.file); err == nil {
		t.Fatal("the snapshot restore could overwrite an existing deployment")
	}
	t.Setenv("NB_SETTINGS_KEY", "")
	r, err = f.service.inspect(t.Context())
	ta(t, err)
	if !r.settingsFault {
		t.Fatal("missing key on the rescued database was not detected")
	}
	result, err := f.service.repair(t.Context(), f.code, r.plan)
	ta(t, err)
	if !result.SettingsReset {
		t.Fatal("the rescued database was not repaired")
	}
	f.ensureSurvives(t, f.service.app.DataDir(), false)
}

func TestOwnerBackupBootAndRestore(t *testing.T) {
	f := fixture(t)
	const backup = "owner-proof.zip"
	ta(t, f.service.app.CreateBackup(t.Context(), backup))
	src := f.service.path(filepath.Join(core.LocalBackupsDirName, backup))
	_, err := verifyBackup(t.Context(), src, f.service.app)
	ta(t, err)
	restored := filepath.Join(t.TempDir(), "isolated")
	ta(t, archive.Extract(src, restored))
	f.ensureSurvives(t, restored, false)
	t.Setenv("NB_SETTINGS_KEY", "")
	if _, err = verifyBackup(t.Context(), src, f.service.app); err == nil {
		t.Fatal("encrypted backup was called healthy without its key")
	}
}

func TestRecoveryPlanAGTAndReplay(t *testing.T) {
	f := fixture(t)
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	ta(t, err)
	ta(t, f.service.proveKit(t.Context(), f.code, pub))
	ta(t, f.service.app.ClearBootstrap())
	t.Setenv("NB_SETTINGS_KEY", "")
	r, err := f.service.inspect(t.Context())
	ta(t, err)
	file := signedProof{Version: 1, Kind: "agt-owner-approval", Kit: r.state.kit, Token: randomID(), Plan: r.plan, Expires: time.Now().Add(time.Minute).Unix()}
	pack := func(x signedProof) ownerProof {
		x.Signature = ed25519.Sign(priv, x.signedBytes())
		data, err := json.Marshal(x)
		ta(t, err)
		return ownerProof{Signed: data}
	}
	wrong := file
	wrong.Plan = randomProof()
	if _, err = f.service.repair(t.Context(), pack(wrong), r.plan); !errors.Is(err, errProof) {
		t.Fatal("AGT proof accepted against a different plan")
	}
	expired := file
	expired.Expires = time.Now().Add(-time.Minute).Unix()
	if _, err = f.service.repair(t.Context(), pack(expired), r.plan); !errors.Is(err, errProof) {
		t.Fatal("expired AGT proof was accepted")
	}
	_, err = f.service.repair(t.Context(), pack(file), r.plan)
	ta(t, err)
	if _, err = f.service.repair(t.Context(), pack(file), r.plan); err == nil {
		t.Fatal("an old approved plan can be replayed")
	}
	f.ensureSurvives(t, f.service.app.DataDir(), false)
}

func TestRecoveryNoPublicRoutesOrCrossOriginProof(t *testing.T) {
	f := fixture(t)
	ta(t, f.service.app.ClearBootstrap())
	t.Setenv("NB_SETTINGS_KEY", "")
	handler, err := f.service.Prepare(t.Context())
	ta(t, err)
	cases := map[string]int{"/api/health": 503, healthRecoveryPath: 503, screenPath: 200, "/api/collections/recovery_notes/records": 404, "/_/assets/main.js": 404, "/api/backups": 404}
	for path, want := range cases {
		w := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "http://127.0.0.1"+path, nil)
		req.RemoteAddr = "127.0.0.1:32123"
		handler.ServeHTTP(w, req)
		if w.Code != want || strings.Contains(w.Body.String(), f.admin) || strings.Contains(w.Body.String(), "durable fixture note") {
			t.Fatalf("wrong recovery response for %s", path)
		}
		if w.Header().Get("Cache-Control") != "no-store" {
			t.Fatal("recovery pages must not cache")
		}
	}
	form := func(origin, remote string) int {
		var body bytes.Buffer
		m := multipart.NewWriter(&body)
		ta(t, m.WriteField("action", "preview"))
		ta(t, m.WriteField("code", f.code.Code))
		ta(t, m.Close())
		req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1"+screenPath, &body)
		req.Header.Set("Content-Type", m.FormDataContentType())
		req.Header.Set("Origin", origin)
		req.RemoteAddr = remote
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, req)
		if strings.Contains(w.Body.String(), f.code.Code) {
			t.Fatal("code echoed into the browser response")
		}
		return w.Code
	}
	if got := form("http://not-local.invalid", "127.0.0.1:32123"); got != 403 {
		t.Fatal("cross-origin owner proof was accepted")
	}
	if got := form("http://127.0.0.1", "192.0.2.1:32123"); got != 403 {
		t.Fatal("remote plain HTTP owner proof was accepted")
	}
	if got := form("http://127.0.0.1", "127.0.0.1:32123"); got != 200 {
		t.Fatal("local same-origin owner proof did not work")
	}
	if hasSnapshot(f.service.root) {
		t.Fatal("reviewing the plan must not apply it")
	}
	r, err := f.service.inspect(t.Context())
	ta(t, err)
	_, err = f.service.repair(t.Context(), f.file, r.plan)
	ta(t, err)
	f.ensureSurvives(t, f.service.app.DataDir(), false)
}

func TestRecoveryKitRotation(t *testing.T) {
	f := fixture(t)
	root := filepath.Join(t.TempDir(), "new-kit")
	_, err := f.service.createKit(t.Context(), root, true, f.file)
	ta(t, err)
	if err = f.service.proveKit(t.Context(), f.code, nil); !errors.Is(err, errProof) {
		t.Fatal("retired recovery code was accepted")
	}
	if err = f.service.proveKit(t.Context(), f.file, nil); !errors.Is(err, errProof) {
		t.Fatal("retired signed recovery file was accepted")
	}
	data, err := os.ReadFile(filepath.Join(root, "nova-recovery.json"))
	ta(t, err)
	ta(t, f.service.proveKit(t.Context(), ownerProof{Signed: data}, nil))
	ta(t, f.service.app.ClearBootstrap())
	f.ensureSurvives(t, f.service.app.DataDir(), false)
}
