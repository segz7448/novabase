package connectors

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"

	"github.com/segz7448/novabase/core"
	"github.com/segz7448/novabase/plugins/passwordless"
	"github.com/segz7448/novabase/tools/router"
)

const twilioID = "twilio"
const twilioMagicFrom = "+15005550006"

var twilioSID = regexp.MustCompile(`^AC[0-9a-fA-F]{32}$`)
var e164 = regexp.MustCompile(`^\+[1-9][0-9]{7,14}$`)

type twilioConfig struct {
	SID        string `json:"sid"`
	Token      string `json:"token"`
	From       string `json:"from"`
	Collection string `json:"collection"`
}

type twilioMailer struct {
	p        *service
	settings twilioConfig
}

func (t twilioMailer) Send(ctx context.Context, phone, code string) error {
	return t.p.sendTwilio(ctx, t.settings, phone, "Your NovaBase sign-in code is "+code+". It expires in five minutes.")
}

// ResolveTwilio is used only by the passwordless plugin for application auth
// collections. It never selects the superuser collection or test credentials.
func ResolveTwilio(app core.App) (string, passwordless.SMSSender) {
	p, ok := app.Store().Get(storeKey).(*service)
	if !ok || !p.initialized.Load() {
		return "", nil
	}
	var cfg twilioConfig
	if err := p.vault.read(app, twilioID, &cfg); err != nil || !cfg.valid() || cfg.From == twilioMagicFrom || cfg.Collection == "" {
		return "", nil
	}
	return cfg.Collection, twilioMailer{p, cfg}
}

func (c *twilioConfig) valid() bool {
	c.SID = strings.TrimSpace(c.SID)
	c.Token = strings.TrimSpace(c.Token)
	c.From = strings.TrimSpace(c.From)
	c.Collection = strings.TrimSpace(c.Collection)
	return twilioSID.MatchString(c.SID) && len(c.Token) > 0 && len(c.Token) <= 128 && !strings.ContainsAny(c.Token, "\r\n\x00") && e164.MatchString(c.From)
}

func (p *service) bindTwilio(g *router.RouterGroup[*core.RequestEvent]) {
	g.PUT("/"+twilioID, func(e *core.RequestEvent) error {
		var c twilioConfig
		if err := e.BindBody(&c); err != nil || !c.valid() {
			return e.BadRequestError("Enter a Twilio account SID, auth token and E.164 sending number.", nil)
		}
		if c.From == twilioMagicFrom {
			c.Collection = "" // test mode never routes real OTPs
		} else {
			col, err := e.App.FindCachedCollectionByNameOrId(c.Collection)
			if err != nil || !col.IsAuth() || col.Name == core.CollectionNameSuperusers {
				return e.BadRequestError("Select an application auth collection, not superusers.", nil)
			}
			c.Collection = col.Id
		}
		if err := p.vault.save(e.App, twilioID, c); err != nil {
			return connectorError(e, err)
		}
		connectorAudit(e, "update", twilioID)
		return e.NoContent(http.StatusNoContent)
	})
	g.DELETE("/"+twilioID, remove(twilioID))
	g.POST("/"+twilioID+"/test", func(e *core.RequestEvent) error {
		var c twilioConfig
		if err := p.vault.read(e.App, twilioID, &c); err != nil {
			return connectorError(e, err)
		}
		if !c.valid() || c.From != twilioMagicFrom {
			return e.BadRequestError("This test requires Twilio Test Credentials and the magic From number +15005550006. It never uses a normal From number.", nil)
		}
		if err := p.sendTwilio(e.Request.Context(), c, "+12025550123", "NovaBase Twilio sandbox test."); err != nil {
			return connectorError(e, err)
		}
		return e.JSON(http.StatusOK, map[string]any{"accepted": true, "delivered": false})
	})
}

func (p *service) sendTwilio(ctx context.Context, c twilioConfig, to, text string) error {
	if !twilioSID.MatchString(c.SID) || !e164.MatchString(c.From) || !e164.MatchString(to) {
		return errProvider
	}
	form := url.Values{"From": {c.From}, "To": {to}, "Body": {text}}
	req, err := http.NewRequestWithContext(ctx, "POST", "https://api.twilio.com/2010-04-01/Accounts/"+c.SID+"/Messages.json", strings.NewReader(form.Encode()))
	if err != nil {
		return errProvider
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.SetBasicAuth(c.SID, c.Token)
	res, err := p.client.Do(req)
	if err != nil {
		return errProvider
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusCreated {
		return errProvider
	}
	var result struct {
		SID    string `json:"sid"`
		Status string `json:"status"`
	}
	if json.NewDecoder(io.LimitReader(res.Body, 64<<10)).Decode(&result) != nil || !strings.HasPrefix(result.SID, "SM") || result.Status == "failed" || result.Status == "undelivered" || result.Status == "" {
		return errProvider
	}
	return nil
}
