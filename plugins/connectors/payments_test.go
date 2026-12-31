package connectors

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/segz7448/novabase/core"
)

func TestHostedCheckoutVerificationAndOrderBinding(t *testing.T) {
	for _, id := range paymentProviders {
		t.Run(id, func(t *testing.T) {
			var ref string
			verificationCount := 0
			paid := false
			badAmount := false
			key := "sk_live_test_fixture"
			if id == "flutterwave" {
				key = "FLWSECK-production-fixture"
			}
			secret := "whsec_fixture_signing_secret"
			app, h, admin := bootTest(t, strings.Repeat("de", 32), func(r *http.Request) (*http.Response, error) {
				if r.Header.Get("Authorization") != "Bearer "+key {
					t.Fatal("provider key missing")
				}
				if r.Method == "POST" {
					if id == "stripe" {
						if r.URL.String() != "https://api.stripe.com/v1/checkout/sessions" || r.ParseForm() != nil {
							t.Fatal("wrong Stripe endpoint or form")
						}
						ref = r.Form.Get("client_reference_id")
						if r.Header.Get("Idempotency-Key") != ref || r.Form.Get("line_items[0][price_data][unit_amount]") != "1299" {
							t.Fatal("Stripe amount or idempotency key incorrect")
						}
						return response(200, fmt.Sprintf(`{"id":"cs_live_fixture","client_reference_id":%q,"url":"https://checkout.stripe.com/pay/test","livemode":true}`, ref)), nil
					}
					var in map[string]any
					if json.NewDecoder(r.Body).Decode(&in) != nil {
						t.Fatal("provider checkout must receive JSON")
					}
					if id == "paystack" {
						ref = in["reference"].(string)
						if r.URL.String() != "https://api.paystack.co/transaction/initialize" || in["amount"] != "1299" {
							t.Fatal("Paystack requires minor units")
						}
						return response(200, fmt.Sprintf(`{"status":true,"data":{"reference":%q,"authorization_url":"https://checkout.paystack.com/test"}}`, ref)), nil
					}
					ref = in["tx_ref"].(string)
					if r.URL.String() != "https://api.flutterwave.com/v3/payments" || in["amount"] != 12.99 {
						t.Fatal("Flutterwave requires currency units")
					}
					return response(200, `{"status":"success","data":{"link":"https://checkout.flutterwave.com/v3/hosted/pay/test"}}`), nil
				}
				verificationCount++
				amount := 1299
				if badAmount {
					amount++
				}
				status := "pending"
				if paid {
					status = "success"
				}
				if id == "stripe" {
					if r.URL.String() != "https://api.stripe.com/v1/checkout/sessions/cs_live_fixture" {
						t.Fatal("wrong Stripe verify URL")
					}
					if paid {
						status = "paid"
					}
					return response(200, fmt.Sprintf(`{"id":"cs_live_fixture","client_reference_id":%q,"currency":"usd","amount_total":%d,"livemode":true,"status":"complete","payment_status":%q}`, ref, amount, status)), nil
				}
				if id == "paystack" {
					if r.URL.String() != "https://api.paystack.co/transaction/verify/"+ref {
						t.Fatal("wrong Paystack verify URL")
					}
					return response(200, fmt.Sprintf(`{"status":true,"data":{"id":42,"status":%q,"domain":"live","reference":%q,"currency":"USD","amount":%d}}`, status, ref, amount)), nil
				}
				if r.URL.Host != "api.flutterwave.com" || r.URL.Path != "/v3/transactions/verify_by_reference" || r.URL.Query().Get("tx_ref") != ref {
					t.Fatal("wrong Flutterwave verify URL")
				}
				if paid {
					status = "successful"
				}
				return response(200, fmt.Sprintf(`{"status":"success","data":{"id":42,"status":%q,"tx_ref":%q,"currency":"USD","amount":%s}}`, status, ref, flutterAmount(int64(amount), "USD"))), nil
			})
			c := core.NewBaseCollection("payment_orders")
			c.Fields.Add(&core.NumberField{Name: "price", OnlyInt: true}, &core.TextField{Name: "currency"}, &core.BoolField{Name: "paid"})
			if err := app.Save(c); err != nil {
				t.Fatal(err)
			}
			order := core.NewRecord(c)
			order.Set("price", 1299)
			order.Set("currency", "USD")
			if err := app.Save(order); err != nil {
				t.Fatal(err)
			}
			httpTest(t, h, "PUT", "/"+id, admin, fmt.Sprintf(`{"key":%q,"webhookSecret":%q,"returnUrl":"https://example.test/thanks"}`, key, secret), 204)
			binding := &OrderBinding{Collection: c.Id, Record: order.Id, AmountField: "price", CurrencyField: "currency", PaidField: "paid"}
			input := PaymentInput{Email: "customer@example.test", Title: "Order", AmountMinor: 1299, Currency: "USD", Order: binding}
			row, err := CreatePayment(context.Background(), app, id, input)
			if err != nil || row.State != "pending" || row.Reference != ref {
				t.Fatalf("checkout: %+v %v", row, err)
			}
			if _, err := CreatePayment(context.Background(), app, id, input); err == nil {
				t.Fatal("second checkout for same order")
			}
			httpTest(t, h, "POST", "/payments/"+ref+"/verify", admin, "", 200)
			if record, _ := app.FindRecordById(c, order.Id); record.GetBool("paid") {
				t.Fatal("pending checkout marked paid")
			}
			badAmount = true
			paid = true
			httpTest(t, h, "POST", "/payments/"+ref+"/verify", admin, "", 400)
			if record, _ := app.FindRecordById(c, order.Id); record.GetBool("paid") {
				t.Fatal("mismatched amount marked paid")
			}
			badAmount = false
			var payload, header, value string
			now := time.Now().Unix()
			switch id {
			case "stripe":
				payload = fmt.Sprintf(`{"type":"checkout.session.completed","data":{"object":{"client_reference_id":%q}}}`, ref)
				mac := hmac.New(sha256.New, []byte(secret))
				fmt.Fprintf(mac, "%d.%s", now, payload)
				header = "Stripe-Signature"
				value = fmt.Sprintf("t=%d,v1=%x", now, mac.Sum(nil))
			case "paystack":
				payload = fmt.Sprintf(`{"event":"charge.success","data":{"reference":%q}}`, ref)
				mac := hmac.New(sha512.New, []byte(secret))
				fmt.Fprintf(mac, "%d.%s", now, payload)
				header = "Paystack-Signature"
				value = fmt.Sprintf("t=%d,v1=whk_fixture:%x", now, mac.Sum(nil))
			case "flutterwave":
				payload = fmt.Sprintf(`{"event":"charge.completed","data":{"tx_ref":%q}}`, ref)
				header = "Verif-Hash"
				value = secret
			}
			webhook := func(sig string, want int) {
				r := httptest.NewRequest("POST", route+"/"+id+"/webhook", strings.NewReader(payload))
				r.Header.Set(header, sig)
				r.Header.Set("Content-Type", "application/json")
				w := httptest.NewRecorder()
				h.ServeHTTP(w, r)
				if w.Code != want {
					t.Fatalf("webhook response %d: %s", w.Code, w.Body)
				}
			}
			webhook("invalid", 401)
			webhook(value, 200)
			before := verificationCount
			webhook(value, 200)
			if verificationCount != before {
				t.Fatal("duplicate webhook repeated provider verification")
			}
			if record, _ := app.FindRecordById(c, order.Id); !record.GetBool("paid") {
				t.Fatal("verified checkout did not mark order paid")
			}
			row, err = FindPayment(app, ref)
			if err != nil || row.OrderResult != "marked_paid" || row.State != "paid" || row.CheckoutURL != "" {
				t.Fatalf("settled checkout: %+v %v", row, err)
			}
		})
	}
}
