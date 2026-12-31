package connectors

import (
	"context"
	"errors"
	"net/http"
	"net/mail"
	"strings"

	"github.com/segz7448/novabase/tools/mailer"
)

type emailAddress struct {
	Email string `json:"email"`
	Name  string `json:"name,omitempty"`
}

func apiAddress(a mail.Address) emailAddress { return emailAddress{Email: a.Address, Name: a.Name} }

func apiAddresses(addrs []mail.Address) []emailAddress {
	vals := make([]emailAddress, 0, len(addrs))
	for _, a := range addrs {
		vals = append(vals, apiAddress(a))
	}
	return vals
}

// plainOrNamed formats an address without angle brackets when it has no name.
// Resend rejects the bare "<user@host>" form that mail.Address.String returns.
func plainOrNamed(a mail.Address) string {
	if a.Name == "" {
		return a.Address
	}
	return a.String()
}

func addressStrings(addrs []mail.Address) []string {
	vals := make([]string, 0, len(addrs))
	for _, a := range addrs {
		vals = append(vals, plainOrNamed(a))
	}
	return vals
}

func bearer(key string) http.Header { return http.Header{"Authorization": {"Bearer " + key}} }

func fields(body map[string]any, vals map[string]string) {
	for k, v := range vals {
		if v != "" {
			body[k] = v
		}
	}
}

func addrFields(body map[string]any, vals map[string][]mail.Address) {
	for k, v := range vals {
		if len(v) > 0 {
			body[k] = apiAddresses(v)
		}
	}
}

var errOneReply = errors.New("the mail connector accepts one valid Reply-To address")
var errSenderShape = errors.New("Sender transactional email requires one To recipient and does not support CC, BCC or private attachments")
var errInlineBrevo = errors.New("Brevo connector does not support inline attachments")

func oneReply(reply string) (emailAddress, error) {
	a, err := mail.ParseAddress(reply)
	if err != nil {
		return emailAddress{}, errOneReply
	}
	return apiAddress(*a), nil
}

func (p *service) brevo(ctx context.Context, c emailConfig, msg *mailer.Message, sandbox bool) error {
	if len(msg.InlineAttachments) != 0 {
		return errInlineBrevo
	}
	items, err := packAttachments(msg)
	if err != nil {
		return err
	}
	headers, reply := mailHeaders(msg)
	// Only this connector's dedicated test action may set the sandbox header.
	// An application message must never silently drop delivery via custom metadata.
	for k := range headers {
		if strings.EqualFold(k, "X-Sib-Sandbox") {
			delete(headers, k)
		}
	}
	if sandbox {
		headers["X-Sib-Sandbox"] = "drop"
	}
	body := map[string]any{"sender": apiAddress(msg.From), "to": apiAddresses(msg.To), "subject": msg.Subject}
	fields(body, map[string]string{"htmlContent": msg.HTML, "textContent": msg.Text})
	addrFields(body, map[string][]mail.Address{"cc": msg.Cc, "bcc": msg.Bcc})
	if len(headers) > 0 {
		body["headers"] = headers
	}
	if reply != "" {
		a, err := oneReply(reply)
		if err != nil {
			return err
		}
		body["replyTo"] = a
	}
	if len(items) > 0 {
		rows := make([]map[string]string, 0, len(items))
		for _, a := range items {
			rows = append(rows, map[string]string{"name": a.name, "content": a.encoded})
		}
		body["attachment"] = rows
	}
	var result struct {
		MessageID string `json:"messageId"`
	}
	if err := p.postJSON(ctx, "https://api.brevo.com/v3/smtp/email", body, http.Header{"Api-Key": {c.Key}}, &result); err != nil || result.MessageID == "" {
		return errProvider
	}
	return nil
}

func (p *service) resend(ctx context.Context, c emailConfig, msg *mailer.Message) error {
	items, err := packAttachments(msg)
	if err != nil {
		return err
	}
	headers, reply := mailHeaders(msg)
	body := map[string]any{"from": plainOrNamed(msg.From), "to": addressStrings(msg.To), "subject": msg.Subject}
	fields(body, map[string]string{"html": msg.HTML, "text": msg.Text})
	for k, v := range map[string][]mail.Address{"cc": msg.Cc, "bcc": msg.Bcc} {
		if len(v) > 0 {
			body[k] = addressStrings(v)
		}
	}
	if len(headers) > 0 {
		body["headers"] = headers
	}
	if reply != "" {
		list, err := mail.ParseAddressList(reply)
		if err != nil {
			return errors.New("invalid Reply-To addresses")
		}
		vals := make([]string, 0, len(list))
		for _, a := range list {
			vals = append(vals, plainOrNamed(*a))
		}
		body["reply_to"] = vals
	}
	if len(items) > 0 {
		rows := make([]map[string]string, 0, len(items))
		for _, a := range items {
			row := map[string]string{"filename": a.name, "content": a.encoded, "content_type": a.mime}
			if a.cid != "" {
				row["content_id"] = a.cid
			}
			rows = append(rows, row)
		}
		body["attachments"] = rows
	}
	var result struct {
		ID string `json:"id"`
	}
	if err := p.postJSON(ctx, "https://api.resend.com/emails", body, bearer(c.Key), &result); err != nil || result.ID == "" {
		return errProvider
	}
	return nil
}

func (p *service) sender(ctx context.Context, c emailConfig, msg *mailer.Message) error {
	if len(msg.To) != 1 || len(msg.Cc)+len(msg.Bcc)+len(msg.Attachments)+len(msg.InlineAttachments) > 0 {
		return errSenderShape
	}
	from := apiAddress(msg.From)
	if from.Name == "" {
		from.Name = from.Email
	}
	headers, reply := mailHeaders(msg)
	if reply != "" {
		headers["Reply-To"] = reply
	}
	body := map[string]any{"from": from, "to": apiAddress(msg.To[0]), "subject": msg.Subject}
	fields(body, map[string]string{"html": msg.HTML, "text": msg.Text})
	if len(headers) > 0 {
		body["headers"] = headers
	}
	var result struct {
		OK bool   `json:"success"`
		ID string `json:"emailId"`
	}
	if err := p.postJSON(ctx, "https://api.sender.net/v2/message/send", body, bearer(c.Key), &result); err != nil || !result.OK || result.ID == "" {
		return errProvider
	}
	return nil
}

func (p *service) sendgrid(ctx context.Context, c emailConfig, msg *mailer.Message, sandbox bool) error {
	items, err := packAttachments(msg)
	if err != nil {
		return err
	}
	headers, reply := mailHeaders(msg)
	to := map[string]any{"to": apiAddresses(msg.To)}
	addrFields(to, map[string][]mail.Address{"cc": msg.Cc, "bcc": msg.Bcc})
	content := []map[string]string{}
	if msg.Text != "" {
		content = append(content, map[string]string{"type": "text/plain", "value": msg.Text})
	}
	if msg.HTML != "" {
		content = append(content, map[string]string{"type": "text/html", "value": msg.HTML})
	}
	body := map[string]any{"from": apiAddress(msg.From), "subject": msg.Subject, "personalizations": []any{to}, "content": content}
	if len(headers) > 0 {
		body["headers"] = headers
	}
	if reply != "" {
		list, err := mail.ParseAddressList(reply)
		if err != nil {
			return errors.New("invalid Reply-To addresses")
		}
		vals := make([]emailAddress, 0, len(list))
		for _, a := range list {
			vals = append(vals, apiAddress(*a))
		}
		body["reply_to_list"] = vals
	}
	if len(items) > 0 {
		rows := make([]map[string]string, 0, len(items))
		for _, a := range items {
			row := map[string]string{"filename": a.name, "content": a.encoded, "type": a.mime, "disposition": "attachment"}
			if a.cid != "" {
				row["content_id"] = a.cid
				row["disposition"] = "inline"
			}
			rows = append(rows, row)
		}
		body["attachments"] = rows
	}
	if sandbox {
		body["mail_settings"] = map[string]any{"sandbox_mode": map[string]bool{"enable": true}}
	}
	return p.postJSON(ctx, "https://api.sendgrid.com/v3/mail/send", body, bearer(c.Key), nil)
}
