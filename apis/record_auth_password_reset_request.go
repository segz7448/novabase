package apis

import (
	"errors"
	"net/http"

	validation "github.com/pocketbase/ozzo-validation/v4"
	"github.com/pocketbase/ozzo-validation/v4/is"
	"github.com/segz7448/novabase/core"
	"github.com/segz7448/novabase/mails"
)

func recordRequestPasswordReset(e *core.RequestEvent) error {
	collection, err := findAuthCollection(e)
	if err != nil {
		return err
	}

	if !collection.PasswordAuth.Enabled {
		return e.BadRequestError("The collection is not configured to allow password authentication.", nil)
	}

	form := new(recordRequestPasswordResetForm)
	if err = e.BindBody(form); err != nil {
		return firstApiError(err, e.BadRequestError("An error occurred while loading the submitted data.", err))
	}
	if err = form.validate(); err != nil {
		return firstApiError(err, e.BadRequestError("An error occurred while validating the submitted data.", err))
	}

	record, err := e.App.FindAuthRecordByEmail(collection, form.Email)
	if err != nil {
		// eagerly write 204 response as a very basic measure against emails enumeration
		e.NoContent(http.StatusNoContent)
		return errors.New("auth mail record unavailable")
	}

	resendKey := getPasswordResetResendKey(record)
	if e.App.Store().Has(resendKey) {
		// eagerly write 204 response as a very basic measure against emails enumeration
		e.NoContent(http.StatusNoContent)
		return errors.New("try again later - you've already requested a password reset email")
	}

	event := new(core.RecordRequestPasswordResetRequestEvent)
	event.RequestEvent = e
	event.Collection = collection
	event.Record = record

	return e.App.OnRecordRequestPasswordResetRequest().Trigger(event, func(e *core.RecordRequestPasswordResetRequestEvent) error {
		queueRecordMail(e.App, e.Record, core.PasswordResetMail, resendKey, mails.SendRecordPasswordReset)

		return execAfterSuccessTx(true, e.App, func() error {
			return e.NoContent(http.StatusNoContent)
		})
	})
}

// -------------------------------------------------------------------

type recordRequestPasswordResetForm struct {
	Email string `form:"email" json:"email"`
}

func (form *recordRequestPasswordResetForm) validate() error {
	return validation.ValidateStruct(form,
		validation.Field(&form.Email, validation.Required, validation.Length(1, 255), is.EmailFormat),
	)
}

func getPasswordResetResendKey(record *core.Record) string {
	return "@limitPasswordResetEmail_" + record.Collection().Id + record.Id
}
