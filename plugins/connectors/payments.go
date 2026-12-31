package connectors

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/mail"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/pocketbase/dbx"
	"github.com/segz7448/novabase/apis"
	"github.com/segz7448/novabase/core"
	"github.com/segz7448/novabase/tools/router"
	"github.com/segz7448/novabase/tools/security"
)

var paymentProviders = []string{"stripe", "paystack", "flutterwave"}
var currencyCode = regexp.MustCompile(`^[A-Z]{3}$`)
var paymentRef = regexp.MustCompile(`^nb[0-9A-Za-z]{32}$`)
var providerID = regexp.MustCompile(`^[A-Za-z0-9_-]{1,180}$`)
var errPaymentInput = errors.New("invalid checkout details")
var errPaymentMismatch = errors.New("provider transaction does not match this checkout")

type paymentConfig struct {
	Key       string `json:"key"`
	Webhook   string `json:"webhookSecret"`
	ReturnURL string `json:"returnUrl"`
}

func (c *paymentConfig) valid(id string) bool {
	c.Key = strings.TrimSpace(c.Key)
	c.Webhook = strings.TrimSpace(c.Webhook)
	c.ReturnURL = strings.TrimSpace(c.ReturnURL)
	if !secureURL(c.ReturnURL) || len(c.ReturnURL) > 2048 || len(c.Key) > 256 || len(c.Webhook) > 256 || strings.ContainsAny(c.Key+c.Webhook, "\r\n\x00") {
		return false
	}
	switch id {
	case "stripe":
		return (strings.HasPrefix(c.Key, "sk_test_") || strings.HasPrefix(c.Key, "sk_live_") || strings.HasPrefix(c.Key, "rk_test_") || strings.HasPrefix(c.Key, "rk_live_")) && strings.HasPrefix(c.Webhook, "whsec_")
	case "paystack":
		return (strings.HasPrefix(c.Key, "sk_test_") || strings.HasPrefix(c.Key, "sk_live_")) && (c.Webhook == "" || strings.HasPrefix(c.Webhook, "whsec_"))
	case "flutterwave":
		return (strings.HasPrefix(c.Key, "FLWSECK-") || strings.HasPrefix(c.Key, "FLWSECK_TEST-")) && len(c.Webhook) >= 16
	}
	return false
}

func paymentMode(c paymentConfig) string {
	if c.sandbox() {
		return "test"
	}
	return "live"
}

func (c paymentConfig) sandbox() bool {
	return strings.HasPrefix(c.Key, "sk_test_") || strings.HasPrefix(c.Key, "rk_test_") || strings.HasPrefix(c.Key, "FLWSECK_TEST-")
}

func secureURL(raw string) bool {
	u, err := url.Parse(raw)
	return err == nil && u.Scheme == "https" && u.Hostname() != "" && u.User == nil && u.Fragment == "" && !strings.ContainsAny(raw, "\\\r\n\t")
}

type OrderBinding struct {
	Collection    string `json:"collection"`
	Record        string `json:"record"`
	AmountField   string `json:"amountField"`
	CurrencyField string `json:"currencyField"`
	PaidField     string `json:"paidField"`
}

type PaymentInput struct {
	Order       *OrderBinding `json:"order,omitempty"`
	Mode        string        `json:"mode,omitempty"`
	Email       string        `json:"email"`
	Title       string        `json:"title"`
	AmountMinor int64         `json:"amountMinor"`
	Currency    string        `json:"currency"`
	OrderRef    string        `json:"orderRef"` // opaque application order identifier, not a payment credential
}

type Payment struct {
	Reference   string `db:"ref" json:"reference"`
	Provider    string `db:"provider" json:"provider"`
	State       string `db:"state" json:"state"`
	AmountMinor int64  `db:"amount" json:"amountMinor"`
	Currency    string `db:"currency" json:"currency"`
	OrderRef    string `db:"order_ref" json:"orderRef"`
	Sandbox     bool   `db:"sandbox" json:"sandbox"`
	ProviderID  string `db:"provider_id" json:"-"`
	CheckoutURL string `db:"checkout_url" json:"checkoutUrl,omitempty"`
	Binding     string `db:"order_binding" json:"-"`
	OrderResult string `db:"order_result" json:"orderResult,omitempty"`
}

const paymentSelect = `SELECT ref,provider,state,amount,currency,order_ref,sandbox,provider_id,checkout_url,order_binding,order_result FROM _nb_connector_payments`

func initPayments(app core.App) error {
	_, err := app.DB().NewQuery(`CREATE TABLE IF NOT EXISTS _nb_connector_payments (
  ref TEXT NOT NULL PRIMARY KEY,provider TEXT NOT NULL,state TEXT NOT NULL,amount INTEGER NOT NULL,
  currency TEXT NOT NULL,order_ref TEXT NOT NULL,sandbox INTEGER NOT NULL,provider_id TEXT NOT NULL DEFAULT '',
  checkout_url TEXT NOT NULL DEFAULT '', created_at TEXT NOT NULL DEFAULT CURRENT_TIMESTAMP,
  paid_at TEXT NOT NULL DEFAULT '', order_binding TEXT NOT NULL DEFAULT '', order_result TEXT NOT NULL DEFAULT ''
 ) WITHOUT ROWID;
 CREATE UNIQUE INDEX IF NOT EXISTS _nb_connect_payment_order ON _nb_connector_payments (sandbox,order_ref);`).Execute()
	return err
}

// FindPayment reads a connector's record by its NovaBase reference. This is a
// trusted Go API; do not expose a ledger row to untrusted callers without your
// app's authorization check on the linked order.
func FindPayment(app core.App, ref string) (Payment, error) {
	var payment Payment
	if !paymentRef.MatchString(ref) {
		return payment, errPaymentInput
	}
	if p, ok := app.Store().Get(storeKey).(*service); !ok || !p.initialized.Load() {
		return payment, errNotConfigured
	}
	err := app.ConcurrentDB().NewQuery(paymentSelect + ` WHERE ref={:ref}`).Bind(dbx.Params{"ref": ref}).One(&payment)
	if errors.Is(err, sql.ErrNoRows) {
		return payment, errNotConfigured
	}
	return payment, err
}

func (in *PaymentInput) valid(id string) bool {
	in.Email = strings.TrimSpace(in.Email)
	in.Title = strings.TrimSpace(in.Title)
	in.OrderRef = strings.TrimSpace(in.OrderRef)
	in.Currency = strings.ToUpper(strings.TrimSpace(in.Currency))
	a, err := mail.ParseAddress(in.Email)
	if err != nil || a.Address != in.Email || len(in.Email) > 254 || in.Title == "" || len(in.Title) > 200 || in.AmountMinor < 1 || in.AmountMinor > 999999999 || !currencyCode.MatchString(in.Currency) || in.OrderRef == "" && in.Order == nil || len(in.OrderRef) > 128 {
		return false
	}
	if id == "flutterwave" {
		_, ok := flutterScale(in.Currency)
		return ok
	}
	return true
}

// CreatePayment starts a hosted checkout from trusted server code. Prices must
// come from the application's order records, not from an untrusted HTTP body.
func CreatePayment(ctx context.Context, app core.App, id string, in PaymentInput) (Payment, error) {
	var out Payment
	if app.TxInfo() != nil || !slices.Contains(paymentProviders, id) || !in.valid(id) {
		return out, errPaymentInput
	}
	p, ok := app.Store().Get(storeKey).(*service)
	if !ok || !p.initialized.Load() {
		return out, errNotConfigured
	}
	var cfg paymentConfig
	if err := p.vault.read(app, id, &cfg); err != nil {
		return out, err
	}
	if !cfg.valid(id) || in.Mode != "" && in.Mode != paymentMode(cfg) {
		return out, errProvider
	}
	out = Payment{Reference: "nb" + security.RandomString(32), Provider: id, State: "creating", AmountMinor: in.AmountMinor, Currency: in.Currency, OrderRef: in.OrderRef, Sandbox: cfg.sandbox()}
	// A single in-flight or payable checkout per order+mode, across providers. Don't
	// silently start another charge after an ambiguous timeout. The provider's
	// own admin console may be needed to resolve an ambiguous creation.
	err := app.RunInTransaction(func(tx core.App) error {
		if in.Order != nil {
			binding := *in.Order
			rec, err := boundOrder(tx, binding, out.AmountMinor, out.Currency)
			if err != nil || rec.GetBool(binding.PaidField) {
				return errPaymentInput
			}
			binding.Collection = rec.Collection().Id
			out.OrderRef = binding.Collection + ":" + rec.Id
			raw, err := json.Marshal(binding)
			if err != nil {
				return err
			}
			out.Binding = string(raw)
		}
		var n int
		if err := tx.DB().NewQuery(`SELECT count(*) FROM _nb_connector_payments WHERE sandbox={:s} AND order_ref={:r}`).Bind(dbx.Params{"r": out.OrderRef, "s": out.Sandbox}).Row(&n); err != nil {
			return err
		}
		if n != 0 {
			return errPaymentInput
		}
		_, err := tx.DB().Insert("_nb_connector_payments", dbx.Params{"ref": out.Reference, "provider": id, "state": out.State, "amount": out.AmountMinor, "currency": out.Currency, "order_ref": out.OrderRef, "sandbox": out.Sandbox, "order_binding": out.Binding}).Execute()
		return err
	})
	if err != nil {
		return Payment{}, err
	}
	var checkout, native string
	checkout, native, err = p.createHosted(ctx, cfg, out, in)
	if err != nil {
		return out, err
	} // retains identifier for manual reconciliation
	if !allowedCheckout(id, checkout) {
		return out, errProvider
	}
	if _, err := app.DB().Update("_nb_connector_payments", dbx.Params{"state": "pending", "checkout_url": checkout, "provider_id": native}, dbx.HashExp{"ref": out.Reference, "state": "creating"}).Execute(); err != nil {
		return out, err
	}
	return FindPayment(app, out.Reference)
}

func allowedCheckout(id, raw string) bool {
	if !secureURL(raw) || len(raw) > 4096 {
		return false
	}
	u, _ := url.Parse(raw)
	switch id {
	case "stripe":
		return u.Host == "checkout.stripe.com"
	case "paystack":
		return u.Host == "checkout.paystack.com"
	case "flutterwave":
		return u.Host == "checkout.flutterwave.com"
	}
	return false
}

func (p *service) bindPayments(g *router.RouterGroup[*core.RequestEvent], e *core.ServeEvent) {
	for _, id := range paymentProviders {
		g.PUT("/"+id, func(e *core.RequestEvent) error {
			var c paymentConfig
			if err := e.BindBody(&c); err != nil || !c.valid(id) {
				return e.BadRequestError("Enter the provider key, signing secret where required, and a fixed HTTPS return URL.", nil)
			}
			if err := p.vault.save(e.App, id, c); err != nil {
				return connectorError(e, err)
			}
			connectorAudit(e, "update", id)
			return e.NoContent(http.StatusNoContent)
		})
		g.DELETE("/"+id, remove(id))
		g.GET("/"+id+"/status", func(e *core.RequestEvent) error {
			var cfg paymentConfig
			if err := p.vault.read(e.App, id, &cfg); err != nil {
				return connectorError(e, err)
			}
			if !cfg.valid(id) {
				return connectorError(e, errProvider)
			}
			return e.JSON(200, map[string]any{"mode": paymentMode(cfg), "webhookPath": route + "/" + id + "/webhook"})
		})
		g.POST("/"+id+"/checkout", func(e *core.RequestEvent) error {
			var in PaymentInput
			if err := e.BindBody(&in); err != nil {
				return e.BadRequestError("Invalid checkout details.", nil)
			}
			checkout, err := CreatePayment(e.Request.Context(), e.App, id, in)
			if errors.Is(err, errPaymentInput) {
				return e.BadRequestError("Invalid checkout details or this order already has a checkout in this mode.", nil)
			}
			if err != nil && checkout.Reference != "" {
				return e.JSON(502, map[string]any{"status": 502, "message": "Provider did not confirm checkout. Check the ledger and provider before retrying.", "reference": checkout.Reference})
			}
			if err != nil {
				return connectorError(e, err)
			}
			return e.JSON(http.StatusCreated, checkout)
		})
		e.Router.POST(route+"/"+id+"/webhook", func(e *core.RequestEvent) error { return p.webhook(e, id) }).Bind(apis.BodyLimit(256<<10), apis.SkipSuccessActivityLog())
	}
	g.GET("/payments", func(e *core.RequestEvent) error {
		payments := []Payment{}
		err := e.App.ConcurrentDB().NewQuery(paymentSelect + ` ORDER BY created_at DESC, ref DESC LIMIT 50`).All(&payments)
		if err != nil {
			return connectorError(e, err)
		}
		return e.JSON(200, map[string]any{"payments": payments})
	})
	g.POST("/payments/{ref}/verify", func(e *core.RequestEvent) error {
		payment, err := p.verifyPayment(e.Request.Context(), e.App, e.Request.PathValue("ref"), "")
		if errors.Is(err, errPaymentInput) || errors.Is(err, errPaymentMismatch) {
			return e.BadRequestError("The checkout reference or provider transaction does not match.", nil)
		}
		if err != nil {
			return connectorError(e, err)
		}
		return e.JSON(200, payment)
	})
}

func (p *service) verifyPayment(ctx context.Context, app core.App, ref, provider string) (Payment, error) {
	r, err := FindPayment(app, ref)
	if err != nil {
		return r, err
	}
	if provider != "" && r.Provider != provider {
		return r, errPaymentMismatch
	}
	if r.State == "paid" {
		return r, nil
	}
	var cfg paymentConfig
	if err := p.vault.read(app, r.Provider, &cfg); err != nil {
		return r, err
	}
	if !cfg.valid(r.Provider) || cfg.sandbox() != r.Sandbox {
		return r, errPaymentMismatch
	}
	paid, native, err := p.verifyHosted(ctx, cfg, r)
	if err != nil || !paid {
		return r, err
	}
	err = app.RunInTransaction(func(tx core.App) error {
		current, err := FindPayment(tx, r.Reference)
		if err != nil {
			return err
		}
		if current.State == "paid" {
			return nil
		}
		orderResult := ""
		if current.Binding != "" {
			if current.Sandbox {
				orderResult = "sandbox_no_change"
			} else {
				orderResult = "review_order"
				var binding OrderBinding
				if json.Unmarshal([]byte(current.Binding), &binding) == nil {
					record, keyErr := boundOrder(tx, binding, current.AmountMinor, current.Currency)
					if keyErr == nil {
						record.Set(binding.PaidField, true)
						if err := tx.Save(record); err != nil {
							return err
						}
						orderResult = "marked_paid"
					}
				}
			}
		}
		_, err = tx.DB().NewQuery(`UPDATE _nb_connector_payments SET state='paid',provider_id={:native},checkout_url='',paid_at=CURRENT_TIMESTAMP,order_result={:outcome} WHERE ref={:ref} AND state IN ('creating','pending')`).Bind(dbx.Params{"native": native, "ref": r.Reference, "outcome": orderResult}).Execute()
		return err
	})
	if err != nil {
		return r, err
	}
	return FindPayment(app, r.Reference)
}

func (p *service) webhook(e *core.RequestEvent, id string) error {
	var cfg paymentConfig
	if !p.initialized.Load() {
		return e.NotFoundError("Webhook is not configured.", nil)
	}
	if err := p.vault.read(e.App, id, &cfg); err != nil || !cfg.valid(id) {
		return e.NotFoundError("Webhook is not configured.", nil)
	}
	raw, err := io.ReadAll(io.LimitReader(e.Request.Body, (256<<10)+1))
	if err != nil || len(raw) > 256<<10 {
		return e.BadRequestError("Invalid webhook body.", nil)
	}
	if !validPaymentSignature(id, cfg, e.Request.Header, raw, time.Now()) {
		return e.UnauthorizedError("Invalid webhook signature.", nil)
	}
	ref, ok := paymentEvent(id, raw)
	if !ok {
		return e.NoContent(200)
	}
	_, err = p.verifyPayment(e.Request.Context(), e.App, ref, id)
	if errors.Is(err, errNotConfigured) || errors.Is(err, errPaymentMismatch) || errors.Is(err, errPaymentInput) {
		return e.NoContent(200)
	}
	if err != nil {
		return connectorError(e, err)
	}
	return e.NoContent(200)
}

func flutterScale(currency string) (int64, bool) {
	switch currency {
	case "NGN", "GHS", "KES", "TZS", "RWF", "ZAR", "ZMW", "USD", "EUR", "GBP":
		if currency == "RWF" {
			return 1, true
		}
		return 100, true
	case "UGX", "XOF", "XAF":
		return 1, true
	}
	return 0, false
}

func flutterAmount(minor int64, currency string) string {
	scale, _ := flutterScale(currency)
	if scale == 1 {
		return fmt.Sprintf("%d", minor)
	}
	return fmt.Sprintf("%d.%02d", minor/100, minor%100)
}

func boundOrder(app core.App, b OrderBinding, amount int64, currency string) (*core.Record, error) {
	col, err := app.FindCachedCollectionByNameOrId(b.Collection)
	if err != nil || col.System || col.IsAuth() || col.Type != core.CollectionTypeBase {
		return nil, errPaymentInput
	}
	number, ok := col.Fields.GetByName(b.AmountField).(*core.NumberField)
	if !ok || !number.OnlyInt {
		return nil, errPaymentInput
	}
	if _, ok := col.Fields.GetByName(b.CurrencyField).(*core.TextField); !ok {
		return nil, errPaymentInput
	}
	if _, ok := col.Fields.GetByName(b.PaidField).(*core.BoolField); !ok {
		return nil, errPaymentInput
	}
	rec, err := app.FindRecordById(col, b.Record)
	if err != nil || rec.GetFloat(b.AmountField) != float64(amount) || !strings.EqualFold(rec.GetString(b.CurrencyField), currency) {
		return nil, errPaymentInput
	}
	return rec, nil
}
