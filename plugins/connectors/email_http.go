package connectors

import (
	"context"
	"errors"
	"net/http"
	"net/mail"

	"github.com/segz7448/novabase/tools/mailer"
)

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
