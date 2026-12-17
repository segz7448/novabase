package mailhooks

import (
	"bytes"
	"encoding/base64"
	"errors"
	"io"
	"mime"
	"mime/multipart"
	"mime/quotedprintable"
	"net/mail"
	"strings"

	"golang.org/x/net/html/charset"
)

const (
	maxParts   = 32
	maxDepth   = 5
	maxText    = 256 << 10
	maxDecoded = 512 << 10
)

var mimeWords = mime.WordDecoder{CharsetReader: charset.NewReaderLabel}

func messagePayload(d delivery, attempt int) map[string]any {
	out := map[string]any{
		"source": "mail", "deliveryId": d.ID, "attempt": attempt, "receivedAt": d.ReceivedAt,
		"envelopeFrom": d.From, "envelopeTo": d.To, "senderAuthenticated": false,
		"rawBase64": base64.StdEncoding.EncodeToString(d.Raw),
		"text":      "", "html": "", "attachments": []map[string]any{},
	}
	m, err := mail.ReadMessage(bytes.NewReader(d.Raw))
	if err != nil {
		out["parseWarning"] = "Invalid mail header block"
		return out
	}
	headers := make(map[string]string)
	for _, k := range []string{"From", "To", "Cc", "Reply-To", "Message-Id", "Subject", "Date", "In-Reply-To", "References"} {
		if value := m.Header.Get(k); value != "" {
			if decoded, err := mimeWords.DecodeHeader(value); err == nil {
				value = decoded
			}
			headers[k] = cleanDisplay(value, 4096)
		}
	}
	out["subject"] = headers["Subject"]
	out["messageId"] = headers["Message-Id"]
	out["headers"] = headers
	p := &mimeParts{attachments: []map[string]any{}}
	if err := p.read(m.Header.Get, m.Body, 0); err != nil {
		out["parseWarning"] = "MIME parts are incomplete or unsupported; rawBase64 preserves the original message"
	}
	out["text"] = p.text.String()
	out["html"] = p.html.String()
	out["attachments"] = p.attachments
	return out
}

type mimeParts struct {
	parts       int
	binaryBytes int
	text, html  strings.Builder
	attachments []map[string]any
}

func (p *mimeParts) read(header func(string) string, r io.Reader, depth int) error {
	p.parts++
	if p.parts > maxParts || depth > maxDepth {
		return errors.New("too many message parts")
	}
	contentType := header("Content-Type")
	if contentType == "" {
		contentType = "text/plain"
	}
	kind, params, err := mime.ParseMediaType(contentType)
	if err != nil {
		return err
	}
	encoding := strings.ToLower(strings.TrimSpace(header("Content-Transfer-Encoding")))
	switch encoding {
	case "", "7bit", "8bit", "binary":
	case "base64":
		r = base64.NewDecoder(base64.StdEncoding, r)
	case "quoted-printable":
		r = quotedprintable.NewReader(r)
	default:
		return errors.New("unsupported transfer encoding")
	}
	if strings.HasPrefix(kind, "multipart/") {
		if params["boundary"] == "" {
			return errors.New("missing multipart boundary")
		}
		multipartReader := multipart.NewReader(r, params["boundary"])
		for {
			part, err := multipartReader.NextRawPart()
			if err == io.EOF {
				return nil
			}
			if err != nil {
				return err
			}
			if err := p.read(part.Header.Get, part, depth+1); err != nil {
				return err
			}
			_ = part.Close()
		}
	}
	disposition, fields, _ := mime.ParseMediaType(header("Content-Disposition"))
	name := fields["filename"]
	if name == "" {
		name = params["name"]
	}
	if name != "" || disposition == "attachment" || (kind != "text/plain" && kind != "text/html") {
		limit := maxDecoded - p.binaryBytes
		data, err := io.ReadAll(io.LimitReader(r, int64(limit+1)))
		if err != nil {
			return err
		}
		if len(data) > limit {
			return errors.New("attachment size limit")
		}
		if decoded, err := mimeWords.DecodeHeader(name); err == nil {
			name = decoded
		}
		p.binaryBytes += len(data)
		p.attachments = append(p.attachments, map[string]any{"filename": cleanDisplay(name, 256), "contentType": kind,
			"contentId": cleanDisplay(strings.Trim(header("Content-ID"), "<>"), 256), "size": len(data), "dataBase64": base64.StdEncoding.EncodeToString(data)})
		return nil
	}
	if enc := params["charset"]; enc != "" && !strings.EqualFold(enc, "utf-8") && !strings.EqualFold(enc, "us-ascii") {
		r, err = charset.NewReaderLabel(enc, r)
		if err != nil {
			return err
		}
	}
	body := &p.text
	if kind == "text/html" {
		body = &p.html
	}
	remaining := maxText - body.Len()
	content, err := io.ReadAll(io.LimitReader(r, int64(remaining+1)))
	if err != nil {
		return err
	}
	if len(content) == 0 {
		return nil
	}
	if body.Len() > 0 && remaining > 1 {
		body.WriteByte('\n')
		remaining--
	}
	if len(content) > remaining {
		body.WriteString(strings.ToValidUTF8(string(content[:remaining]), ""))
		return errors.New("text size limit")
	}
	body.WriteString(strings.ToValidUTF8(string(content), ""))
	return nil
}

func cleanDisplay(in string, limit int) string {
	in = strings.Map(func(r rune) rune {
		if r < ' ' || r == 127 {
			return ' '
		}
		return r
	}, in)
	if len(in) > limit {
		return strings.ToValidUTF8(in[:limit], "")
	}
	return in
}
