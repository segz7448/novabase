package mailer

import (
	"context"
	"errors"
	"io"
	"net"
	"strings"
	"testing"
)

func TestSMTPRejectOversizedDataBeforeDial(t *testing.T) {
	c := SMTPClient{DialContext: func(context.Context, string, string) (net.Conn, error) {
		t.Fatal("attempted to dial with an oversized message")
		return nil, nil
	}}
	err := c.Send(&Message{Text: strings.Repeat("x", maxRawSMTPMessage+1)})
	if !errors.Is(err, errSMTPMessageTooLarge) {
		t.Fatalf("oversized message returned %v", err)
	}
}
func TestSMTPLimitedReaderDoesNotTruncateSilently(t *testing.T) {
	var budget int64 = 3
	r := smtpLimitedReader{strings.NewReader("four"), &budget}
	b, err := io.ReadAll(r)
	if string(b) != "fou" || !errors.Is(err, errSMTPMessageTooLarge) {
		t.Fatalf("read %q, %v", b, err)
	}
}
