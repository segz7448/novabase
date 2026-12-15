// Package anonymousauth adds opt-in guest accounts and verified email upgrades.
package anonymousauth

import (
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"net/mail"
	"strings"
	"time"

	"github.com/pocketbase/dbx"
	"github.com/segz7448/novabase/apis"
	"github.com/segz7448/novabase/core"
	"github.com/segz7448/novabase/tools/mailer"
	"github.com/segz7448/novabase/tools/security"
)

const Base = "/api/anonymous-auth"
const table = "_nb_guest_accounts"
const guestMethod = "anonymous"
const upgradeMethod = "anonymousUpgrade"

// Register opts one application auth collection into the guest API. Empty
// configuration leaves all guest routes disabled.
func Register(app core.App, collection string) {
	app.OnServe().BindFunc(func(e *core.ServeEvent) error {
		e.Router.GET(Base+"/admin", func(e *core.RequestEvent) error {
			_, err := eligible(e, collection)
			return e.JSON(http.StatusOK, map[string]any{"enabled": err == nil, "collection": collection})
		}).Bind(apis.RequireSuperuserAuth())
		return e.Next()
	})
	if collection == "" {
		return
	}
	app.OnBootstrap().BindFunc(func(e *core.BootstrapEvent) error {
		if err := e.Next(); err != nil {
			return err
		}
		_, err := e.App.DB().NewQuery(`CREATE TABLE IF NOT EXISTS _nb_guest_accounts (
     collection TEXT NOT NULL, record TEXT NOT NULL, email TEXT NOT NULL DEFAULT '', digest TEXT NOT NULL DEFAULT '',
     expires INTEGER NOT NULL DEFAULT 0, attempts INTEGER NOT NULL DEFAULT 0, updated INTEGER NOT NULL DEFAULT 0,
     PRIMARY KEY(collection,record));`).Execute()
		return err
	})
	app.OnServe().BindFunc(func(e *core.ServeEvent) error {
		e.Router.POST(Base+"/sign-in", func(e *core.RequestEvent) error { return signIn(e, collection) }).Bind(apis.RequireGuestOnly(), apis.BodyLimit(1024))
		e.Router.GET(Base+"/status", func(e *core.RequestEvent) error { return status(e, collection) }).Bind(apis.RequireAuth())
		e.Router.POST(Base+"/upgrade/request", func(e *core.RequestEvent) error { return requestUpgrade(e, collection) }).Bind(apis.RequireAuth(), apis.BodyLimit(2048))
		e.Router.POST(Base+"/upgrade/confirm", func(e *core.RequestEvent) error { return confirmUpgrade(e, collection) }).Bind(apis.RequireAuth(), apis.BodyLimit(4096))
		return e.Next()
	})
	app.OnRecordAuthRequest(collection).BindFunc(func(e *core.RecordAuthRequestEvent) error {
		if e.AuthMethod == guestMethod || e.AuthMethod == upgradeMethod || e.AuthMethod == "" {
			return e.Next()
		}
		if _, err := getGuest(e.App, e.Record.Collection().Id, e.Record.Id); err == nil {
			return e.ForbiddenError("Use the guest account upgrade flow.", nil)
		} else if !errors.Is(err, sql.ErrNoRows) {
			return e.InternalServerError("Could not check guest status.", err)
		}
		return e.Next()
	})
	app.OnMailerRecordAuthAlertSend(collection).BindFunc(func(e *core.MailerRecordEvent) error {
		if strings.HasSuffix(e.Record.Email(), "@guest.invalid") {
			return nil
		}
		return e.Next()
	})
	app.OnRecordUpdateRequest(collection).BindFunc(func(e *core.RecordRequestEvent) error {
		original := e.Record.Original()
		if e.HasSuperuserAuth() || (e.Record.Email() == original.Email() && e.Record.TokenKey() == original.TokenKey() && e.Record.Verified() == original.Verified() && e.Record.GetRaw(core.FieldNamePassword) == original.GetRaw(core.FieldNamePassword)) {
			return e.Next()
		}
		if err := requirePermanent(e.RequestEvent, e.Record); err != nil {
			return err
		}
		return e.Next()
	})
	app.OnRecordRequestEmailChangeRequest(collection).BindFunc(func(e *core.RecordRequestEmailChangeRequestEvent) error {
		if err := requirePermanent(e.RequestEvent, e.Record); err != nil {
			return err
		}
		return e.Next()
	})
	app.OnRecordConfirmEmailChangeRequest(collection).BindFunc(func(e *core.RecordConfirmEmailChangeRequestEvent) error {
		if err := requirePermanent(e.RequestEvent, e.Record); err != nil {
			return err
		}
		return e.Next()
	})
	app.OnRecordAfterDeleteSuccess(collection).BindFunc(func(e *core.RecordEvent) error {
		if err := e.Next(); err != nil {
			return err
		}
		_, err := e.App.DB().Delete(table, key(e.Record.Collection().Id, e.Record.Id)).Execute()
		return err
	})
}

func requirePermanent(e *core.RequestEvent, r *core.Record) error {
	if _, err := getGuest(e.App, r.Collection().Id, r.Id); err == nil {
		return e.ForbiddenError("Use the guest account upgrade flow.", nil)
	} else if !errors.Is(err, sql.ErrNoRows) {
		return e.InternalServerError("Could not check guest status.", err)
	}
	return nil
}

func eligible(e *core.RequestEvent, name string) (*core.Collection, error) {
	col, err := e.App.FindCachedCollectionByNameOrId(name)
	if name == "" || err != nil || col == nil || !col.IsAuth() || col.Name == core.CollectionNameSuperusers || col.MFA.Enabled || !col.PasswordAuth.Enabled {
		return nil, e.NotFoundError("Guest access is not enabled for this collection.", nil)
	}
	return col, nil
}

func signIn(e *core.RequestEvent, name string) error {
	col, err := eligible(e, name)
	if err != nil {
		return err
	}
	e.Response.Header().Set("Cache-Control", "no-store")
	if err := apis.CheckRateLimit(e, "nb_anonymous_create", core.RateLimitRule{MaxRequests: 10, Duration: 600}); err != nil {
		return err
	}
	rec := core.NewRecord(col)
	rec.SetEmail(strings.ToLower(security.RandomString(32)) + "@guest.invalid")
	rec.SetRandomPassword()
	oldApp := e.App
	defer func() { e.App = oldApp }()
	return oldApp.RunInTransaction(func(tx core.App) error {
		e.App = tx
		if err := tx.Save(rec); err != nil {
			return e.BadRequestError("Could not create an account with the collection defaults.", err)
		}
		if _, err := tx.DB().Insert(table, dbx.Params{"collection": col.Id, "record": rec.Id}).Execute(); err != nil {
			return e.InternalServerError("Could not save the guest account.", err)
		}
		return apis.RecordAuthResponse(e, rec, guestMethod, nil)
	})
}

type guest struct {
	Email    string `db:"email"`
	Digest   string `db:"digest"`
	Expires  int64  `db:"expires"`
	Attempts int    `db:"attempts"`
	Updated  int64  `db:"updated"`
}

func key(col, id string) dbx.HashExp { return dbx.HashExp{"collection": col, "record": id} }
func getGuest(app core.App, col, id string) (guest, error) {
	var row guest
	err := app.DB().Select("email", "digest", "expires", "attempts", "updated").From(table).Where(key(col, id)).One(&row)
	return row, err
}
func caller(e *core.RequestEvent, name string) (*core.Record, error) {
	col, err := eligible(e, name)
	if err != nil {
		return nil, err
	}
	if e.Auth == nil || e.Auth.Collection().Id != col.Id {
		return nil, e.ForbiddenError("This guest account is not available.", nil)
	}
	e.Response.Header().Set("Cache-Control", "no-store")
	return e.Auth, nil
}
func status(e *core.RequestEvent, name string) error {
	r, err := caller(e, name)
	if err != nil {
		return err
	}
	_, err = getGuest(e.App, r.Collection().Id, r.Id)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return e.InternalServerError("Could not load guest account.", err)
	}
	return e.JSON(http.StatusOK, map[string]bool{"anonymous": err == nil})
}
func digest(col, id, email, code string) string {
	d := sha256.Sum256([]byte(col + "\x00" + id + "\x00" + email + "\x00" + code))
	return hex.EncodeToString(d[:])
}
func requestUpgrade(e *core.RequestEvent, name string) error {
	r, err := caller(e, name)
	if err != nil {
		return err
	}
	if err := apis.CheckRateLimit(e, "nb_anonymous_upgrade_request", core.RateLimitRule{MaxRequests: 10, Duration: 600}); err != nil {
		return err
	}
	var input struct {
		Email string `json:"email"`
	}
	if err := e.BindBody(&input); err != nil {
		return e.BadRequestError("Invalid upgrade request.", nil)
	}
	address, err := mail.ParseAddress(strings.TrimSpace(input.Email))
	if err != nil || address.Address != strings.TrimSpace(input.Email) || len(address.Address) > 254 || strings.HasSuffix(strings.ToLower(address.Address), ".invalid") {
		return e.BadRequestError("Use a valid email address.", nil)
	}
	col, id := r.Collection().Id, r.Id
	now := time.Now().Unix()
	code := security.RandomString(32)
	if code == "" {
		return e.InternalServerError("Could not create a verification code.", nil)
	}
	where := dbx.And(key(col, id), dbx.NewExp("updated <= {:before}", dbx.Params{"before": now - 60}))
	result, err := e.App.DB().Update(table, dbx.Params{"email": address.Address, "digest": digest(col, id, address.Address, code), "expires": now + 600, "attempts": 0, "updated": now}, where).Execute()
	if err != nil {
		return e.InternalServerError("Could not save the upgrade request.", err)
	}
	count, err := result.RowsAffected()
	if err != nil {
		return e.InternalServerError("Could not save the upgrade request.", err)
	}
	if count != 1 {
		return e.TooManyRequestsError("No upgrade can be requested now. Try again in one minute if you still have a guest account.", nil)
	}
	if err := e.App.NewMailClient().Send(&mailer.Message{From: mail.Address{Address: e.App.Settings().Meta.SenderAddress, Name: e.App.Settings().Meta.SenderName}, To: []mail.Address{{Address: address.Address}}, Subject: "Confirm your account upgrade", Text: fmt.Sprintf("Enter this code in the app to upgrade your guest account: %s\n\nIt expires in ten minutes. If you did not request it, ignore this message.", code)}); err != nil {
		return e.InternalServerError("Could not send the confirmation email.", err)
	}
	return e.NoContent(http.StatusNoContent)
}
func confirmUpgrade(e *core.RequestEvent, name string) error {
	r, err := caller(e, name)
	if err != nil {
		return err
	}
	if err := apis.CheckRateLimit(e, "nb_anonymous_upgrade_confirm", core.RateLimitRule{MaxRequests: 20, Duration: 600}); err != nil {
		return err
	}
	var input struct {
		Code     string `json:"code"`
		Password string `json:"password"`
	}
	if err := e.BindBody(&input); err != nil || len(input.Code) != 32 || len(input.Password) < 12 || len(input.Password) > 72 {
		return e.BadRequestError("A valid code and a password of 12 to 72 bytes are required.", nil)
	}
	col, id := r.Collection().Id, r.Id
	invalid := e.BadRequestError("The upgrade code is invalid or expired.", nil)
	oldApp := e.App
	defer func() { e.App = oldApp }()
	var proofRejected bool
	err = oldApp.RunInTransaction(func(tx core.App) error {
		e.App = tx
		g, err := getGuest(tx, col, id)
		if errors.Is(err, sql.ErrNoRows) {
			return invalid
		}
		if err != nil {
			return e.InternalServerError("Could not load the upgrade request.", err)
		}
		if g.Expires <= time.Now().Unix() || g.Attempts >= 5 || g.Digest == "" {
			return invalid
		}
		if subtle.ConstantTimeCompare([]byte(g.Digest), []byte(digest(col, id, g.Email, input.Code))) != 1 {
			_, err := tx.DB().Update(table, dbx.Params{"attempts": g.Attempts + 1}, key(col, id)).Execute()
			if err != nil {
				return e.InternalServerError("Could not record confirmation attempt.", err)
			}
			proofRejected = true
			return nil
		}
		record, err := tx.FindRecordById(col, id)
		if err != nil {
			return e.NotFoundError("Guest account not found.", nil)
		}
		if record.TokenKey() != r.TokenKey() {
			return e.UnauthorizedError("The guest authorization is no longer valid.", nil)
		}
		record.SetEmail(g.Email)
		record.SetVerified(true)
		record.SetPassword(input.Password)
		record.RefreshTokenKey()
		if err := tx.Save(record); err != nil {
			return e.BadRequestError("The account could not be upgraded. Check whether the email is already used and the password meets the collection policy.", err)
		}
		if _, err := tx.DB().Delete(table, key(col, id)).Execute(); err != nil {
			return e.InternalServerError("Could not finalize the account upgrade.", err)
		}
		return apis.RecordAuthResponse(e, record, upgradeMethod, nil)
	})
	if proofRejected && err == nil {
		return invalid
	}
	return err
}
