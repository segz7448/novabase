// Package passkeys adds opt-in discoverable WebAuthn to application auth collections.
package passkeys

import (
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/go-webauthn/webauthn/protocol"
	"github.com/go-webauthn/webauthn/webauthn"
	"github.com/pocketbase/dbx"
	"github.com/segz7448/novabase/apis"
	"github.com/segz7448/novabase/core"
	"github.com/segz7448/novabase/tools/security"
)

const ttl = 2 * time.Minute
const maxKeys = 12

var actionID = regexp.MustCompile(`^[A-Za-z0-9]{40}$`)
var collectionName = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_]{0,99}$`)
var invalid = errors.New("passkey ceremony is invalid or expired")
var capacity = errors.New("passkey capacity reached")

type service struct {
	web    *webauthn.WebAuthn
	origin string
	names  map[string]bool
}

type account struct {
	id          []byte
	name        string
	record      *core.Record
	credentials []webauthn.Credential
}

func (u *account) WebAuthnID() []byte                         { return u.id }
func (u *account) WebAuthnName() string                       { return u.name }
func (u *account) WebAuthnDisplayName() string                { return u.name }
func (u *account) WebAuthnCredentials() []webauthn.Credential { return u.credentials }

func Register(app core.App, origin, names string) error {
	s := &service{names: map[string]bool{}}
	if origin != "" || names != "" {
		parsed, err := url.Parse(origin)
		if err != nil || parsed.User != nil || parsed.Host == "" || parsed.Path != "" || parsed.ForceQuery || parsed.RawQuery != "" || parsed.Fragment != "" {
			return errors.New("passkeys require an exact web origin, without trailing slash")
		}
		host := strings.ToLower(parsed.Hostname())
		if !(parsed.Scheme == "https" && net.ParseIP(host) == nil && strings.Contains(host, ".") || parsed.Scheme == "http" && host == "localhost") {
			return errors.New("passkeys require an HTTPS domain, or http://localhost for development")
		}
		s.origin = origin
		for _, n := range strings.Split(names, ",") {
			name := strings.TrimSpace(n)
			if !collectionName.MatchString(name) || s.names[name] {
				return errors.New("use a list of distinct application auth collection names for passkeys")
			}
			s.names[name] = true
		}
		timeout := webauthn.TimeoutConfig{Enforce: true, Timeout: ttl, TimeoutUVD: ttl}
		s.web, err = webauthn.New(&webauthn.Config{RPID: host, RPDisplayName: "NovaBase", RPOrigins: []string{origin}, RPAllowCrossOrigin: false,
			AttestationPreference: protocol.PreferNoAttestation, AuthenticatorSelection: protocol.AuthenticatorSelection{ResidentKey: protocol.ResidentKeyRequirementRequired, UserVerification: protocol.VerificationRequired},
			Timeouts: webauthn.TimeoutsConfig{Login: timeout, Registration: timeout}})
		if err != nil {
			return err
		}
	}
	app.OnServe().BindFunc(func(e *core.ServeEvent) error {
		e.Router.GET("/api/novabase/passkeys/settings", s.settings).Bind(apis.RequireSuperuserAuth())
		if s.web == nil {
			return e.Next()
		}
		g := e.Router.Group("/api/novabase/passkeys/{collection}")
		g.GET("/credentials", s.list).Bind(apis.RequireAuth())
		g.POST("/register/begin", s.enrollBegin).Bind(apis.RequireAuth(), apis.BodyLimit(8<<10))
		g.POST("/register/finish", s.enrollFinish).Bind(apis.RequireAuth(), apis.BodyLimit(64<<10))
		g.DELETE("/credentials/{id}", s.revoke).Bind(apis.RequireAuth(), apis.BodyLimit(8<<10))
		g.POST("/login/begin", s.loginBegin).Bind(apis.BodyLimit(2048))
		g.POST("/login/finish", s.loginFinish).Bind(apis.BodyLimit(32 << 10))
		return e.Next()
	})
	if s.web == nil {
		return nil
	}
	app.OnBootstrap().BindFunc(func(e *core.BootstrapEvent) error {
		if err := e.Next(); err != nil {
			return err
		}
		for _, q := range []string{
			`CREATE TABLE IF NOT EXISTS _nb_passkey_accounts(auth TEXT NOT NULL,account TEXT NOT NULL,handle BLOB NOT NULL UNIQUE,PRIMARY KEY(auth,account))`,
			`CREATE TABLE IF NOT EXISTS _nb_passkey_credentials(id TEXT PRIMARY KEY,credential BLOB NOT NULL UNIQUE,auth TEXT NOT NULL,account TEXT NOT NULL,label TEXT NOT NULL,created INTEGER NOT NULL,lastuse INTEGER NOT NULL,data TEXT NOT NULL,version TEXT NOT NULL,FOREIGN KEY(auth,account) REFERENCES _nb_passkey_accounts(auth,account) ON DELETE CASCADE)`,
			`CREATE INDEX IF NOT EXISTS _nb_passkeys_account ON _nb_passkey_credentials(auth,account)`,
			`CREATE TABLE IF NOT EXISTS _nb_passkey_sessions(id TEXT PRIMARY KEY,auth TEXT NOT NULL,account TEXT NOT NULL,kind TEXT NOT NULL,binding TEXT NOT NULL,expires INTEGER NOT NULL,data TEXT NOT NULL)`,
			`CREATE INDEX IF NOT EXISTS _nb_passkey_expiry ON _nb_passkey_sessions(expires)`,
		} {
			if _, err := e.App.DB().NewQuery(q).Execute(); err != nil {
				return err
			}
		}
		return nil
	})
	app.OnRecordDelete().BindFunc(func(e *core.RecordEvent) error {
		if !e.Record.Collection().IsAuth() {
			return e.Next()
		}
		a := e.App
		return a.RunInTransaction(func(tx core.App) error {
			q := dbx.HashExp{"auth": e.Record.Collection().Id, "account": e.Record.Id}
			if err := remove(tx, q); err != nil {
				return err
			}
			e.App = tx
			defer func() { e.App = a }()
			return e.Next()
		})
	})
	app.OnCollectionDelete().BindFunc(func(e *core.CollectionEvent) error {
		if !e.Collection.IsAuth() {
			return e.Next()
		}
		a := e.App
		return a.RunInTransaction(func(tx core.App) error {
			if err := remove(tx, dbx.HashExp{"auth": e.Collection.Id}); err != nil {
				return err
			}
			e.App = tx
			defer func() { e.App = a }()
			return e.Next()
		})
	})
	app.Cron().MustAdd("__nbPasskeyExpiry__", "*/5 * * * *", func() {
		_, _ = app.DB().NewQuery(`DELETE FROM _nb_passkey_sessions WHERE expires<{:now}`).Bind(dbx.Params{"now": time.Now().UnixMilli()}).Execute()
	})
	return nil
}
func remove(tx core.App, q dbx.Expression) error {
	for _, table := range []string{"_nb_passkey_sessions", "_nb_passkey_accounts"} {
		if _, err := tx.DB().Delete(table, q).Execute(); err != nil {
			return err
		}
	}
	return nil
}
func private(e *core.RequestEvent) { e.Response.Header().Set("Cache-Control", "no-store") }
func (s *service) settings(e *core.RequestEvent) error {
	private(e)
	return e.JSON(200, map[string]any{"enabled": s.web != nil, "origin": s.origin, "collections": s.names})
}
func (s *service) collection(e *core.RequestEvent, owner bool) (*core.Collection, error) {
	private(e)
	c, err := e.App.FindCachedCollectionByNameOrId(e.Request.PathValue("collection"))
	if err != nil || !c.IsAuth() || c.Name == core.CollectionNameSuperusers || !s.names[c.Name] {
		return nil, e.NotFoundError("Passkeys are not enabled for this collection.", nil)
	}
	if owner && (e.Auth == nil || e.Auth.IsSuperuser() || e.Auth.Collection().Id != c.Id) {
		return nil, e.ForbiddenError("Use an authenticated account from this collection.", nil)
	}
	return c, nil
}
func originOK(e *core.RequestEvent, origin string) bool {
	return e.Request.Header.Get("Origin") == origin
}
func bindHash(e *core.RequestEvent) string {
	h := sha256.Sum256([]byte(e.Request.Header.Get("Authorization") + "\x00" + e.Auth.TokenKey()))
	return hex.EncodeToString(h[:])
}
func freshPassword(e *core.RequestEvent, c *core.Collection, password string) error {
	if !c.PasswordAuth.Enabled || len(password) < 1 || len(password) > 255 || !e.Auth.ValidatePassword(password) {
		return e.BadRequestError("Confirm the account password to manage passkeys.", nil)
	}
	// Without a recent-MFA marker in bearer claims, don't allow a legacy token
	// plus a password to enroll a new factor on an account requiring MFA.
	if c.MFA.Enabled {
		return e.ForbiddenError("Passkey enrollment and removal require a collection without MFA enabled.", nil)
	}
	return nil
}
func perIP(e *core.RequestEvent, key string, max int) error {
	return apis.CheckRateLimit(e, "passkeys:"+key, core.RateLimitRule{Duration: 60, MaxRequests: max})
}

func saveSession(tx core.App, c *core.Collection, account, kind, binding string, session *webauthn.SessionData) (string, error) {
	serial, err := json.Marshal(session)
	if err != nil {
		return "", err
	}
	id := security.RandomString(40)
	a := dbx.Params{"id": id, "auth": c.Id, "account": account, "kind": kind, "binding": binding, "data": string(serial), "now": time.Now().UnixMilli(), "end": time.Now().Add(ttl).UnixMilli()}
	if _, err := tx.DB().NewQuery(`DELETE FROM _nb_passkey_sessions WHERE expires<={:now}`).Bind(a).Execute(); err != nil {
		return "", err
	}
	var n int
	if err := tx.DB().NewQuery(`SELECT count(*) FROM _nb_passkey_sessions`).Row(&n); err != nil {
		return "", err
	}
	if n >= 1024 {
		return "", capacity
	}
	_, err = tx.DB().NewQuery(`INSERT INTO _nb_passkey_sessions VALUES ({:id},{:auth},{:account},{:kind},{:binding},{:end},{:data})`).Bind(a).Execute()
	return id, err
}
func takeSession(app core.App, c *core.Collection, id, account, kind, binding string) (webauthn.SessionData, error) {
	var data webauthn.SessionData
	var raw string
	if !actionID.MatchString(id) {
		return data, invalid
	}
	err := app.DB().NewQuery(`DELETE FROM _nb_passkey_sessions WHERE id={:id} AND auth={:auth} AND account={:account} AND kind={:kind} AND binding={:binding} AND expires>{:now} RETURNING data`).Bind(dbx.Params{"id": id, "auth": c.Id, "account": account, "kind": kind, "binding": binding, "now": time.Now().UnixMilli()}).Row(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return data, invalid
	}
	if err != nil {
		return data, err
	}
	return data, json.Unmarshal([]byte(raw), &data)
}
func getAccount(tx core.App, r *core.Record, create bool) (*account, error) {
	a := dbx.Params{"auth": r.Collection().Id, "account": r.Id}
	u := &account{record: r, name: r.Email()}
	if u.name == "" {
		u.name = "NovaBase account"
	}
	err := tx.DB().NewQuery(`SELECT handle FROM _nb_passkey_accounts WHERE auth={:auth} AND account={:account}`).Bind(a).Row(&u.id)
	if errors.Is(err, sql.ErrNoRows) && create {
		// 48 random printable bytes are opaque; no email or collection ID is in the handle.
		u.id = []byte(security.RandomString(48))
		a["handle"] = u.id
		_, err = tx.DB().NewQuery(`INSERT INTO _nb_passkey_accounts VALUES ({:auth},{:account},{:handle})`).Bind(a).Execute()
	}
	if err != nil {
		return nil, err
	}
	var all []string
	err = tx.DB().NewQuery(`SELECT data FROM _nb_passkey_credentials WHERE auth={:auth} AND account={:account} LIMIT 12`).Bind(a).Column(&all)
	if err != nil {
		return nil, err
	}
	for _, d := range all {
		var c webauthn.Credential
		if err := json.Unmarshal([]byte(d), &c); err != nil {
			return nil, err
		}
		u.credentials = append(u.credentials, c)
	}
	return u, nil
}
func safeError(e *core.RequestEvent, err error) error {
	if errors.Is(err, capacity) {
		return e.Error(429, "Too many passkey ceremonies or credentials. Try again later.", nil)
	}
	if errors.Is(err, invalid) || errors.Is(err, sql.ErrNoRows) {
		return e.BadRequestError("Passkey verification failed or expired.", nil)
	}
	return e.InternalServerError("Passkey operation could not finish.", nil)
}

func (s *service) enrollBegin(e *core.RequestEvent) error {
	c, err := s.collection(e, true)
	if err != nil {
		return err
	}
	if e.Request.URL.RawQuery != "" || !originOK(e, s.origin) {
		return e.ForbiddenError("Origin is not approved for passkeys.", nil)
	}
	if err := perIP(e, "enroll", 6); err != nil {
		return err
	}
	var in struct {
		Password string `json:"password"`
	}
	if e.BindBody(&in) != nil {
		return e.BadRequestError("Password confirmation required.", nil)
	}
	if err = freshPassword(e, c, in.Password); err != nil {
		return err
	}
	var id string
	var options *protocol.CredentialCreation
	err = e.App.RunInTransaction(func(tx core.App) error {
		u, err := getAccount(tx, e.Auth, true)
		if err != nil {
			return err
		}
		if len(u.credentials) >= maxKeys {
			return capacity
		}
		prior := make([]protocol.CredentialDescriptor, 0, len(u.credentials))
		for _, k := range u.credentials {
			prior = append(prior, k.Descriptor())
		}
		var session *webauthn.SessionData
		options, session, err = s.web.BeginRegistration(u, webauthn.WithExclusions(prior), webauthn.WithRegistrationOrigin(s.origin))
		if err != nil {
			return err
		}
		id, err = saveSession(tx, c, e.Auth.Id, "register", bindHash(e), session)
		return err
	})
	if err != nil {
		return safeError(e, err)
	}
	return e.JSON(200, map[string]any{"session": id, "options": options})
}

type finishInput struct {
	Session    string          `json:"session"`
	Credential json.RawMessage `json:"credential"`
	Label      string          `json:"label,omitempty"`
	MFA        string          `json:"mfaId,omitempty"`
}

func (s *service) enrollFinish(e *core.RequestEvent) error {
	c, err := s.collection(e, true)
	if err != nil {
		return err
	}
	if e.Request.URL.RawQuery != "" || !originOK(e, s.origin) || c.MFA.Enabled || !c.PasswordAuth.Enabled {
		return e.ForbiddenError("Passkey enrollment is not allowed here.", nil)
	}
	var in finishInput
	if e.BindBody(&in) != nil || len(in.Credential) == 0 || len(in.Label) > 80 {
		return safeError(e, invalid)
	}
	session, err := takeSession(e.App, c, in.Session, e.Auth.Id, "register", bindHash(e))
	if err != nil {
		return safeError(e, err)
	}
	parsed, err := protocol.ParseCredentialCreationResponseBytes(in.Credential)
	if err != nil {
		return safeError(e, invalid)
	}
	id := security.RandomString(40)
	label := strings.TrimSpace(in.Label)
	if label == "" {
		label = "Passkey"
	}
	err = e.App.RunInTransaction(func(tx core.App) error {
		current, err := tx.FindRecordById(c, e.Auth.Id)
		if err != nil || current.TokenKey() != e.Auth.TokenKey() {
			return invalid
		}
		u, err := getAccount(tx, current, false)
		if err != nil {
			return err
		}
		if len(u.credentials) >= maxKeys {
			return capacity
		}
		key, err := s.web.CreateCredential(u, session, parsed)
		if err != nil || key == nil || len(key.ID) == 0 || len(key.ID) > 1024 || !key.Flags.UserVerified {
			return invalid
		}
		raw, err := json.Marshal(key)
		if err != nil {
			return err
		}
		result, err := tx.DB().NewQuery(`INSERT INTO _nb_passkey_credentials VALUES ({:id},{:credential},{:auth},{:account},{:label},{:now},0,{:data},{:version}) ON CONFLICT(credential) DO NOTHING`).Bind(dbx.Params{
			"id": id, "credential": key.ID, "auth": c.Id, "account": current.Id, "label": label, "now": time.Now().UnixMilli(), "data": string(raw), "version": security.RandomString(40)}).Execute()
		if err != nil {
			return err
		}
		n, err := result.RowsAffected()
		if err != nil {
			return err
		}
		if n != 1 {
			return invalid
		}
		return nil
	})
	if err != nil {
		return safeError(e, err)
	}
	return e.JSON(201, map[string]string{"id": id, "label": label})
}

type keyLabel struct {
	ID      string `db:"id" json:"id"`
	Label   string `db:"label" json:"label"`
	Created int64  `db:"created" json:"createdAt"`
	Used    int64  `db:"lastuse" json:"lastUsedAt"`
}

func (s *service) list(e *core.RequestEvent) error {
	c, err := s.collection(e, true)
	if err != nil {
		return err
	}
	out := []keyLabel{}
	err = e.App.DB().NewQuery(`SELECT id,label,created,lastuse FROM _nb_passkey_credentials WHERE auth={:auth} AND account={:account} ORDER BY created LIMIT 12`).Bind(dbx.Params{"auth": c.Id, "account": e.Auth.Id}).All(&out)
	if err != nil {
		return safeError(e, err)
	}
	return e.JSON(200, map[string]any{"credentials": out})
}
func (s *service) revoke(e *core.RequestEvent) error {
	c, err := s.collection(e, true)
	if err != nil {
		return err
	}
	if e.Request.URL.RawQuery != "" || !originOK(e, s.origin) {
		return e.ForbiddenError("Origin is not approved for passkeys.", nil)
	}
	if err = perIP(e, "enroll", 6); err != nil {
		return err
	}
	var in struct {
		Password string `json:"password"`
	}
	if e.BindBody(&in) != nil {
		return e.BadRequestError("Password confirmation required.", nil)
	}
	if err = freshPassword(e, c, in.Password); err != nil {
		return err
	}
	id := e.Request.PathValue("id")
	if !actionID.MatchString(id) {
		return e.NotFoundError("", nil)
	}
	returnErr := e.App.RunInTransaction(func(tx core.App) error {
		current, err := tx.FindRecordById(c, e.Auth.Id)
		if err != nil || current.TokenKey() != e.Auth.TokenKey() {
			return invalid
		}
		q, err := tx.DB().NewQuery(`DELETE FROM _nb_passkey_credentials WHERE auth={:auth} AND account={:account} AND id={:id}`).Bind(dbx.Params{"auth": c.Id, "account": current.Id, "id": id}).Execute()
		if err != nil {
			return err
		}
		n, err := q.RowsAffected()
		if err != nil {
			return err
		}
		if n != 1 {
			return sql.ErrNoRows
		}
		return nil
	})
	if errors.Is(returnErr, sql.ErrNoRows) {
		return e.NotFoundError("", nil)
	}
	if returnErr != nil {
		return safeError(e, returnErr)
	}
	return e.NoContent(204)
}

func (s *service) loginBegin(e *core.RequestEvent) error {
	c, err := s.collection(e, false)
	if err != nil {
		return err
	}
	if e.Request.URL.RawQuery != "" || !originOK(e, s.origin) {
		return e.ForbiddenError("Origin is not approved for passkeys.", nil)
	}
	if err = perIP(e, "begin", 15); err != nil {
		return err
	}
	options, session, err := s.web.BeginDiscoverableLogin(webauthn.WithUserVerification(protocol.VerificationRequired), webauthn.WithLoginOrigin(s.origin))
	if err != nil {
		return safeError(e, err)
	}
	var id string
	err = e.App.RunInTransaction(func(tx core.App) error {
		var err error
		id, err = saveSession(tx, c, "", "login", "", session)
		return err
	})
	if err != nil {
		return safeError(e, err)
	}
	return e.JSON(200, map[string]any{"session": id, "options": options})
}
func (s *service) loginFinish(e *core.RequestEvent) error {
	c, err := s.collection(e, false)
	if err != nil {
		return err
	}
	if e.Request.URL.RawQuery != "" || !originOK(e, s.origin) {
		return e.ForbiddenError("Origin is not approved for passkeys.", nil)
	}
	if err = perIP(e, "finish", 20); err != nil {
		return err
	}
	var in finishInput
	if e.BindBody(&in) != nil || len(in.Credential) == 0 {
		return safeError(e, invalid)
	}
	session, err := takeSession(e.App, c, in.Session, "", "login", "")
	if err != nil {
		return safeError(e, err)
	}
	parsed, err := protocol.ParseCredentialRequestResponseBytes(in.Credential)
	if err != nil {
		return safeError(e, invalid)
	}
	var record *core.Record
	err = e.App.RunInTransaction(func(tx core.App) error {
		var ver string
		lookup := func(credential, handle []byte) (webauthn.User, error) {
			if len(handle) != 48 || len(credential) == 0 || len(credential) > 1024 {
				return nil, invalid
			}
			var key struct {
				Account string `db:"account"`
				Version string `db:"version"`
			}
			if er := tx.DB().NewQuery(`SELECT k.account,k.version FROM _nb_passkey_credentials k JOIN _nb_passkey_accounts a ON k.auth=a.auth AND k.account=a.account WHERE k.auth={:auth} AND k.credential={:credential} AND a.handle={:handle}`).Bind(dbx.Params{"auth": c.Id, "credential": credential, "handle": handle}).One(&key); er != nil {
				return nil, invalid
			}
			var er error
			record, er = tx.FindRecordById(c, key.Account)
			if er != nil {
				return nil, invalid
			}
			ver = key.Version
			return getAccount(tx, record, false)
		}
		_, updated, err := s.web.ValidatePasskeyLogin(lookup, session, parsed)
		if err != nil || updated == nil || updated.Authenticator.CloneWarning || !updated.Flags.UserVerified || record == nil {
			return invalid
		}
		raw, err := json.Marshal(updated)
		if err != nil {
			return err
		}
		res, err := tx.DB().NewQuery(`UPDATE _nb_passkey_credentials SET lastuse={:now},data={:data},version={:ver} WHERE credential={:credential} AND auth={:auth} AND account={:account} AND version={:old}`).Bind(dbx.Params{
			"now": time.Now().UnixMilli(), "data": string(raw), "ver": security.RandomString(40), "credential": updated.ID, "auth": c.Id, "account": record.Id, "old": ver}).Execute()
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return err
		}
		if n != 1 {
			return invalid
		}
		return nil
	})
	if err != nil {
		return safeError(e, err)
	}
	authenticated, err := e.App.FindRecordById(c, record.Id)
	if err != nil || authenticated.TokenKey() != record.TokenKey() {
		return safeError(e, invalid)
	}
	e.Auth = nil // evaluate the normal AuthRule as a login, not with caller auth
	e.Set(core.RequestEventKeyInfoContext, "passkey")
	return apis.RecordAuthResponse(e, authenticated, "passkey", nil)
}
