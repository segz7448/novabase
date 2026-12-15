package push

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/pocketbase/dbx"
	"github.com/segz7448/novabase/core"
)

// SendInput is one notification to one app user, fanned out to every one of
// their push subscriptions.
type SendInput struct {
	Collection string          `json:"collection"`
	Recipient  string          `json:"recipient"`
	Title      string          `json:"title"`
	Body       string          `json:"body"`
	Icon       string          `json:"icon,omitempty"`
	Badge      string          `json:"badge,omitempty"`
	Tag        string          `json:"tag,omitempty"`
	URL        string          `json:"url,omitempty"`
	Data       json.RawMessage `json:"data,omitempty"`
	TTL        int             `json:"ttl,omitempty"`     // seconds the push service keeps it, default 86400
	Urgency    string          `json:"urgency,omitempty"` // very-low, low, normal, high
	Topic      string          `json:"topic,omitempty"`   // collapse key, replaces a pending push with the same topic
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
	Endpoint     string `db:"endpoint" json:"endpoint"`
	Title        string `db:"title" json:"title"`
	Status       string `db:"status" json:"status"`
	HTTPStatus   *int   `db:"http_status" json:"httpStatus"`
	Error        string `db:"error" json:"error,omitempty"`
	Attempts     int    `db:"attempts" json:"attempts"`
	Created      int64  `db:"created" json:"createdMs"`
	Completed    *int64 `db:"completed" json:"completedMs"`
}

const delColumns = "seq,id,recipient,subscription,endpoint,title,status,http_status,error,attempts,created,completed"

// Summary reports one Send call.
type Summary struct {
	Replayed      bool             `json:"replayed"`
	Subscriptions int              `json:"subscriptions"`
	Delivered     int              `json:"delivered"`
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
}

func payloadFor(in SendInput) ([]byte, error) {
	if len(in.Data) == 0 {
		in.Data = json.RawMessage(`{}`)
	}
	var object map[string]json.RawMessage
	if json.Unmarshal(in.Data, &object) != nil || object == nil {
		return nil, errSend
	}
	payload := map[string]any{
		"title": in.Title,
		"body":  in.Body,
		"data":  object,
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
	if err != nil || len(raw) > maxPlaintext {
		return nil, errSend
	}
	return raw, nil
}

func validLink(s string) bool {
	if s == "" {
		return true
	}
	if strings.HasPrefix(s, "/") && !strings.HasPrefix(s, "//") {
		return len(s) <= 512
	}
	if len(s) > 512 {
		return false
	}
	return strings.HasPrefix(s, "https://") || strings.HasPrefix(s, "http://")
}

// Send validates, records and delivers one notification to every
// subscription of the recipient. An Idempotency-Key style dedupe key makes
// retries safe: replaying the same content returns the recorded outcome
// without resending, changed content with the same key fails.
func Send(app core.App, in SendInput, key string) (Summary, error) {
	in.Title = strings.TrimSpace(in.Title)
	if in.Title == "" || len(in.Title) > 180 || len(in.Body) > 8000 || len(in.Recipient) > 100 || len(in.Collection) > 100 {
		return Summary{}, errSend
	}
	if !validLink(in.URL) || !validLink(in.Icon) || !validLink(in.Badge) || len(in.Tag) > 64 {
		return Summary{}, errSend
	}
	if in.Urgency != "" && !urgencies[in.Urgency] {
		return Summary{}, errSend
	}
	if in.Topic != "" && !topicShape.MatchString(in.Topic) {
		return Summary{}, errSend
	}
	if in.TTL < 0 || in.TTL > 2419200 {
		return Summary{}, errSend
	}
	if in.TTL == 0 {
		in.TTL = 86400
	}
	if key != "" && !keyShape.MatchString(key) {
		return Summary{}, errSend
	}
	payload, err := payloadFor(in)
	if err != nil {
		return Summary{}, err
	}
	raw, _ := json.Marshal([]string{in.Collection, in.Recipient, string(payload), strconv.Itoa(in.TTL), in.Urgency, in.Topic})
	hash := sha256.Sum256(raw)
	sum := hex.EncodeToString(hash[:])

	who, err := resolveRecipient(app, in.Collection, in.Recipient)
	if err != nil {
		return Summary{}, err
	}

	if key != "" {
		p := params(who)
		p["key"] = key
		var oldHash string
		err := app.DB().NewQuery("SELECT payload_hash FROM " + delTable + " WHERE auth={:c} AND recipient={:r} AND dedupe={:key} LIMIT 1").Bind(p).Row(&oldHash)
		if err == nil {
			if oldHash != sum {
				return Summary{}, errConflict
			}
			rows := []Delivery{}
			if err := app.DB().NewQuery("SELECT " + delColumns + " FROM " + delTable + " WHERE auth={:c} AND recipient={:r} AND dedupe={:key} ORDER BY seq").Bind(p).All(&rows); err != nil {
				return Summary{}, err
			}
			out := Summary{Replayed: true, Subscriptions: len(rows)}
			for _, d := range rows {
				out.Deliveries = append(out.Deliveries, resultOf(d))
				switch d.Status {
				case StatusDelivered:
					out.Delivered++
				case StatusGone:
					out.Gone++
				default:
					out.Failed++
				}
			}
			return out, nil
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return Summary{}, err
		}
	}

	subs := []Subscription{}
	if err := app.DB().NewQuery("SELECT " + subColumns + " FROM " + subsTable + " WHERE auth={:c} AND recipient={:r} ORDER BY created").Bind(params(who)).All(&subs); err != nil {
		return Summary{}, err
	}
	out := Summary{Subscriptions: len(subs)}
	if len(subs) == 0 {
		return out, nil
	}
	cfg, err := loadConfig(app)
	if err != nil {
		return Summary{}, err
	}

	// record every delivery before sending so a crash never hides an attempt
	now := time.Now().UnixMilli()
	type task struct {
		sub Subscription
		row Delivery
	}
	tasks := make([]task, 0, len(subs))
	for _, sub := range subs {
		var stamp [16]byte
		if _, err := rand.Read(stamp[:]); err != nil {
			return Summary{}, err
		}
		row := Delivery{
			ID:           hex.EncodeToString(stamp[:]),
			Recipient:    who.id,
			Subscription: sub.ID,
			Endpoint:     sub.Endpoint,
			Title:        in.Title,
			Status:       StatusPending,
			Created:      now,
		}
		p := params(who)
		p["id"] = row.ID
		p["sub"] = sub.ID
		p["endpoint"] = sub.Endpoint
		p["title"] = in.Title
		p["created"] = now
		p["hash"] = sum
		p["key"] = nil
		if key != "" {
			p["key"] = key
		}
		_, err := app.DB().NewQuery(`INSERT INTO ` + delTable + `(id,auth,recipient,subscription,endpoint,title,status,created,dedupe,payload_hash)
   VALUES({:id},{:c},{:r},{:sub},{:endpoint},{:title},'` + StatusPending + `',{:created},{:key},{:hash})`).Bind(p).Execute()
		if err != nil {
			return Summary{}, err
		}
		tasks = append(tasks, task{sub: sub, row: row})
	}

	// fan out with bounded concurrency; each result updates its own row
	var wg sync.WaitGroup
	sem := make(chan struct{}, 4)
	results := make([]DeliveryResult, len(tasks))
	for i, tk := range tasks {
		wg.Add(1)
		go func(i int, tk task) {
			defer wg.Done()
			defer func() { _ = recover() }()
			sem <- struct{}{}
			defer func() { <-sem }()
			res := deliver(app, cfg, tk.sub, payload, SendOptions{TTL: in.TTL, Urgency: in.Urgency, Topic: in.Topic})
			res.ID = tk.row.ID
			res.Subscription = tk.sub.ID
			results[i] = res
			finishDelivery(app, who, tk.row.ID, res)
			if res.Status == StatusGone {
				_, _ = app.DB().NewQuery("DELETE FROM " + subsTable + " WHERE id={:id}").Bind(dbx.Params{"id": tk.sub.ID}).Execute()
			}
		}(i, tk)
	}
	wg.Wait()
	for _, res := range results {
		out.Deliveries = append(out.Deliveries, res)
		switch res.Status {
		case StatusDelivered:
			out.Delivered++
		case StatusGone:
			out.Gone++
		default:
			out.Failed++
		}
	}
	return out, nil
}

func resultOf(d Delivery) DeliveryResult {
	out := DeliveryResult{ID: d.ID, Subscription: d.Subscription, Status: d.Status, Error: d.Error, Attempts: d.Attempts}
	if d.HTTPStatus != nil {
		out.HTTPStatus = *d.HTTPStatus
	}
	return out
}

func finishDelivery(app core.App, who user, id string, res DeliveryResult) {
	now := time.Now().UnixMilli()
	p := params(who)
	p["id"] = id
	p["status"] = res.Status
	p["http"] = nil
	if res.HTTPStatus != 0 {
		p["http"] = res.HTTPStatus
	}
	p["error"] = res.Error
	p["attempts"] = res.Attempts
	p["now"] = now
	_, _ = app.DB().NewQuery(`UPDATE ` + delTable + ` SET status={:status},http_status={:http},error={:error},attempts={:attempts},completed={:now}
  WHERE auth={:c} AND recipient={:r} AND id={:id}`).Bind(p).Execute()
}

var httpClient = &http.Client{Timeout: 15 * time.Second}

// deliver encrypts and posts one notification to one subscription endpoint,
// retrying once on a throttled or server-error response.
func deliver(app core.App, cfg *vapidConfig, sub Subscription, payload []byte, opt SendOptions) DeliveryResult {
	uaPub, err := base64.RawURLEncoding.DecodeString(sub.P256dh)
	if err != nil {
		return DeliveryResult{Status: StatusFailed, Error: "stored p256dh key is invalid"}
	}
	secret, err := base64.RawURLEncoding.DecodeString(sub.Secret)
	if err != nil {
		return DeliveryResult{Status: StatusFailed, Error: "stored auth secret is invalid"}
	}
	body, err := encryptPlain(uaPub, secret, payload)
	if err != nil {
		return DeliveryResult{Status: StatusFailed, Error: "could not encrypt the payload"}
	}
	var last DeliveryResult
	for attempt := 1; attempt <= 2; attempt++ {
		last = postOnce(cfg, sub.Endpoint, body, opt)
		last.Attempts = attempt
		if last.Status != StatusFailed || !last.retryable() {
			return last
		}
		if attempt == 1 {
			time.Sleep(retryDelay(last.HTTPStatus))
		}
	}
	return last
}

func (r DeliveryResult) retryable() bool {
	return r.HTTPStatus == 429 || r.HTTPStatus >= 500 || r.HTTPStatus == 0
}

func retryDelay(status int) time.Duration {
	if status == 0 {
		return 500 * time.Millisecond
	}
	return time.Second
}

func postOnce(cfg *vapidConfig, endpoint string, body []byte, opt SendOptions) DeliveryResult {
	token, err := cfg.jwt(endpoint)
	if err != nil {
		return DeliveryResult{Status: StatusFailed, Error: "could not sign the VAPID token"}
	}
	req, err := http.NewRequest(http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return DeliveryResult{Status: StatusFailed, Error: "invalid subscription endpoint"}
	}
	req.Header.Set("Content-Type", "application/octet-stream")
	req.Header.Set("Content-Encoding", "aes128gcm")
	ttl := opt.TTL
	if ttl <= 0 {
		ttl = 86400
	}
	req.Header.Set("TTL", strconv.Itoa(ttl))
	if opt.Urgency != "" {
		req.Header.Set("Urgency", opt.Urgency)
	}
	if opt.Topic != "" {
		req.Header.Set("Topic", opt.Topic)
	}
	req.Header.Set("Authorization", "vapid t="+token+",k="+cfg.pubB64)
	resp, err := httpClient.Do(req)
	if err != nil {
		return DeliveryResult{Status: StatusFailed, Error: "push service unreachable"}
	}
	defer resp.Body.Close()
	switch {
	case resp.StatusCode >= 200 && resp.StatusCode < 300:
		return DeliveryResult{Status: StatusDelivered, HTTPStatus: resp.StatusCode}
	case resp.StatusCode == 404 || resp.StatusCode == 410:
		return DeliveryResult{Status: StatusGone, HTTPStatus: resp.StatusCode, Error: "subscription is gone"}
	default:
		return DeliveryResult{Status: StatusFailed, HTTPStatus: resp.StatusCode, Error: "push service returned " + strconv.Itoa(resp.StatusCode)}
	}
}
