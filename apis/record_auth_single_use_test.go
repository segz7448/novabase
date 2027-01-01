package apis_test

import (
	"net/http"
	"strings"
	"testing"

	"github.com/segz7448/novabase/core"
	"github.com/segz7448/novabase/tests"
)

// A request that passed the OTP checks must not log in if another request used
// the same OTP before it.
func TestRecordAuthWithOTPUsedMeanwhile(t *testing.T) {
	scenario := tests.ApiScenario{
		Name:   "OTP consumed between the check and the use",
		Method: http.MethodPost,
		URL:    "/api/collections/users/auth-with-otp",
		Body:   strings.NewReader(`{"otpId":"otprecord000001","password":"123456"}`),
		BeforeTestFunc: func(t testing.TB, app *tests.TestApp, e *core.ServeEvent) {
			user, err := app.FindAuthRecordByEmail("users", "test@example.com")
			if err != nil {
				t.Fatal(err)
			}
			user.Collection().MFA.Enabled = false
			user.Collection().OTP.Enabled = true
			if err := app.Save(user.Collection()); err != nil {
				t.Fatal(err)
			}
			otp := core.NewOTP(app)
			otp.Id = "otprecord000001"
			otp.SetCollectionRef(user.Collection().Id)
			otp.SetRecordRef(user.Id)
			otp.SetPassword("123456")
			if err := app.Save(otp); err != nil {
				t.Fatal(err)
			}
			app.OnRecordAuthWithOTPRequest().BindFunc(func(e *core.RecordAuthWithOTPRequestEvent) error {
				other, err := e.App.FindOTPById(e.OTP.Id)
				if err != nil {
					return err
				}
				if err := e.App.Delete(other); err != nil {
					return err
				}
				return e.Next()
			})
		},
		ExpectedStatus:  400,
		ExpectedContent: []string{`Invalid or expired OTP`},
		NotExpectedContent: []string{`"token"`},
	}
	scenario.Test(t)
}

// The same applies to an MFA session finishing a second login method.
func TestMFASessionUsedMeanwhile(t *testing.T) {
	scenario := tests.ApiScenario{
		Name:   "MFA session consumed between the check and the use",
		Method: http.MethodPost,
		URL:    "/api/collections/users/auth-with-password?mfaId=mfarecord000001",
		Body:   strings.NewReader(`{"identity":"test@example.com","password":"1234567890"}`),
		BeforeTestFunc: func(t testing.TB, app *tests.TestApp, e *core.ServeEvent) {
			user, err := app.FindAuthRecordByEmail("users", "test@example.com")
			if err != nil {
				t.Fatal(err)
			}
			user.Collection().MFA.Enabled = true
			user.Collection().OTP.Enabled = true
			user.Collection().PasswordAuth.Enabled = true
			if err := app.Save(user.Collection()); err != nil {
				t.Fatal(err)
			}
			mfa := core.NewMFA(app)
			mfa.Id = "mfarecord000001"
			mfa.SetCollectionRef(user.Collection().Id)
			mfa.SetRecordRef(user.Id)
			mfa.SetMethod(core.MFAMethodOTP)
			if err := app.Save(mfa); err != nil {
				t.Fatal(err)
			}
			// another request removes it after this one has read it
			app.OnRecordDelete(core.CollectionNameMFAs).BindFunc(func(e *core.RecordEvent) error {
				_, err := e.App.NonconcurrentDB().NewQuery("DELETE FROM _mfas WHERE id='mfarecord000001'").Execute()
				if err != nil {
					return err
				}
				return e.Next()
			})
		},
		ExpectedStatus:     400,
		ExpectedContent:    []string{`Invalid or expired MFA session`},
		NotExpectedContent: []string{`"token"`},
	}
	scenario.Test(t)
}
