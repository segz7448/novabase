package connectors

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/sha512"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"hash"
	"io"
	"math/big"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

func (p *service) queryPayment(ctx context.Context, endpoint, key string, out any) error {
	req, err := http.NewRequestWithContext(ctx, "GET", endpoint, nil)
	if err != nil {
		return errProvider
	}
	req.Header = bearer(key)
	req.Header.Set("Accept", "application/json")
	return p.paymentResponse(req, out)
}

func (p *service) paymentResponse(req *http.Request, out any) error {
	res, err := p.client.Do(req)
	if err != nil {
		return errProvider
	}
	defer res.Body.Close()
	if res.StatusCode < 200 || res.StatusCode >= 300 || json.NewDecoder(io.LimitReader(res.Body, 256<<10)).Decode(out) != nil {
		return errProvider
	}
	return nil
}

type stripeSession struct {
	ID            string `json:"id"`
	URL           string `json:"url"`
	Ref           string `json:"client_reference_id"`
	Amount        int64  `json:"amount_total"`
	Currency      string `json:"currency"`
	Status        string `json:"status"`
	PaymentStatus string `json:"payment_status"`
	Live          *bool  `json:"livemode"`
}

func (p *service) createHosted(ctx context.Context, c paymentConfig, r Payment, i PaymentInput) (string, string, error) {
	switch r.Provider {
	case "stripe":
		form := url.Values{"mode": {"payment"}, "client_reference_id": {r.Reference}, "customer_email": {i.Email}, "success_url": {c.ReturnURL}, "cancel_url": {c.ReturnURL}, "line_items[0][price_data][currency]": {strings.ToLower(i.Currency)}, "line_items[0][price_data][unit_amount]": {strconv.FormatInt(i.AmountMinor, 10)}, "line_items[0][price_data][product_data][name]": {i.Title}, "line_items[0][quantity]": {"1"}}
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, "https://api.stripe.com/v1/checkout/sessions", strings.NewReader(form.Encode()))
		if err != nil {
			return "", "", errProvider
		}
		req.Header = bearer(c.Key)
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("Idempotency-Key", r.Reference)
		var out stripeSession
		if err := p.paymentResponse(req, &out); err != nil || !providerID.MatchString(out.ID) || !strings.HasPrefix(out.ID, "cs_") || out.Ref != r.Reference || out.Live == nil || *out.Live == r.Sandbox {
			return "", "", errProvider
		}
		return out.URL, out.ID, nil
	case "paystack":
		body := map[string]any{"email": i.Email, "amount": strconv.FormatInt(i.AmountMinor, 10), "currency": i.Currency, "reference": r.Reference, "callback_url": c.ReturnURL}
		var out struct {
			Status bool `json:"status"`
			Data   struct {
				URL       string `json:"authorization_url"`
				Reference string `json:"reference"`
			} `json:"data"`
		}
		if err := p.postJSON(ctx, "https://api.paystack.co/transaction/initialize", body, bearer(c.Key), &out); err != nil || !out.Status || out.Data.Reference != r.Reference {
			return "", "", errProvider
		}
		return out.Data.URL, "", nil
	case "flutterwave":
		body := map[string]any{"tx_ref": r.Reference, "amount": json.Number(flutterAmount(i.AmountMinor, i.Currency)), "currency": i.Currency, "redirect_url": c.ReturnURL, "customer": map[string]string{"email": i.Email}, "customizations": map[string]string{"title": i.Title}}
		var out struct {
			Status string `json:"status"`
			Data   struct {
				Link string `json:"link"`
			} `json:"data"`
		}
		if err := p.postJSON(ctx, "https://api.flutterwave.com/v3/payments", body, bearer(c.Key), &out); err != nil || out.Status != "success" {
			return "", "", errProvider
		}
		return out.Data.Link, "", nil
	}
	return "", "", errProvider
}

func (p *service) verifyHosted(ctx context.Context, c paymentConfig, r Payment) (bool, string, error) {
	switch r.Provider {
	case "stripe":
		if !providerID.MatchString(r.ProviderID) || !strings.HasPrefix(r.ProviderID, "cs_") {
			return false, "", errProvider
		}
		var s stripeSession
		if err := p.queryPayment(ctx, "https://api.stripe.com/v1/checkout/sessions/"+r.ProviderID, c.Key, &s); err != nil {
			return false, "", err
		}
		if s.ID != r.ProviderID || s.Ref != r.Reference || s.Amount != r.AmountMinor || !strings.EqualFold(s.Currency, r.Currency) || s.Live == nil || *s.Live == r.Sandbox {
			return false, "", errPaymentMismatch
		}
		return s.Status == "complete" && s.PaymentStatus == "paid", s.ID, nil
	case "paystack":
		var out struct {
			Status bool `json:"status"`
			Data   struct {
				ID        json.Number `json:"id"`
				Status    string      `json:"status"`
				Domain    string      `json:"domain"`
				Reference string      `json:"reference"`
				Currency  string      `json:"currency"`
				Amount    int64       `json:"amount"`
			} `json:"data"`
		}
		if err := p.queryPayment(ctx, "https://api.paystack.co/transaction/verify/"+r.Reference, c.Key, &out); err != nil {
			return false, "", err
		}
		d := out.Data
		if !out.Status || d.Reference != r.Reference || !strings.EqualFold(d.Currency, r.Currency) || d.Amount != r.AmountMinor || (r.Sandbox && d.Domain != "test") || (!r.Sandbox && d.Domain != "live") {
			return false, "", errPaymentMismatch
		}
		return d.Status == "success" && d.ID != "", d.ID.String(), nil
	case "flutterwave":
		var out struct {
			Status string `json:"status"`
			Data   struct {
				ID        json.Number `json:"id"`
				Status    string      `json:"status"`
				Reference string      `json:"tx_ref"`
				Currency  string      `json:"currency"`
				Amount    json.Number `json:"amount"`
			} `json:"data"`
		}
		if err := p.queryPayment(ctx, "https://api.flutterwave.com/v3/transactions/verify_by_reference?tx_ref="+url.QueryEscape(r.Reference), c.Key, &out); err != nil {
			return false, "", err
		}
		d := out.Data
		parsed, ok := new(big.Rat).SetString(d.Amount.String())
		scale, ok2 := flutterScale(r.Currency)
		if out.Status != "success" || d.Reference != r.Reference || !strings.EqualFold(d.Currency, r.Currency) || !ok || !ok2 || parsed.Cmp(big.NewRat(r.AmountMinor, scale)) != 0 {
			return false, "", errPaymentMismatch
		}
		return d.Status == "successful" && d.ID != "", d.ID.String(), nil
	}
	return false, "", errProvider
}

func paymentEvent(id string, raw []byte) (string, bool) {
	var event struct {
		Type  string `json:"type"`
		Event string `json:"event"`
		Data  struct {
			Reference string `json:"reference"`
			TxRef     string `json:"tx_ref"`
			Object    struct {
				Ref string `json:"client_reference_id"`
			} `json:"object"`
		} `json:"data"`
	}
	if json.Unmarshal(raw, &event) != nil {
		return "", false
	}
	switch id {
	case "stripe":
		if event.Type == "checkout.session.completed" || event.Type == "checkout.session.async_payment_succeeded" {
			return event.Data.Object.Ref, paymentRef.MatchString(event.Data.Object.Ref)
		}
	case "paystack":
		if event.Event == "charge.success" {
			return event.Data.Reference, paymentRef.MatchString(event.Data.Reference)
		}
	case "flutterwave":
		if event.Event == "charge.completed" {
			return event.Data.TxRef, paymentRef.MatchString(event.Data.TxRef)
		}
	}
	return "", false
}

func validPaymentSignature(id string, c paymentConfig, h http.Header, raw []byte, now time.Time) bool {
	switch id {
	case "stripe":
		return timestampSignature(sha256.New, c.Webhook, h.Get("Stripe-Signature"), raw, now, false)
	case "paystack":
		// Paystack says to keep verifying x-paystack-signature until events
		// carry Paystack-Signature (no active signing secret for that mode).
		if c.Webhook != "" && h.Get("Paystack-Signature") != "" {
			return timestampSignature(sha512.New, c.Webhook, h.Get("Paystack-Signature"), raw, now, true)
		}
		return matchesMAC(sha512.New, c.Key, raw, h.Get("X-Paystack-Signature"))
	case "flutterwave":
		return c.Webhook != "" && subtle.ConstantTimeCompare([]byte(c.Webhook), []byte(h.Get("Verif-Hash"))) == 1
	}
	return false
}

func timestampSignature(f func() hash.Hash, key, header string, raw []byte, now time.Time, paystack bool) bool {
	if key == "" || len(header) == 0 || len(header) > 4096 {
		return false
	}
	var ts string
	var sigs []string
	for _, part := range strings.Split(header, ",") {
		k, v, ok := strings.Cut(strings.TrimSpace(part), "=")
		if !ok {
			continue
		}
		if k == "t" {
			if ts != "" {
				return false
			}
			ts = v
		}
		if k == "v1" {
			if paystack {
				kid, signature, ok := strings.Cut(v, ":")
				if !ok || !strings.HasPrefix(kid, "whk_") {
					continue
				}
				v = signature
			}
			sigs = append(sigs, v)
		}
	}
	t, err := strconv.ParseInt(ts, 10, 64)
	if err != nil || t < now.Unix()-300 || t > now.Unix()+300 {
		return false
	}
	payload := append([]byte(ts+"."), raw...)
	for _, s := range sigs {
		if matchesMAC(f, key, payload, s) {
			return true
		}
	}
	return false
}

func matchesMAC(f func() hash.Hash, key string, data []byte, signature string) bool {
	mac := hmac.New(f, []byte(key))
	if key == "" || len(signature) != mac.Size()*2 {
		return false
	}
	given, err := hex.DecodeString(signature)
	if err != nil {
		return false
	}
	_, _ = mac.Write(data)
	return hmac.Equal(given, mac.Sum(nil))
}
