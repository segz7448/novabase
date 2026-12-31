// Package passwordless adds opt-in, single-use email links and SMS challenges.
package passwordless

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"encoding/hex"
	"errors"
	"html"
	"net/http"
	"net/mail"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/pocketbase/dbx"
	"github.com/segz7448/novabase/apis"
	"github.com/segz7448/novabase/core"
	"github.com/segz7448/novabase/tools/mailer"
	"github.com/segz7448/novabase/tools/security"
)

const PhonesCollection = "_nb_phone_identities"
const challengeTable = "_nb_login_challenges"
const maxAttempts = 5

var phonePattern = regexp.MustCompile(`^\+[1-9][0-9]{7,14}$`)
var challengePattern = regexp.MustCompile(`^[a-zA-Z0-9]{32}$`)
var magicSecretPattern = regexp.MustCompile(`^[a-zA-Z0-9]{48}$`)
var codePattern = regexp.MustCompile(`^[0-9]{6}$`)

// SMSSender sends a code to an already enrolled phone number.
type SMSSender interface {
	Send(context.Context, string, string) error
}

// Config intentionally selects one application auth collection for each
// strategy. _superusers is never eligible.
type Config struct {
	MagicCollection string
	MagicRedirect   string
	SMSCollection   string
	SMS             SMSSender
	// ResolveSMS dynamically selects an application collection and sender only when environment SMS is not configured.
	ResolveSMS func(core.App) (string, SMSSender)
}

func Register(app core.App, config Config) error {
	if config.MagicCollection != "" {
		if _, err := redirect(config.MagicRedirect); err != nil {
			return err
		}
	} else if config.MagicRedirect != "" {
		return errors.New("magic link redirect requires an auth collection")
	}
	if (config.SMS != nil) != (config.SMSCollection != "") {
		return errors.New("SMS requires both a sender and an auth collection")
	}
	app.OnBootstrap().BindFunc(func(e *core.BootstrapEvent) error {
		if err := e.Next(); err != nil {
			return err
		}
		if err := ensurePhones(e.App); err != nil {
			return err
		}
		if _, err := e.App.DB().NewQuery(`CREATE TABLE IF NOT EXISTS _nb_login_challenges (
		 id TEXT PRIMARY KEY, method TEXT NOT NULL, collection_id TEXT NOT NULL, subject TEXT NOT NULL,
		 token_key TEXT NOT NULL, destination TEXT NOT NULL, hash TEXT NOT NULL, created INTEGER NOT NULL,
		 attempts INTEGER NOT NULL DEFAULT 0, consumed INTEGER NOT NULL DEFAULT 0)`).Execute(); err != nil {
			return err
		}
		_, err := e.App.DB().NewQuery(`CREATE INDEX IF NOT EXISTS idx_nb_login_recent ON _nb_login_challenges(method,collection_id,subject,created)`).Execute()
		return err
	})
	app.Store().Set("passwordless.quiet.retention", core.QuietDataCron(app, false, "__nbLoginCleanup__", "17 * * * *", `SELECT EXISTS(SELECT 1 FROM _nb_login_challenges)`, func() {
		_, err := app.DB().Delete(challengeTable, dbx.NewExp("created < {:threshold}", dbx.Params{"threshold": time.Now().Add(-time.Hour).Unix()})).Execute()
		if err != nil {
			app.Logger().Warn("Could not purge login challenges")
		}
	}))
	app.OnRecordValidate(PhonesCollection).BindFunc(func(e *core.RecordEvent) error {
		col, err := e.App.FindCollectionByNameOrId(e.Record.GetString("auth_collection"))
		if err != nil || !eligible(col) || col.Id != e.Record.GetString("auth_collection") {
			return errors.New("select an application auth collection ID")
		}
		if _, err := e.App.FindRecordById(col, e.Record.GetString("account")); err != nil {
			return errors.New("select an existing account")
		}
		return e.Next()
	})
	if config.SMS != nil || config.ResolveSMS != nil {
		app.OnRecordDelete().BindFunc(func(e *core.RecordEvent) error {
			if !eligible(e.Record.Collection()) {
				return e.Next()
			}
			original := e.App
			return original.RunInTransaction(func(tx core.App) error {
				if _, err := tx.DB().Delete(PhonesCollection, dbx.HashExp{"auth_collection": e.Record.Collection().Id, "account": e.Record.Id}).Execute(); err != nil {
					return err
				}
				e.App = tx
				defer func() { e.App = original }()
				return e.Next()
			})
		})
	}
	app.OnServe().BindFunc(func(e *core.ServeEvent) error {
		g := e.Router.Group("/api/novabase/passwordless/{collection}")
		if config.MagicCollection != "" {
			g.POST("/magic/request", config.request("magic"))
			g.POST("/magic/verify", config.verify("magic"))
		}
		if config.SMS != nil || config.ResolveSMS != nil {
			g.POST("/sms/request", config.request("sms"))
			g.POST("/sms/verify", config.verify("sms"))
		}
		return e.Next()
	})
	return nil
}

func ensurePhones(app core.App) error {
	if _, err := app.FindCollectionByNameOrId(PhonesCollection); err == nil || !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	c := core.NewBaseCollection(PhonesCollection)
	c.System = true
	c.Fields.Add(&core.TextField{Name: "phone", Required: true, Pattern: phonePattern.String()},
		&core.TextField{Name: "auth_collection", Required: true, Max: 120},
		&core.TextField{Name: "account", Required: true, Max: 150})
	c.AddIndex("idx_nb_phone_number", true, "auth_collection,phone", "")
	c.AddIndex("idx_nb_phone_account", true, "auth_collection,account", "")
	return app.Save(c)
}

func eligible(c *core.Collection) bool {
	return c != nil && c.IsAuth() && c.Name != core.CollectionNameSuperusers
}

func redirect(raw string) (*url.URL, error) {
	u, err := url.Parse(raw)
	if err != nil || u == nil || u.User != nil || u.Fragment != "" || u.Host == "" ||
		(u.Scheme != "https" && !(u.Scheme == "http" && (u.Hostname() == "127.0.0.1" || u.Hostname() == "localhost" || u.Hostname() == "::1"))) {
		return nil, errors.New("use a fixed HTTPS magic-link callback (HTTP only on loopback), without a fragment")
	}
	return u, nil
}

func (c Config) collection(e *core.RequestEvent, method string) *core.Collection {
	selected := c.MagicCollection
	if method == "sms" {
		if c.SMS == nil || c.SMSCollection == "" {
			return nil
		}
		selected = c.SMSCollection
	}
	col, err := e.App.FindCachedCollectionByNameOrId(selected)
	if err != nil || !eligible(col) {
		return nil
	}
	path := e.Request.PathValue("collection")
	if path != col.Name && path != col.Id {
		return nil
	}
	return col
}

func findPhone(app core.App, c *core.Collection, phone string) (*core.Record, error) {
	identity := &core.Record{}
	err := app.RecordQuery(PhonesCollection).Where(dbx.HashExp{"auth_collection": c.Id, "phone": phone}).Limit(1).One(identity)
	if err != nil {
		return nil, err
	}
	return app.FindRecordById(c, identity.GetString("account"))
}

func secretHash(id, secret, key string) string {
	h := hmac.New(sha256.New, []byte(key))
	_, _ = h.Write([]byte(id + ":" + secret))
	return hex.EncodeToString(h.Sum(nil))
}

func hash(id, secret string) string {
	d := sha256.Sum256([]byte(id + ":" + secret))
	return hex.EncodeToString(d[:])
}

func (c Config) request(method string) func(*core.RequestEvent) error {
	return func(e *core.RequestEvent) error {
		runtime := c
		if method == "sms" && runtime.SMS == nil && runtime.ResolveSMS != nil {
			runtime.SMSCollection, runtime.SMS = runtime.ResolveSMS(e.App)
		}
		col := runtime.collection(e, method)
		if col == nil {
			return e.NotFoundError("Passwordless sign-in is not enabled for this collection.", nil)
		}
		e.Response.Header().Set("Cache-Control", "no-store")
		if err := apis.CheckRateLimit(e, "nb_passwordless_request_"+method, core.RateLimitRule{MaxRequests: 15, Duration: 600}); err != nil {
			return err
		}
		var in struct {
			Address string `json:"address"`
		}
		if err := e.BindBody(&in); err != nil {
			return e.BadRequestError("Invalid request.", nil)
		}
		var rec *core.Record
		var err error
		if method == "sms" {
			if !phonePattern.MatchString(in.Address) {
				return e.BadRequestError("Use an E.164 phone number.", nil)
			}
			rec, err = findPhone(e.App, col, in.Address)
		} else {
			address, parseErr := mail.ParseAddress(in.Address)
			if parseErr != nil || address.Address != in.Address || len(in.Address) > 254 {
				return e.BadRequestError("Use a valid email address.", nil)
			}
			rec, err = e.App.FindAuthRecordByEmail(col, in.Address)
		}
		id := security.RandomString(32)
		result := map[string]string{"challengeId": id}
		if errors.Is(err, sql.ErrNoRows) {
			return e.JSON(http.StatusOK, result)
		}
		if err != nil {
			return e.InternalServerError("Sign-in is temporarily unavailable.", nil)
		}
		if method == "magic" && !rec.Verified() {
			return e.JSON(http.StatusOK, result)
		}
		secret := security.RandomString(48)
		if method == "sms" {
			secret = security.RandomStringWithAlphabet(6, "0123456789")
		}
		destination := in.Address
		if method == "magic" {
			destination = rec.Email()
		}
		created := time.Now().Unix()
		issued := false
		err = e.App.RunInTransaction(func(tx core.App) error {
			var n int
			if err := tx.DB().Select("COUNT(*)").From(challengeTable).Where(dbx.HashExp{"method": method, "collection_id": col.Id, "subject": rec.Id}).AndWhere(dbx.NewExp("created > {:after}", dbx.Params{"after": created - 60})).Row(&n); err != nil {
				return err
			}
			if n != 0 {
				return nil
			}
			if method == "sms" {
				if err := tx.DB().Select("COUNT(*)").From(challengeTable).Where(dbx.HashExp{"method": "sms"}).AndWhere(dbx.NewExp("created > {:after}", dbx.Params{"after": created - 600})).Row(&n); err != nil || n >= 50 {
					return err
				}
			}
			_, err := tx.DB().Insert(challengeTable, dbx.Params{"id": id, "method": method, "collection_id": col.Id, "subject": rec.Id, "created": created, "token_key": hash(id, rec.TokenKey()), "destination": hash(id, destination), "hash": secretHash(id, secret, rec.TokenKey())}).Execute()
			issued = err == nil
			return err
		})
		if err != nil {
			return e.InternalServerError("Sign-in is temporarily unavailable.", nil)
		}
		if issued {
			if wake, ok := e.App.Store().Get("passwordless.quiet.retention").(func()); ok {
				wake()
			}
			app := e.App
			go func() {
				ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
				defer cancel()
				var sendErr error
				if method == "sms" {
					sendErr = runtime.SMS.Send(ctx, destination, secret)
				} else {
					sendErr = c.sendLink(app, destination, col.Id, id, secret)
				}
				if sendErr != nil {
					app.Logger().Warn("Passwordless message delivery failed", "method", method)
					_, _ = app.DB().Update(challengeTable, dbx.Params{"consumed": 1}, dbx.HashExp{"id": id}).Execute()
				}
			}()
		}
		return e.JSON(http.StatusOK, result)
	}
}

func (c Config) sendLink(app core.App, address, colID, id, secret string) error {
	target, err := redirect(c.MagicRedirect)
	if err != nil {
		return err
	}
	target.Fragment = url.Values{"challengeId": {id}, "secret": {secret}, "collection": {colID}}.Encode()
	return app.NewMailClient().Send(&mailer.Message{
		From: mail.Address{Address: app.Settings().Meta.SenderAddress, Name: app.Settings().Meta.SenderName},
		To:   []mail.Address{{Address: address}}, Subject: "Sign in to " + app.Settings().Meta.AppName,
		HTML: `<p><a href="` + html.EscapeString(target.String()) + `">Sign in</a></p><p>This one-time link expires in ten minutes. If you did not request it, ignore this message.</p>`,
	})
}

type challenge struct {
	Subject     string `db:"subject"`
	TokenKey    string `db:"token_key"`
	Destination string `db:"destination"`
	Hash        string `db:"hash"`
	Created     int64  `db:"created"`
	Attempts    int    `db:"attempts"`
	Consumed    int    `db:"consumed"`
}

func (c Config) verify(method string) func(*core.RequestEvent) error {
	return func(e *core.RequestEvent) error {
		runtime := c
		if method == "sms" && runtime.SMS == nil && runtime.ResolveSMS != nil {
			runtime.SMSCollection, runtime.SMS = runtime.ResolveSMS(e.App)
		}
		col := runtime.collection(e, method)
		if col == nil {
			return e.NotFoundError("Passwordless sign-in is not enabled for this collection.", nil)
		}
		e.Response.Header().Set("Cache-Control", "no-store")
		if err := apis.CheckRateLimit(e, "nb_passwordless_verify_"+method, core.RateLimitRule{MaxRequests: 30, Duration: 600}); err != nil {
			return err
		}
		var in struct {
			ID     string `json:"challengeId"`
			Secret string `json:"secret"`
			Phone  string `json:"phone"`
		}
		if err := e.BindBody(&in); err != nil || !challengePattern.MatchString(in.ID) ||
			(method == "magic" && !magicSecretPattern.MatchString(in.Secret)) || (method == "sms" && (!codePattern.MatchString(in.Secret) || !phonePattern.MatchString(in.Phone))) {
			return e.BadRequestError("Invalid or expired sign-in challenge.", nil)
		}
		var auth *core.Record
		err := e.App.RunInTransaction(func(tx core.App) error {
			where := dbx.HashExp{"id": in.ID, "method": method, "collection_id": col.Id}
			var row challenge
			err := tx.DB().Select("subject", "token_key", "destination", "hash", "created", "attempts", "consumed").From(challengeTable).Where(where).One(&row)
			if errors.Is(err, sql.ErrNoRows) {
				return nil
			}
			if err != nil {
				return err
			}
			expiry := 10 * time.Minute
			if method == "sms" {
				expiry = 5 * time.Minute
			}
			if row.Consumed != 0 || row.Attempts >= maxAttempts || time.Since(time.Unix(row.Created, 0)) >= expiry {
				return nil
			}
			if _, err = tx.DB().Update(challengeTable, dbx.Params{"attempts": row.Attempts + 1}, where).Execute(); err != nil {
				return err
			}
			rec, err := tx.FindRecordById(col, row.Subject)
			if errors.Is(err, sql.ErrNoRows) {
				return nil
			}
			if err != nil {
				return err
			}
			if hash(in.ID, rec.TokenKey()) != row.TokenKey {
				return nil
			}
			if subtle.ConstantTimeCompare([]byte(row.Hash), []byte(secretHash(in.ID, in.Secret, rec.TokenKey()))) != 1 {
				return nil
			}
			if method == "sms" {
				if hash(in.ID, in.Phone) != row.Destination {
					return nil
				}
				current, err := findPhone(tx, col, in.Phone)
				if err != nil || current.Id != rec.Id {
					return nil
				}
			} else if !rec.Verified() || hash(in.ID, rec.Email()) != row.Destination {
				return nil
			}
			if _, err = tx.DB().Update(challengeTable, dbx.Params{"consumed": 1}, where).Execute(); err != nil {
				return err
			}
			auth = rec
			return nil
		})
		if err != nil {
			return e.InternalServerError("Sign-in is temporarily unavailable.", nil)
		}
		if auth == nil {
			return e.BadRequestError("Invalid or expired sign-in challenge.", nil)
		}
		e.Set(core.RequestEventKeyInfoContext, core.RequestInfoContextOTP)
		return apis.RecordAuthResponse(e, auth, core.MFAMethodOTP, nil)
	}
}

// ConfigFromEnvironment leaves all real delivery paths disabled by default.
func ConfigFromEnvironment(get func(string) string) (Config, error) {
	c := Config{MagicCollection: get("NB_MAGIC_COLLECTION"), MagicRedirect: get("NB_MAGIC_REDIRECT"), SMSCollection: get("NB_SMS_COLLECTION")}
	if c.SMSCollection == "" {
		return c, nil
	}
	sid, token, from := get("NB_TWILIO_ACCOUNT_SID"), get("NB_TWILIO_AUTH_TOKEN"), get("NB_TWILIO_FROM")
	if !regexp.MustCompile(`^AC[0-9a-fA-F]{32}$`).MatchString(sid) || strings.TrimSpace(token) == "" || !phonePattern.MatchString(from) {
		return c, errors.New("SMS requires valid NB_TWILIO_ACCOUNT_SID, NB_TWILIO_AUTH_TOKEN, and NB_TWILIO_FROM")
	}
	c.SMS = &Twilio{account: sid, token: token, from: from, endpoint: "https://api.twilio.com", client: &http.Client{Timeout: 10 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}
	return c, nil
}
