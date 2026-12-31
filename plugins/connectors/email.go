package connectors

import (
	"context"
	"database/sql"
	"encoding/base64"
	"errors"
	"io"
	"net/http"
	"net/mail"
	"sort"
	"strings"

	"github.com/pocketbase/dbx"
	"github.com/segz7448/novabase/core"
	"github.com/segz7448/novabase/plugins/audit"
	"github.com/segz7448/novabase/tools/mailer"
	"github.com/segz7448/novabase/tools/router"
)

const publicPostmarkTestToken = "POSTMARK_API_TEST"
const maxAttachmentBytes = 7 << 20 // limit raw bytes before base64 expansion

var emailProviders = []string{"postmark", "brevo", "resend", "sender", "sendgrid"}

type emailConfig struct {
	Key        string `json:"key"`
	WorkflowID string `json:"workflowId,omitempty"`
}

func (c *emailConfig) valid() bool {
	c.Key = strings.TrimSpace(c.Key)
	return c.Key != "" && len(c.Key) <= 512 && !strings.ContainsAny(c.Key, "\r\n\x00")
}

func activeMailer(app core.App) (string, error) {
	var value string
	err := app.ConcurrentDB().NewQuery(`SELECT value FROM _nb_connector_runtime WHERE name='mail'`).Row(&value)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return value, err
}

func toggleMailer(app core.App, id string, enable bool, v vault) error {
	return app.RunInTransaction(func(tx core.App) error {
		if !enable {
			_, err := tx.DB().Delete("_nb_connector_runtime", dbx.HashExp{"name": "mail", "value": id}).Execute()
			return err
		}
		var c emailConfig
		if err := v.read(tx, id, &c); err != nil {
			return err
		}
		if id == "postmark" && c.Key == publicPostmarkTestToken {
			return errProvider
		}
		_, err := tx.DB().NewQuery(`INSERT INTO _nb_connector_runtime(name,value) VALUES('mail',{:id})
   ON CONFLICT(name) DO UPDATE SET value=excluded.value`).Bind(dbx.Params{"id": id}).Execute()
		return err
	})
}

func (p *service) bindEmail(g *router.RouterGroup[*core.RequestEvent]) {
	for _, id := range emailProviders {
		g.PUT("/"+id, func(e *core.RequestEvent) error {
			var c emailConfig
			if err := e.BindBody(&c); err != nil || !c.valid() || id == "postmark" && c.Key == publicPostmarkTestToken {
				return e.BadRequestError("Enter a production provider key. Use the sandbox test button to test without sending.", nil)
			}
			c.WorkflowID = strings.TrimSpace(c.WorkflowID)
			if c.WorkflowID != "" && (id != "sender" || !providerID.MatchString(c.WorkflowID)) {
				return e.BadRequestError("Enter a valid Sender workflow ID.", nil)
			}
			if p.vault.aead == nil {
				return connectorError(e, errKey)
			}
			if id == "postmark" {
				if err := p.checkPostmark(e.Request.Context(), c); err != nil {
					return connectorError(e, err)
				}
			}
			if err := p.vault.save(e.App, id, c); err != nil {
				return connectorError(e, err)
			}
			connectorAudit(e, "update", id)
			return e.NoContent(http.StatusNoContent)
		})
		g.POST("/"+id+"/activate", func(e *core.RequestEvent) error {
			if !p.initialized.Load() {
				return connectorError(e, errNotConfigured)
			}
			if err := toggleMailer(e.App, id, true, p.vault); err != nil {
				return connectorError(e, err)
			}
			connectorAudit(e, "activate", id)
			return e.NoContent(http.StatusNoContent)
		})
		g.POST("/"+id+"/deactivate", func(e *core.RequestEvent) error {
			if !p.initialized.Load() {
				return e.NoContent(http.StatusNoContent)
			}
			if err := toggleMailer(e.App, id, false, p.vault); err != nil {
				return connectorError(e, err)
			}
			connectorAudit(e, "deactivate", id)
			return e.NoContent(http.StatusNoContent)
		})
		g.DELETE("/"+id, func(e *core.RequestEvent) error {
			if !p.initialized.Load() {
				return e.NoContent(http.StatusNoContent)
			}
			err := e.App.RunInTransaction(func(tx core.App) error {
				if _, err := tx.DB().Delete("_nb_connector_runtime", dbx.HashExp{"name": "mail", "value": id}).Execute(); err != nil {
					return err
				}
				return disconnect(tx, id)
			})
			if err != nil {
				return connectorError(e, err)
			}
			connectorAudit(e, "delete", id)
			return e.NoContent(http.StatusNoContent)
		})
		if id == "brevo" || id == "sendgrid" {
			g.POST("/"+id+"/test", func(e *core.RequestEvent) error {
				if !p.initialized.Load() {
					return connectorError(e, errNotConfigured)
				}
				var c emailConfig
				if err := p.vault.read(e.App, id, &c); err != nil {
					return connectorError(e, err)
				}
				msg := &mailer.Message{From: mail.Address{Name: e.App.Settings().Meta.SenderName, Address: e.App.Settings().Meta.SenderAddress}, To: []mail.Address{{Address: "recipient@example.com"}}, Subject: "NovaBase connector sandbox test", Text: "This test validates the request without delivery."}
				var err error
				switch id {
				case "brevo":
					err = p.brevo(e.Request.Context(), c, msg, true)
				case "sendgrid":
					err = p.sendgrid(e.Request.Context(), c, msg, true)
				}
				if err != nil {
					return connectorError(e, err)
				}
				return e.JSON(http.StatusOK, map[string]any{"accepted": true, "delivered": false})
			})
		}
	}
	g.POST("/postmark/test", func(e *core.RequestEvent) error {
		err := p.sendMail(e.Request.Context(), "postmark", emailConfig{Key: publicPostmarkTestToken}, &mailer.Message{
			From: mail.Address{Name: "NovaBase QA", Address: "qa@example.com"}, To: []mail.Address{{Address: "recipient@example.com"}},
			Subject: "NovaBase Postmark sandbox test", Text: "This request uses Postmark's no-delivery test token.",
		})
		if err != nil {
			return connectorError(e, err)
		}
		return e.JSON(http.StatusOK, map[string]any{"accepted": true, "delivered": false})
	})
}

func connectorAudit(e *core.RequestEvent, action, id string) {
	audit.Write(e.App, action, "_connector:"+id, id, e.Auth.Id, "superuser", e.RealIP(), nil)
}

type mailClient struct {
	p  *service
	id string
	c  emailConfig
}

func (m mailClient) Send(msg *mailer.Message) error {
	return m.p.sendMail(context.Background(), m.id, m.c, msg)
}

func (p *service) bindMailer(app core.App) {
	app.OnMailerSend().BindFunc(func(e *core.MailerEvent) error {
		if !p.initialized.Load() {
			return e.Next()
		}
		id, err := activeMailer(e.App)
		if err != nil {
			return errors.New("could not read active mail connector")
		}
		if id != "" {
			var c emailConfig
			if err := p.vault.read(e.App, id, &c); err != nil {
				return err
			}
			if !c.valid() || c.Key == publicPostmarkTestToken {
				return errProvider
			}
			e.Mailer = mailClient{p, id, c}
		}
		return e.Next()
	})
}

type attachment struct{ name, encoded, mime, cid string }

func packAttachments(msg *mailer.Message) ([]attachment, error) {
	var items []attachment
	remaining := int64(maxAttachmentBytes)
	for idx, files := range []map[string]io.Reader{msg.Attachments, msg.InlineAttachments} {
		names := make([]string, 0, len(files))
		for k := range files {
			names = append(names, k)
		}
		sort.Strings(names)
		for _, name := range names {
			if files[name] == nil || name == "" || strings.ContainsAny(name, "\r\n\x00") || len(items) >= 50 {
				return nil, errors.New("invalid connector mail attachment")
			}
			b, err := io.ReadAll(io.LimitReader(files[name], remaining+1))
			if err != nil || int64(len(b)) > remaining {
				return nil, errors.New("could not read mail attachment or connector size limit exceeded")
			}
			remaining -= int64(len(b))
			a := attachment{name: name, encoded: base64.StdEncoding.EncodeToString(b), mime: http.DetectContentType(b)}
			if idx == 1 {
				a.cid = name
			}
			items = append(items, a)
		}
	}
	return items, nil
}

func joinAddresses(list []mail.Address) string {
	values := make([]string, 0, len(list))
	for _, addr := range list {
		values = append(values, addr.String())
	}
	return strings.Join(values, ", ")
}

func mailHeaders(msg *mailer.Message) (map[string]string, string) {
	headers := map[string]string{}
	var replyTo string
	for k, v := range msg.Headers {
		if strings.EqualFold(k, "Reply-To") {
			replyTo = v
		} else {
			headers[k] = v
		}
	}
	return headers, replyTo
}

func (p *service) sendMail(ctx context.Context, id string, c emailConfig, msg *mailer.Message) error {
	if msg == nil || msg.From.Address == "" || len(msg.To) == 0 || msg.Subject == "" || msg.HTML == "" && msg.Text == "" {
		return errors.New("mail connector needs a sender, a To recipient, a subject and a body")
	}
	switch id {
	case "postmark":
		return p.postmark(ctx, c, msg)
	case "brevo":
		return p.brevo(ctx, c, msg, false)
	case "resend":
		return p.resend(ctx, c, msg)
	case "sender":
		return p.sender(ctx, c, msg)
	case "sendgrid":
		return p.sendgrid(ctx, c, msg, false)
	default:
		return errNotConfigured
	}
}

func (p *service) postmark(ctx context.Context, c emailConfig, msg *mailer.Message) error {
	files, err := packAttachments(msg)
	if err != nil {
		return err
	}
	headers, reply := mailHeaders(msg)
	body := map[string]any{"From": msg.From.String(), "To": joinAddresses(msg.To), "Subject": msg.Subject}
	for k, v := range map[string]string{"Cc": joinAddresses(msg.Cc), "Bcc": joinAddresses(msg.Bcc), "ReplyTo": reply, "HtmlBody": msg.HTML, "TextBody": msg.Text} {
		if v != "" {
			body[k] = v
		}
	}
	if len(headers) != 0 {
		rows := []map[string]string{}
		for k, v := range headers {
			rows = append(rows, map[string]string{"Name": k, "Value": v})
		}
		body["Headers"] = rows
	}
	if len(files) != 0 {
		rows := []map[string]string{}
		for _, a := range files {
			row := map[string]string{"Name": a.name, "Content": a.encoded, "ContentType": a.mime}
			if a.cid != "" {
				row["ContentID"] = "cid:" + a.cid
			}
			rows = append(rows, row)
		}
		body["Attachments"] = rows
	}
	var result struct {
		ErrorCode *int
		MessageID string
	}
	err = p.postJSON(ctx, "https://api.postmarkapp.com/email", body, http.Header{"X-Postmark-Server-Token": {c.Key}}, &result)
	if err != nil || result.ErrorCode == nil || *result.ErrorCode != 0 || result.MessageID == "" {
		return errProvider
	}
	return nil
}

// checkPostmark validates a server token without sending mail. The response
// can list credentials, so never read it into application data or return it.
func (p *service) checkPostmark(ctx context.Context, c emailConfig) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://api.postmarkapp.com/server", nil)
	if err != nil {
		return errProvider
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("X-Postmark-Server-Token", c.Key)
	res, err := p.client.Do(req)
	if err != nil {
		return errProvider
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return errProvider
	}
	return nil
}
