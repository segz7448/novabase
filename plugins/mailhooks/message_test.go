package mailhooks

import (
	"encoding/base64"
	"strings"
	"testing"
)

func TestMIMEPayloadAndLimits(t *testing.T) {
	raw := strings.Join([]string{
		"From: Header Only <fake@example.test>",
		"Subject: =?ISO-8859-1?Q?caf=E9?=",
		"Message-ID: <demo@example.test>",
		`Content-Type: multipart/mixed; boundary="outer"`,
		``, `--outer`,
		`Content-Type: multipart/alternative; boundary="inner"`,
		``, `--inner`,
		`Content-Type: text/plain; charset=ISO-8859-1`,
		`Content-Transfer-Encoding: quoted-printable`,
		``, `caf=E9`, `--inner`,
		`Content-Type: text/html`,
		``, `<p>Hi</p>`, `--inner--`, `--outer`,
		`Content-Type: application/octet-stream`,
		`Content-Disposition: attachment; filename*=UTF-8''test%20doc.bin`,
		`Content-Transfer-Encoding: base64`,
		``, `AAEC`, `--outer--`, ``,
	}, "\r\n")
	payload := messagePayload(delivery{ID: "fixture", From: "mailbox@example.test", To: "support@example.test", Raw: []byte(raw)}, 2)
	if payload["subject"] != "café" || payload["text"] != "café" || payload["html"] != "<p>Hi</p>" || payload["messageId"] != "<demo@example.test>" || payload["envelopeFrom"] != "mailbox@example.test" || payload["senderAuthenticated"] != false || payload["attempt"] != 2 || payload["parseWarning"] != nil {
		t.Fatalf("message metadata: %#v", payload)
	}
	parts, ok := payload["attachments"].([]map[string]any)
	if !ok || len(parts) != 1 || parts[0]["filename"] != "test doc.bin" || parts[0]["dataBase64"] != "AAEC" || parts[0]["size"] != 3 {
		t.Fatalf("attachments: %#v", parts)
	}
	if payload["rawBase64"] != base64.StdEncoding.EncodeToString([]byte(raw)) {
		t.Fatal("raw data changed")
	}
	raw = "Content-Type: multipart/mixed; boundary=x\r\n\r\n" + strings.Repeat("--x\r\n\r\nx\r\n", maxParts+5) + "--x--\r\n"
	if result := messagePayload(delivery{Raw: []byte(raw)}, 1); result["parseWarning"] == nil {
		t.Fatal("MIME limit not enforced")
	}
}

func TestSMTPPaths(t *testing.T) {
	for _, bad := range []string{"FROM:<a@example.test>extra", "FROM:< name@example.test>", "FROM:<a@example.test\r>", "FROM:<>", "FROM:Name <a@example.test>"} {
		if _, _, ok := smtpPath(bad, "FROM:", false); ok {
			t.Fatalf("invalid path accepted: %q", bad)
		}
	}
	if address, options, ok := smtpPath("from: <a@example.test> SIZE=9 BODY=8BITMIME", "FROM:", false); !ok || address != "a@example.test" || options != "SIZE=9 BODY=8BITMIME" {
		t.Fatal(address, options, ok)
	}
	if address, _, ok := smtpPath("FROM:<>", "FROM:", true); !ok || address != "" {
		t.Fatal("null return path rejected")
	}
}
