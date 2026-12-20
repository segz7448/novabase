package agenthooks

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"time"

	"github.com/segz7448/novabase/core"
	"github.com/segz7448/novabase/plugins/fieldcrypt"
	"github.com/segz7448/novabase/plugins/queues"
	"github.com/segz7448/novabase/plugins/requesttrace"
	"github.com/segz7448/novabase/tools/hook"
)

const DeliveryIDHeader = "X-NovaBase-Delivery-Id"
const outboxQueue = "__nb_internal.record_webhook"

type queuedDelivery struct {
	HookID   string          `json:"hookId"`
	RecordID string          `json:"recordId"`
	URL      string          `json:"url"`
	Body     json.RawMessage `json:"body"`
}

func (p *plugin) bindDurable() error {
	if err := queues.RegisterInternal(p.app, queues.InternalQueue{Name: outboxQueue, Timeout: 10 * time.Second, Handler: p.runDelivery}); err != nil {
		return err
	}
	core.EnableAtomicRecordWrites(p.app)
	for _, ev := range []struct {
		event string
		hook  *hook.TaggedHook[*core.RecordEvent]
	}{
		{"create", p.app.OnRecordCreateExecute()}, {"update", p.app.OnRecordUpdateExecute()}, {"delete", p.app.OnRecordDeleteExecute()},
	} {
		ev.hook.Bind(&hook.Handler[*core.RecordEvent]{Priority: -90, Func: func(e *core.RecordEvent) error {
			if !core.AtomicRecordEligible(e.Record) {
				return e.Next()
			}
			if err := e.Next(); err != nil {
				return err
			}
			return p.matched(e, ev.event, func(h *core.Record, pl Payload) error {
				body, err := json.Marshal(pl)
				if err != nil {
					return err
				}
				if len(body) > 1<<20 {
					return errors.New("record webhook event exceeds 1 MiB")
				}
				_, err = queues.EnqueueInternal(e.App, outboxQueue, queuedDelivery{HookID: h.Id, RecordID: e.Record.Id, URL: h.GetString("url"), Body: body}, queues.Options{MaxAttempts: p.config.Retries + 1, Trace: requesttrace.TokenFrom(e.Context)})
				return err
			})
		}})
	}
	return nil
}

func (p *plugin) runDelivery(ctx context.Context, job *core.Record) (any, error) {
	var data queuedDelivery
	if err := json.Unmarshal([]byte(job.GetString("payload")), &data); err != nil {
		return nil, errors.New("invalid persisted delivery")
	}
	var pl Payload
	if err := json.Unmarshal(data.Body, &pl); err != nil {
		return nil, errors.New("invalid persisted event")
	}
	protected, err := fieldcrypt.ProtectedFields(p.app, pl.Collection)
	if err != nil {
		return nil, errors.New("could not verify webhook payload protection")
	}
	changed := false
	for name := range protected {
		if _, exists := pl.Record[name]; exists {
			delete(pl.Record, name)
			changed = true
		}
	}
	if changed {
		data.Body, err = json.Marshal(pl)
		if err != nil {
			return nil, errors.New("could not safely serialize queued event")
		}
	}
	h, err := p.app.FindRecordById(HooksCollection, data.HookID)
	if err != nil {
		return nil, errors.New("hook configuration unavailable")
	}
	if !h.GetBool("enabled") || h.GetString("url") != data.URL {
		return map[string]any{"skipped": "hook disabled or destination changed"}, nil
	}
	ctx, finish := requesttrace.Start(ctx, "record-webhook", job.GetInt("attempts"))
	status := 0
	defer func() { finish(status) }()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, data.URL, bytes.NewReader(data.Body))
	if err != nil {
		return nil, errors.New("invalid hook destination")
	}
	var extra map[string]string
	_ = json.Unmarshal([]byte(h.GetString("headers")), &extra)
	for k, v := range extra {
		req.Header.Set(k, v)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "NovaBase-Hooks/1")
	req.Header.Set(EventHeader, pl.Event)
	req.Header.Set(DeliveryIDHeader, job.Id)
	req.Header.Del(SignatureHeader)
	if secret := h.GetString("secret"); secret != "" {
		req.Header.Set(SignatureHeader, Sign(secret, data.Body))
	}
	// Never forward credentials, signing headers or payload via redirects.
	client := *p.config.Client
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	var deliveryErr error
	resp, err := client.Do(req)
	if err != nil {
		deliveryErr = errors.New("hook request failed")
	} else {
		status = resp.StatusCode
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 32<<10))
		resp.Body.Close()
		if status < 200 || status >= 300 {
			deliveryErr = fmt.Errorf("target returned HTTP %d", status)
		}
	}
	msg := ""
	if deliveryErr != nil {
		msg = deliveryErr.Error()
	}
	if err := p.saveDeliveryHistory(job, data, pl, status, msg); err != nil {
		return nil, errors.New("hook delivery history could not be saved")
	}
	return map[string]any{"status": status, "deliveryId": job.Id}, deliveryErr
}

func (p *plugin) saveDeliveryHistory(job *core.Record, data queuedDelivery, pl Payload, status int, msg string) error {
	return p.app.RunInTransaction(func(tx core.App) error {
		current, err := tx.FindRecordById(queues.JobsCollection, job.Id)
		if err != nil {
			return err
		}
		if current.GetString("locked_until") != job.GetString("locked_until") || current.GetInt("attempts") != job.GetInt("attempts") || current.GetString("status") != "running" {
			return errors.New("stale delivery lease")
		}
		r, err := tx.FindRecordById(DeliveriesCollection, job.Id)
		if errors.Is(err, sql.ErrNoRows) {
			c, er := tx.FindCachedCollectionByNameOrId(DeliveriesCollection)
			if er != nil {
				return er
			}
			r = core.NewRecord(c)
			r.Id = job.Id
		} else if err != nil {
			return err
		}
		r.Set("hook", data.HookID)
		r.Set("event", pl.Event)
		r.Set("collection", pl.Collection)
		r.Set("record", data.RecordID)
		r.Set("success", msg == "")
		r.Set("status", status)
		r.Set("attempts", job.GetInt("attempts"))
		r.Set("error", msg)
		return tx.Save(r)
	})
}
