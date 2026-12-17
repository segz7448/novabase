package mailer

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"net"
	"net/mail"
	"net/smtp"
	"net/textproto"
	"strconv"
	"strings"
	"time"

	"github.com/domodwyer/mailyak/v3"
	"github.com/segz7448/novabase/tools/hook"
	"github.com/segz7448/novabase/tools/security"
)

var _ Mailer = (*SMTPClient)(nil)

const (
	SMTPAuthPlain = "PLAIN"
	SMTPAuthLogin = "LOGIN"
)

// SMTPClient defines a SMTP mail client structure that implements
// `mailer.Mailer` interface.
type SMTPClient struct {
	onSend *hook.Hook[*SendEvent]

	DialContext func(context.Context, string, string) (net.Conn, error)
	// OnReachability reports whether the SMTP greeting was successfully read.
	OnReachability func(bool)

	TLS      bool
	Port     int
	Host     string
	Username string
	Password string

	// SMTP auth method to use
	// (if not explicitly set, defaults to "PLAIN")
	AuthMethod string

	// LocalName is optional domain name used for the EHLO/HELO exchange
	// (if not explicitly set, defaults to "localhost").
	//
	// This is required only by some SMTP servers, such as Gmail SMTP-relay.
	LocalName string
}

// OnSend implements [mailer.SendInterceptor] interface.
func (c *SMTPClient) OnSend() *hook.Hook[*SendEvent] {
	if c.onSend == nil {
		c.onSend = &hook.Hook[*SendEvent]{}
	}
	return c.onSend
}

// Send implements [mailer.Mailer] interface.
func (c *SMTPClient) Send(m *Message) error {
	if c.onSend != nil {
		return c.onSend.Trigger(&SendEvent{Message: m}, func(e *SendEvent) error {
			return c.send(e.Message)
		})
	}

	return c.send(m)
}

// MIME is built before opening SMTP so a render error cannot leave the
// delivery state ambiguous. Cap raw inputs so attachments cannot grow it
// without bound (base64 and MIME framing add overhead).
const maxRawSMTPMessage = 32 << 20

var errSMTPMessageTooLarge = &DeliveryError{Kind: "message_too_large"}

type smtpLimitedReader struct {
	r         io.Reader
	remaining *int64
}

func (r smtpLimitedReader) Read(p []byte) (int, error) {
	if *r.remaining <= 0 {
		var probe [1]byte
		n, err := r.r.Read(probe[:])
		if n > 0 {
			return 0, errSMTPMessageTooLarge
		}
		return 0, err
	}
	n, err := r.r.Read(p[:min(int64(len(p)), *r.remaining)])
	*r.remaining -= int64(n)
	return n, err
}

func (c *SMTPClient) send(m *Message) error {
	remaining := int64(maxRawSMTPMessage)
	charge := func(text string) { remaining -= int64(len(text)) }
	for _, field := range []string{m.From.Name, m.From.Address, m.Subject, m.HTML, m.Text} {
		charge(field)
	}
	for _, list := range [][]mail.Address{m.To, m.Cc, m.Bcc} {
		for _, address := range list {
			charge(address.Name)
			charge(address.Address)
		}
	}
	for name, value := range m.Headers {
		charge(name)
		charge(value)
	}
	for name := range m.Attachments {
		charge(name)
	}
	for name := range m.InlineAttachments {
		charge(name)
	}
	if remaining < 0 {
		return errSMTPMessageTooLarge
	}
	var smtpAuth smtp.Auth
	if c.Username != "" || c.Password != "" {
		switch c.AuthMethod {
		case SMTPAuthLogin:
			smtpAuth = &smtpLoginAuth{c.Username, c.Password}
		default:
			smtpAuth = smtp.PlainAuth("", c.Username, c.Password, c.Host)
		}
	}

	hostWithPort := net.JoinHostPort(c.Host, strconv.Itoa(c.Port))

	// Use mailyak for MIME only. Connection setup is owned here so configured
	// DNS, timeouts and the original host for SNI/certificate checks all apply.
	yak := mailyak.New(hostWithPort, smtpAuth)

	if c.LocalName != "" {
		yak.LocalName(c.LocalName)
	}

	if m.From.Name != "" {
		yak.FromName(m.From.Name)
	}
	yak.From(m.From.Address)
	yak.Subject(m.Subject)
	yak.HTML().Set(m.HTML)

	if m.Text == "" {
		// try to generate a plain text version of the HTML
		if plain, err := html2Text(m.HTML); err == nil {
			yak.Plain().Set(plain)
		}
	} else {
		yak.Plain().Set(m.Text)
	}

	if len(m.To) > 0 {
		yak.To(addressesToStrings(m.To, true)...)
	}

	if len(m.Bcc) > 0 {
		yak.Bcc(addressesToStrings(m.Bcc, true)...)
	}

	if len(m.Cc) > 0 {
		yak.Cc(addressesToStrings(m.Cc, true)...)
	}

	// add regular attachements (if any)
	for name, data := range m.Attachments {
		r, mime, err := detectReaderMimeType(smtpLimitedReader{data, &remaining})
		if err != nil {
			if errors.Is(err, errSMTPMessageTooLarge) {
				return errSMTPMessageTooLarge
			}
			return smtpFailure("message", err, false)
		}
		yak.AttachWithMimeType(name, r, mime)
	}

	// add inline attachments (if any)
	for name, data := range m.InlineAttachments {
		r, mime, err := detectReaderMimeType(smtpLimitedReader{data, &remaining})
		if err != nil {
			if errors.Is(err, errSMTPMessageTooLarge) {
				return errSMTPMessageTooLarge
			}
			return smtpFailure("message", err, false)
		}
		yak.AttachInlineWithMimeType(name, r, mime)
	}

	// add custom headers (if any)
	var hasMessageIdHeader bool
	for k, v := range m.Headers {
		if !hasMessageIdHeader && strings.EqualFold(k, "Message-ID") {
			hasMessageIdHeader = true
		}
		yak.AddHeader(k, v)
	}

	// add a default message id if missing
	if !hasMessageIdHeader {
		fromParts := strings.Split(m.From.Address, "@")
		if len(fromParts) == 2 {
			yak.AddHeader("Message-ID", fmt.Sprintf("<%s@%s>",
				security.PseudorandomString(15),
				fromParts[1],
			))
		}
	}

	mimeData, err := yak.MimeBuf()
	if err != nil {
		if errors.Is(err, errSMTPMessageTooLarge) {
			return errSMTPMessageTooLarge
		}
		return smtpFailure("message", err, false)
	}
	return c.deliver(hostWithPort, m, smtpAuth, mimeData.Bytes())
}

// DeliveryError exposes a safe category rather than remote server replies,
// which may contain addresses, credentials or other sensitive inputs.
type DeliveryError struct {
	Kind      string
	Temporary bool
}

func (e *DeliveryError) Error() string { return "SMTP delivery failed: " + e.Kind }

func smtpFailure(stage string, err error, retry bool) error {
	var de *net.DNSError
	var te *textproto.Error
	var ce *tls.CertificateVerificationError
	var xe x509.HostnameError
	if errors.As(err, &de) {
		return &DeliveryError{Kind: "dns", Temporary: !de.IsNotFound}
	}
	if errors.As(err, &te) {
		return &DeliveryError{Kind: stage, Temporary: te.Code >= 400 && te.Code < 500}
	}
	if errors.As(err, &ce) || errors.As(err, &xe) {
		return &DeliveryError{Kind: "tls_certificate"}
	}
	return &DeliveryError{Kind: stage, Temporary: retry}
}

func (c *SMTPClient) deliver(address string, m *Message, auth smtp.Auth, data []byte) error {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	deadline, _ := ctx.Deadline()
	dial := c.DialContext
	if dial == nil {
		dial = (&net.Dialer{}).DialContext
	}
	conn, err := dial(ctx, "tcp", address)
	if err != nil {
		if c.OnReachability != nil {
			c.OnReachability(false)
		}
		return smtpFailure("connect", err, true)
	}
	defer conn.Close()
	if err = conn.SetDeadline(deadline); err != nil {
		return smtpFailure("connect", err, true)
	}
	tlsCfg := &tls.Config{ServerName: c.Host, MinVersion: tls.VersionTLS12}
	if c.TLS {
		secure := tls.Client(conn, tlsCfg)
		if err = secure.HandshakeContext(ctx); err != nil {
			if c.OnReachability != nil {
				c.OnReachability(false)
			}
			return smtpFailure("tls", err, false)
		}
		conn = secure
	}
	client, err := smtp.NewClient(conn, c.Host)
	if c.OnReachability != nil {
		c.OnReachability(err == nil)
	}
	if err != nil {
		return smtpFailure("greeting", err, true)
	}
	defer client.Close()
	if c.LocalName != "" {
		if err = client.Hello(c.LocalName); err != nil {
			return smtpFailure("greeting", err, true)
		}
	}
	if !c.TLS {
		if upgrade, _ := client.Extension("STARTTLS"); upgrade {
			if err = client.StartTLS(tlsCfg); err != nil {
				return smtpFailure("tls", err, false)
			}
		}
	}
	if auth != nil {
		if err = client.Auth(auth); err != nil {
			return smtpFailure("auth", err, false)
		}
	}
	if err = client.Mail(m.From.Address); err != nil {
		return smtpFailure("sender", err, true)
	}
	for _, list := range [][]mail.Address{m.To, m.Cc, m.Bcc} {
		for _, address := range list {
			if err = client.Rcpt(address.Address); err != nil {
				return smtpFailure("recipient", err, true)
			}
		}
	}
	writer, err := client.Data()
	if err != nil {
		return smtpFailure("data", err, true)
	}
	if _, err = writer.Write(data); err != nil {
		return smtpFailure("data_unknown", err, false)
	}
	if err = writer.Close(); err != nil {
		return smtpFailure("data_unknown", err, false)
	}
	// A final 250 was received; QUIT cannot invalidate the delivery.
	_ = conn.SetDeadline(time.Now().Add(150 * time.Millisecond))
	_ = client.Quit()
	return nil
}

// -------------------------------------------------------------------
// AUTH LOGIN
// -------------------------------------------------------------------

var _ smtp.Auth = (*smtpLoginAuth)(nil)

// smtpLoginAuth defines an AUTH that implements the LOGIN authentication mechanism.
//
// AUTH LOGIN is obsolete[1] but some mail services like outlook requires it [2].
//
// NB!
// It will only send the credentials if the connection is using TLS or is connected to localhost.
// Otherwise authentication will fail with an error, without sending the credentials.
//
// [1]: https://github.com/golang/go/issues/40817
// [2]: https://support.microsoft.com/en-us/office/outlook-com-no-longer-supports-auth-plain-authentication-07f7d5e9-1697-465f-84d2-4513d4ff0145?ui=en-us&rs=en-us&ad=us
type smtpLoginAuth struct {
	username, password string
}

// Start initializes an authentication with the server.
//
// It is part of the [smtp.Auth] interface.
func (a *smtpLoginAuth) Start(server *smtp.ServerInfo) (string, []byte, error) {
	// Must have TLS, or else localhost server.
	// Note: If TLS is not true, then we can't trust ANYTHING in ServerInfo.
	// In particular, it doesn't matter if the server advertises LOGIN auth.
	// That might just be the attacker saying
	// "it's ok, you can trust me with your password."
	if !server.TLS && !isLocalhost(server.Name) {
		return "", nil, errors.New("unencrypted connection")
	}

	return "LOGIN", nil, nil
}

// Next "continues" the auth process by feeding the server with the requested data.
//
// It is part of the [smtp.Auth] interface.
func (a *smtpLoginAuth) Next(fromServer []byte, more bool) ([]byte, error) {
	if more {
		switch strings.ToLower(string(fromServer)) {
		case "username:":
			return []byte(a.username), nil
		case "password:":
			return []byte(a.password), nil
		}
	}

	return nil, nil
}

func isLocalhost(name string) bool {
	return name == "localhost" || name == "127.0.0.1" || name == "::1"
}
