package recovery

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"

	"github.com/pocketbase/dbx"
	"github.com/segz7448/novabase/apis"
	"github.com/segz7448/novabase/core"
	"github.com/segz7448/novabase/plugins/audit"
	"github.com/segz7448/novabase/plugins/fieldcrypt"
	"golang.org/x/crypto/bcrypt"
)

// Start the real core and HTTP routes on the extracted copy. Do not invoke
// operator hooks, start scheduled jobs, bind a network port, or make any live
// identity/provider calls. The synthetic administrator only exists in the
// private temporary copy and its random password and token are never printed.
func bootBackupProof(ctx context.Context, data string, sources ...core.App) error {
	conf := core.BaseAppConfig{DataDir: data}
	if len(sources) > 0 {
		conf.EncryptionEnv = sources[0].EncryptionEnv()
	}
	app := core.NewBaseApp(conf)
	if len(sources) > 0 {
		st, err := getStateFromDB(ctx, filepath.Join(data, "data.db"))
		if err != nil {
			return errors.New("the recovery state in the backup cannot be read")
		}
		source := ownerService{app: sources[0]}
		if st.auditKeyID != "" {
			key, err := source.readManagedKey(st.auditKeyID)
			if err != nil {
				return errors.New("the backup's locally managed audit signing key is not available to this deployment")
			}
			audit.SetManagedRecoveryKey(app, key)
		}
		if st.keyID != "" {
			key, err := source.activeKey(st)
			if err != nil {
				return errors.New("the backup's locally managed settings key is not available to this deployment")
			}
			core.SetManagedSettingsKey(app, key)
		}
	}
	fieldcrypt.Register(app)
	if err := app.Bootstrap(); err != nil {
		_ = app.ClearBootstrap()
		return errors.New("the isolated NovaBase instance could not start; check the original settings and field keys")
	}
	defer app.ClearBootstrap()
	cols, err := app.FindAllCollections()
	if err != nil || len(cols) == 0 {
		return errors.New("the isolated NovaBase instance could not load its collections")
	}
	admins, err := app.FindAllRecords(core.CollectionNameSuperusers)
	if err != nil || len(admins) == 0 {
		return errors.New("the isolated NovaBase instance has no readable superusers")
	}
	var signInReady bool
	for _, admin := range admins {
		if admin.Email() == core.DefaultInstallerEmail {
			continue
		}
		value, ok := admin.GetRaw(core.FieldNamePassword).(*core.PasswordFieldValue)
		if ok && admin.Email() != "" && admin.TokenKey() != "" {
			if _, err := bcrypt.Cost([]byte(value.Hash)); err == nil {
				signInReady = true
				break
			}
		}
	}
	if !signInReady {
		return errors.New("the isolated NovaBase instance has no existing superuser with a usable password hash")
	}
	collection, err := app.FindCachedCollectionByNameOrId(core.CollectionNameSuperusers)
	if err != nil || !collection.PasswordAuth.Enabled || !slices.Contains(collection.PasswordAuth.IdentityFields, core.FieldNameEmail) {
		return errors.New("superuser password sign-in is not configured for email")
	}
	probe := core.NewRecord(collection)
	probe.SetEmail("backup-check-" + randomID() + "@example.invalid")
	password := probe.SetRandomPassword()
	if err := app.Save(probe); err != nil {
		return errors.New("the isolated instance could not prepare the synthetic sign-in check")
	}
	router, err := apis.NewRouter(app)
	if err != nil {
		return errors.New("the isolated API routes could not start")
	}
	mux, err := router.BuildMux()
	if err != nil {
		return errors.New("the isolated API routes could not start")
	}
	health := httptest.NewRecorder()
	mux.ServeHTTP(health, httptest.NewRequestWithContext(ctx, http.MethodGet, "/api/health", nil))
	if health.Code != http.StatusOK {
		return errors.New("the isolated NovaBase health endpoint did not pass")
	}
	body, err := json.Marshal(map[string]string{"identity": probe.Email(), "password": password})
	if err != nil {
		return err
	}
	defer clear(body)
	req := httptest.NewRequestWithContext(ctx, http.MethodPost, "/api/collections/_superusers/auth-with-password", bytes.NewReader(body))
	req.RemoteAddr = "127.0.0.1:1234"
	req.Header.Set("Content-Type", "application/json")
	auth := httptest.NewRecorder()
	mux.ServeHTTP(auth, req)
	if n, err := app.CountRecords(core.CollectionNameSuperusers, dbx.Not(dbx.HashExp{"id": probe.Id})); err != nil || n != int64(len(admins)) {
		return errors.New("the restored superuser count did not match")
	}
	// A configured MFA challenge is ready for its next factor, not a full
	// sign-in. Do not send codes or impersonate an existing administrator.
	if auth.Code == http.StatusUnauthorized && collection.MFA.Enabled {
		var challenge struct {
			MFAID string `json:"mfaId"`
		}
		if json.Unmarshal(auth.Body.Bytes(), &challenge) == nil && challenge.MFAID != "" {
			return nil
		}
	}
	if auth.Code != http.StatusOK {
		return errors.New("the isolated NovaBase sign-in check did not pass")
	}
	var response struct {
		Token string `json:"token"`
	}
	if json.Unmarshal(auth.Body.Bytes(), &response) != nil || response.Token == "" {
		return errors.New("the isolated NovaBase sign-in did not issue a token")
	}
	return nil
}
