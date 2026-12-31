package connectors

import (
	"context"
	"errors"
	"net/http"
	"net/mail"
	"strings"

	"github.com/segz7448/novabase/core"
	"github.com/segz7448/novabase/tools/mailer"
	"github.com/segz7448/novabase/tools/router"
)

var errInvalidContact = errors.New("invalid Sender contact email")

// StartSenderWorkflow starts the preconfigured Sender workflow for an authorized
// contact. The remote workflow may send email or SMS and consume credits. Call
// only from trusted code after the application's opt-in and budget checks.
func StartSenderWorkflow(ctx context.Context, app core.App, email string) error {
	p, ok := app.Store().Get(storeKey).(*service)
	if !ok || !p.initialized.Load() {
		return errNotConfigured
	}
	return p.startSenderWorkflow(ctx, app, email)
}

func (p *service) startSenderWorkflow(ctx context.Context, app core.App, email string) error {
	email = strings.TrimSpace(email)
	address, err := mail.ParseAddress(email)
	if err != nil || address.Address != email || len(email) > 254 {
		return errInvalidContact
	}
	var c emailConfig
	if err := p.vault.read(app, "sender", &c); err != nil {
		return err
	}
	if !providerID.MatchString(c.WorkflowID) {
		return errNotConfigured
	}
	var out struct {
		Success bool `json:"success"`
	}
	if err := p.postJSON(ctx, "https://api.sender.net/v2/workflows/"+c.WorkflowID+"/start", map[string]string{"email": email}, bearer(c.Key), &out); err != nil || !out.Success {
		return errProvider
	}
	return nil
}

func (p *service) bindSenderWorkflow(g *router.RouterGroup[*core.RequestEvent]) {
	g.GET("/sender/workflow", func(e *core.RequestEvent) error {
		var c emailConfig
		if err := p.vault.read(e.App, "sender", &c); err != nil {
			return connectorError(e, err)
		}
		return e.JSON(http.StatusOK, map[string]bool{"workflowConfigured": providerID.MatchString(c.WorkflowID)})
	})
	g.POST("/sender/workflow", func(e *core.RequestEvent) error {
		var in struct {
			Email   string `json:"email"`
			Confirm bool   `json:"confirm"`
		}
		if err := e.BindBody(&in); err != nil || !in.Confirm {
			return e.BadRequestError("Confirm that Sender may start the configured workflow for this contact.", nil)
		}
		err := p.startSenderWorkflow(e.Request.Context(), e.App, in.Email)
		if err == errInvalidContact {
			return e.BadRequestError("Enter a valid contact email.", nil)
		}
		if err != nil {
			return connectorError(e, err)
		}
		connectorAudit(e, "start_workflow", "sender")
		return e.JSON(http.StatusOK, map[string]bool{"accepted": true})
	})
	g.POST("/resend/test", func(e *core.RequestEvent) error {
		var in struct {
			Confirm bool `json:"confirm"`
		}
		if e.BindBody(&in) != nil || !in.Confirm {
			return e.BadRequestError("Confirm use of one request against your Resend sending quota.", nil)
		}
		var c emailConfig
		if err := p.vault.read(e.App, "resend", &c); err != nil {
			return connectorError(e, err)
		}
		msg := &mailer.Message{From: mail.Address{Address: e.App.Settings().Meta.SenderAddress, Name: e.App.Settings().Meta.SenderName}, To: []mail.Address{{Address: "delivered@resend.dev"}}, Subject: "NovaBase Resend simulation", Text: "This is a synthetic provider simulation."}
		if err := p.resend(e.Request.Context(), c, msg); err != nil {
			return connectorError(e, err)
		}
		return e.JSON(200, map[string]bool{"accepted": true, "simulated": true})
	})
}
