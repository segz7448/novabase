package push

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// SendInput is one notification to one app user, fanned out to every one of
// their push subscriptions.
type SendInput struct {
	Collection     string          `json:"collection"`
	Recipient      string          `json:"recipient"`
	Title          string          `json:"title"`
	Body           string          `json:"body"`
	Image          string          `json:"image,omitempty"`
	AndroidChannel string          `json:"androidChannel,omitempty"`
	AndroidAction  string          `json:"androidAction,omitempty"`
	IOSSound       string          `json:"iosSound,omitempty"`
	IOSCategory    string          `json:"iosCategory,omitempty"`
	Icon           string          `json:"icon,omitempty"`
	Badge          string          `json:"badge,omitempty"`
	Tag            string          `json:"tag,omitempty"`
	URL            string          `json:"url,omitempty"`
	Data           json.RawMessage `json:"data,omitempty"`
	TTL            *int            `json:"ttl,omitempty"`     // seconds the push service keeps it, default 86400
	Urgency        string          `json:"urgency,omitempty"` // very-low, low, normal, high
	Topic          string          `json:"topic,omitempty"`   // collapse key, replaces a pending push with the same topic
}

// SendOptions narrows SendInput for internal fixed payloads (test send).
type SendOptions struct {
	TTL     int
	Urgency string
	Topic   string
}

// Delivery is one tracked send attempt to one subscription.
type Delivery struct {
	Seq          int64  `db:"seq" json:"-"`
	ID           string `db:"id" json:"id"`
	Recipient    string `db:"recipient" json:"recipient"`
	Subscription string `db:"subscription" json:"subscription"`
	Provider     string `db:"provider" json:"provider"`
	ProviderID   string `db:"provider_id" json:"providerId,omitempty"`
	Received     *int64 `db:"received" json:"appReceivedMs,omitempty"`
	Opened       *int64 `db:"opened" json:"openedMs,omitempty"`
	Title        string `db:"title" json:"title"`
	Status       string `db:"status" json:"status"`
	HTTPStatus   *int   `db:"http_status" json:"httpStatus"`
	Error        string `db:"error" json:"error,omitempty"`
	Attempts     int    `db:"attempts" json:"attempts"`
	Created      int64  `db:"created" json:"createdMs"`
	Completed    *int64 `db:"completed" json:"completedMs"`
}

const delColumns = "seq,id,recipient,subscription,provider,provider_id,received,opened,title,status,http_status,error,attempts,created,completed"

// Summary reports one Send call.
type Summary struct {
	Replayed      bool             `json:"replayed"`
	Subscriptions int              `json:"subscriptions"`
	Accepted      int              `json:"accepted"`
	Pending       int              `json:"pending"`
	Unknown       int              `json:"unknown"`
	Expired       int              `json:"expired"`
	ID            string           `json:"id"`
	Gone          int              `json:"gone"`
	Failed        int              `json:"failed"`
	Deliveries    []DeliveryResult `json:"deliveries"`
}

// DeliveryResult is the outcome for one subscription.
type DeliveryResult struct {
	ID           string `json:"id"`
	Subscription string `json:"subscription"`
	Status       string `json:"status"`
	HTTPStatus   int    `json:"httpStatus,omitempty"`
	Error        string `json:"error,omitempty"`
	Attempts     int    `json:"attempts"`
	ProviderID   string `json:"providerId,omitempty"`
	retry        bool
	retryAfter   time.Duration
}

func payloadFor(in SendInput) ([]byte, error) {
	if len(in.Data) == 0 {
		in.Data = json.RawMessage(`{}`)
	}
	var object map[string]any
	dec := json.NewDecoder(bytes.NewReader(in.Data))
	dec.UseNumber()
	if !json.Valid(in.Data) || dec.Decode(&object) != nil || object == nil {
		return nil, errSend
	}
	payload := map[string]any{
		"title": in.Title,
		"body":  in.Body,
		"data":  object,
	}
	for key, val := range map[string]string{"image": in.Image, "androidChannel": in.AndroidChannel, "androidAction": in.AndroidAction, "iosSound": in.IOSSound, "iosCategory": in.IOSCategory} {
		if val != "" {
			payload[key] = val
		}
	}
	if in.Icon != "" {
		payload["icon"] = in.Icon
	}
	if in.Badge != "" {
		payload["badge"] = in.Badge
	}
	if in.Tag != "" {
		payload["tag"] = in.Tag
	}
	if in.URL != "" {
		payload["url"] = in.URL
	}
	raw, err := json.Marshal(payload)
	if err != nil || len(raw) > maxPlaintext-160 {
		return nil, errSend
	}
	return raw, nil
}

func validLink(s string) bool {
	if s == "" {
		return true
	}
	if len(s) > 512 || strings.ContainsAny(s, "\\\t\r\n") {
		return false
	}
	u, err := url.Parse(s)
	if err != nil || u.User != nil {
		return false
	}
	if strings.HasPrefix(s, "/") && !strings.HasPrefix(s, "//") {
		return u.Host == ""
	}
	return u.Scheme == "https" && u.Hostname() != ""
}

func resultOf(d Delivery) DeliveryResult {
	out := DeliveryResult{ID: d.ID, Subscription: d.Subscription, Status: d.Status, Error: d.Error, Attempts: d.Attempts, ProviderID: d.ProviderID}
	if d.HTTPStatus != nil {
		out.HTTPStatus = *d.HTTPStatus
	}
	return out
}

// postWeb sends one attempt; retry decisions belong to the durable worker.
func postWeb(ctx context.Context, client *http.Client, cfg *vapidConfig, sub Subscription, payload []byte, opt SendOptions) DeliveryResult {
	ua, err := base64.RawURLEncoding.DecodeString(sub.P256dh)
	if err != nil {
		return DeliveryResult{Status: StatusFailed, Error: "stored p256dh key is invalid"}
	}
	secret, err := base64.RawURLEncoding.DecodeString(sub.Secret)
	if err != nil {
		return DeliveryResult{Status: StatusFailed, Error: "stored auth secret is invalid"}
	}
	body, err := encryptPlain(ua, secret, payload)
	if err != nil {
		return DeliveryResult{Status: StatusFailed, Error: "could not encrypt the payload"}
	}
	return postOnce(ctx, client, cfg, sub.Endpoint, body, opt)
}

func postOnce(ctx context.Context, client *http.Client, cfg *vapidConfig, endpoint string, body []byte, opt SendOptions) DeliveryResult {
	token, err := cfg.jwt(endpoint)
	if err != nil {
		return DeliveryResult{Status: StatusFailed, Error: "could not sign the VAPID token"}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return DeliveryResult{Status: StatusFailed, Error: "invalid subscription endpoint"}
	}
	req.Header.Set("Content-Type", "application/octet-stream")
	req.Header.Set("Content-Encoding", "aes128gcm")
	req.Header.Set("TTL", strconv.Itoa(opt.TTL))
	if opt.Urgency != "" {
		req.Header.Set("Urgency", opt.Urgency)
	}
	if opt.Topic != "" {
		req.Header.Set("Topic", opt.Topic)
	}
	req.Header.Set("Authorization", "vapid t="+token+",k="+cfg.pubB64)
	resp, err := client.Do(req)
	if err != nil {
		return DeliveryResult{Status: StatusUnknown, Error: "transport outcome unknown", retry: true}
	}
	defer resp.Body.Close()
	switch {
	case resp.StatusCode >= 200 && resp.StatusCode < 300:
		return DeliveryResult{Status: StatusAccepted, HTTPStatus: resp.StatusCode}
	case resp.StatusCode == 404 || resp.StatusCode == 410:
		return DeliveryResult{Status: StatusGone, HTTPStatus: resp.StatusCode, Error: "subscription is gone"}
	default:
		return DeliveryResult{Status: StatusFailed, HTTPStatus: resp.StatusCode, Error: "push service returned " + strconv.Itoa(resp.StatusCode), retry: transient(resp.StatusCode), retryAfter: retryAfter(resp.Header.Get("Retry-After"))}
	}
}

var optionShape = regexp.MustCompile(`^[a-zA-Z0-9_.-]{1,100}$`)

func validTransportHints(in SendInput) bool {
	for _, v := range []string{in.AndroidChannel, in.AndroidAction, in.IOSSound, in.IOSCategory} {
		if v != "" && !optionShape.MatchString(v) {
			return false
		}
	}
	return true
}
