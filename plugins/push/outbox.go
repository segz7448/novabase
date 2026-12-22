package push

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/pocketbase/dbx"
	"github.com/segz7448/novabase/core"
	"github.com/segz7448/novabase/plugins/inbox"
)

const (
	jobTable     = "_nb_push_jobs"
	attemptTable = "_nb_push_attempts"
	deviceTable  = "_nb_push_devices"
	maxAttempts  = 5
	maxDevices   = 100
	defaultTTL   = 86400
)

// Add columns to the existing audit log without rewriting row IDs or the old
// idempotency index. New jobs have their own idempotency records; the old
// per-user dedupe field is NULL on every new per-installation row.
func initOutbox(app core.App) error {
	return app.RunInTransaction(func(tx core.App) error {
		_, err := tx.DB().NewQuery(`
  CREATE TABLE IF NOT EXISTS _nb_push_jobs (
    id TEXT PRIMARY KEY, auth TEXT NOT NULL, recipient TEXT NOT NULL, source TEXT NOT NULL,
    dedupe TEXT, payload_hash TEXT NOT NULL, payload TEXT NOT NULL, ttl INTEGER NOT NULL,
    urgency TEXT NOT NULL, topic TEXT NOT NULL, created INTEGER NOT NULL, expires INTEGER NOT NULL,
    UNIQUE(auth,recipient,source,dedupe));
  CREATE TABLE IF NOT EXISTS _nb_push_attempts (
    delivery TEXT NOT NULL REFERENCES _nb_push_deliveries(id) ON DELETE CASCADE,
    generation INTEGER NOT NULL, started INTEGER NOT NULL, finished INTEGER,
    status TEXT NOT NULL DEFAULT 'sending', http_status INTEGER, error TEXT NOT NULL DEFAULT '',
    PRIMARY KEY(delivery,generation));
  CREATE TABLE IF NOT EXISTS _nb_push_devices (
    id TEXT PRIMARY KEY, auth TEXT NOT NULL, recipient TEXT NOT NULL, provider TEXT NOT NULL,
    target TEXT NOT NULL, profile TEXT NOT NULL, token_hash TEXT NOT NULL, proof TEXT NOT NULL, created INTEGER NOT NULL,
    UNIQUE(provider,profile,token_hash));
  CREATE INDEX IF NOT EXISTS idx_nb_push_native_owner ON _nb_push_devices(auth,recipient);
  CREATE TABLE IF NOT EXISTS _nb_push_vapid_keys (
    public TEXT PRIMARY KEY, private TEXT NOT NULL, retired INTEGER NOT NULL);
  `).Execute()
		if err != nil {
			return err
		}
		for table, columns := range map[string][]string{
			subsTable:   {"vapid_key TEXT NOT NULL DEFAULT ''", "provider TEXT NOT NULL DEFAULT 'web'", "app_id TEXT NOT NULL DEFAULT ''"},
			deviceTable: {"app_id TEXT NOT NULL DEFAULT ''"},
			jobTable:    {"required_topic TEXT NOT NULL DEFAULT ''"},
			delTable:    {"job TEXT", "provider TEXT NOT NULL DEFAULT 'web'", "provider_id TEXT NOT NULL DEFAULT ''", "due INTEGER NOT NULL DEFAULT 0", "lease INTEGER NOT NULL DEFAULT 0", "received INTEGER", "opened INTEGER", "ambiguous INTEGER NOT NULL DEFAULT 0"},
		} {
			var existing []struct {
				Name string `db:"name"`
			}
			if err := tx.DB().NewQuery("PRAGMA table_info(" + table + ")").All(&existing); err != nil {
				return err
			}
			for _, col := range columns {
				found := false
				for _, e := range existing {
					if e.Name == strings.Fields(col)[0] {
						found = true
						break
					}
				}
				if !found {
					if _, err := tx.DB().NewQuery("ALTER TABLE " + table + " ADD COLUMN " + col).Execute(); err != nil {
						return err
					}
				}
			}
		}
		_, err = tx.DB().NewQuery(`
  CREATE UNIQUE INDEX IF NOT EXISTS idx_nb_push_install_once ON _nb_push_deliveries(job,provider,subscription) WHERE job IS NOT NULL;
  CREATE INDEX IF NOT EXISTS idx_nb_push_created ON _nb_push_deliveries(created);
  CREATE INDEX IF NOT EXISTS idx_nb_push_due ON _nb_push_deliveries(due,seq) WHERE job IS NOT NULL AND status IN ('pending','retry','sending');
  UPDATE _nb_push_deliveries SET status='accepted' WHERE job IS NULL AND status='delivered';
  UPDATE _nb_push_deliveries SET status='unknown',error='legacy outcome not recorded' WHERE job IS NULL AND status='pending';
  UPDATE _nb_push_subscriptions SET vapid_key=(SELECT vapid_public FROM _nb_push_config WHERE id=1)
    WHERE vapid_key='' AND EXISTS(SELECT 1 FROM _nb_push_config) AND {:env}=0;
  UPDATE _nb_push_attempts SET status='unknown',finished={:now},error='immediate-only attempt interrupted by boot'
    WHERE finished IS NULL AND delivery IN (SELECT id FROM _nb_push_deliveries WHERE status='sending' AND job IN (SELECT id FROM _nb_push_jobs WHERE ttl=0));
  UPDATE _nb_push_deliveries SET status=CASE WHEN attempts>0 THEN 'unknown' ELSE 'expired' END,
    completed={:now}, error='immediate-only request cannot resume on boot' WHERE job IN (SELECT id FROM _nb_push_jobs WHERE ttl=0)
    AND status IN ('pending','retry','sending');
   `).Bind(dbx.Params{"env": boolInt(strings.TrimSpace(os.Getenv("NB_VAPID_PRIVATE_KEY")) != ""), "now": time.Now().UnixMilli()}).Execute()
		return err
	})
}

func boolInt(v bool) int {
	if v {
		return 1
	}
	return 0
}
func newID() string { var b [16]byte; _, _ = rand.Read(b[:]); return hex.EncodeToString(b[:]) }

type target struct {
	ID       string `db:"id"`
	Provider string `db:"provider"`
}

func enqueue(app core.App, who user, in SendInput, key, source string) (Summary, error) {
	return enqueueDevices(app, who, in, key, source, nil, 0)
}

func enqueueDevices(app core.App, who user, in SendInput, key, source string, selected map[string]bool, stableAt int64) (Summary, error) {
	var out Summary
	in.Title = strings.TrimSpace(in.Title)
	if in.Title == "" || len(in.Title) > 180 || len(in.Body) > 8000 || len(in.Tag) > 64 || !validLink(in.URL) || !validLink(in.Icon) || !validLink(in.Badge) || !validLink(in.Image) || !validTransportHints(in) || (in.Urgency != "" && !urgencies[in.Urgency]) || (in.Topic != "" && !topicShape.MatchString(in.Topic)) || (key != "" && !keyShape.MatchString(key)) {
		return out, errSend
	}
	ttl := defaultTTL
	if in.TTL != nil {
		ttl = *in.TTL
	}
	if ttl < 0 || ttl > 2419200 {
		return out, errSend
	}
	payload, err := payloadFor(in)
	if err != nil {
		return out, err
	}
	hashInput, _ := json.Marshal([]string{string(payload), strconv.Itoa(ttl), in.Urgency, in.Topic})
	sum := sha256.Sum256(hashInput)
	hash := hex.EncodeToString(sum[:])
	err = app.RunInTransaction(func(tx core.App) error {
		p := params(who)
		p["key"] = key
		p["source"] = source
		if key != "" {
			var found string
			err := tx.DB().NewQuery(`SELECT id,payload_hash FROM `+jobTable+` WHERE auth={:c} AND recipient={:r} AND source={:source} AND dedupe={:key}`).Bind(p).Row(&out.ID, &found)
			if err == nil {
				if found != hash {
					return errConflict
				}
				out.Replayed = true
				return summarize(tx, &out)
			}
			if !errors.Is(err, sql.ErrNoRows) {
				return err
			}
			if source == "manual" {
				var used int
				if err := tx.DB().NewQuery(`SELECT EXISTS(SELECT 1 FROM ` + delTable + ` WHERE auth={:c} AND recipient={:r} AND dedupe={:key})`).Bind(p).Row(&used); err != nil {
					return err
				}
				if used != 0 {
					return errConflict
				}
			}
		} else {
			p["key"] = nil
		}
		now := time.Now().UnixMilli()
		if stableAt == 0 {
			stableAt = now
		}
		duration := int64(ttl) * 1000
		if ttl == 0 {
			duration = 5000
		} // immediate dispatch budget, never retried or resumed
		out.ID = newID()
		p["job"] = out.ID
		p["hash"] = hash
		p["payload"] = string(payload)
		p["now"] = now
		p["exp"] = stableAt + duration
		p["ttl"] = ttl
		p["urgency"] = in.Urgency
		p["topic"] = in.Topic
		if _, err := tx.DB().NewQuery(`INSERT INTO ` + jobTable + `(id,auth,recipient,source,dedupe,payload_hash,payload,ttl,urgency,topic,created,expires)
   VALUES({:job},{:c},{:r},{:source},{:key},{:hash},{:payload},{:ttl},{:urgency},{:topic},{:now},{:exp})`).Bind(p).Execute(); err != nil {
			return err
		}
		var devices []target
		if err := tx.DB().NewQuery(`SELECT id,provider FROM ` + subsTable + ` WHERE auth={:c} AND recipient={:r} AND (expiration IS NULL OR expiration>{:now})
   UNION ALL SELECT id,provider FROM ` + deviceTable + ` WHERE auth={:c} AND recipient={:r} LIMIT 200`).Bind(p).All(&devices); err != nil {
			return err
		}
		if selected != nil {
			kept := devices[:0]
			for _, d := range devices {
				if selected[d.ID] {
					kept = append(kept, d)
				}
			}
			devices = kept
		}
		out.Subscriptions = len(devices)
		out.Pending = len(devices)
		out.Deliveries = make([]DeliveryResult, 0, len(devices))
		p["title"] = in.Title
		for _, dev := range devices {
			id := newID()
			p["id"] = id
			p["dev"] = dev.ID
			p["provider"] = dev.Provider
			if _, err := tx.DB().NewQuery(`INSERT INTO ` + delTable + `(id,auth,recipient,subscription,endpoint,title,status,created,payload_hash,job,provider,due)
    VALUES({:id},{:c},{:r},{:dev},'',{:title},'pending',{:now},{:hash},{:job},{:provider},{:now})`).Bind(p).Execute(); err != nil {
				return err
			}
			out.Deliveries = append(out.Deliveries, DeliveryResult{ID: id, Subscription: dev.ID, Status: StatusPending})
		}
		if len(devices) == 0 {
			_, err := tx.DB().NewQuery(`UPDATE ` + jobTable + ` SET payload='' WHERE id={:job}`).Bind(p).Execute()
			return err
		}
		return nil
	})
	if err == nil {
		if out.Pending > 0 {
			pushWakeOnCommit(app)
		}
		wakeRetention(app)
	}
	return out, err
}

func Send(app core.App, in SendInput, key string) (Summary, error) {
	if len(in.Collection) > 100 || len(in.Recipient) > 100 {
		return Summary{}, errSend
	}
	who, err := resolveRecipient(app, in.Collection, in.Recipient)
	if err != nil {
		return Summary{}, err
	}
	return enqueue(app, who, in, key, "manual")
}

func enqueueInbox(app core.App, collection, recipient string, n inbox.Notice) error {
	var data map[string]json.RawMessage
	if err := json.Unmarshal(n.Data, &data); err != nil {
		return err
	}
	if string(data["push"]) == "false" {
		return nil
	}
	// Keep full content in the inbox by default. Only explicitly opted-in
	// notice text travels to provider/lock-screen; always include the stable ID.
	in := SendInput{Title: "NovaBase", Body: "You have a new notification.", Tag: "inbox-" + n.ID, Data: json.RawMessage(`{"noticeId":"` + n.ID + `"}`)}
	if string(data["pushPreview"]) == "true" {
		in.Title = n.Title
		in.Body = n.Body
		if _, err := payloadFor(in); err != nil {
			in.Body = "You have a new notification."
		}
	}
	_, err := enqueue(app, user{collection, recipient}, in, n.ID, "inbox")
	return err
}

func summarize(app core.App, out *Summary) error {
	var rows []Delivery
	if err := app.DB().NewQuery(`SELECT ` + delColumns + ` FROM ` + delTable + ` WHERE job={:job} ORDER BY seq`).Bind(dbx.Params{"job": out.ID}).All(&rows); err != nil {
		return err
	}
	out.Subscriptions = len(rows)
	out.Deliveries = make([]DeliveryResult, 0, len(rows))
	for _, row := range rows {
		out.Deliveries = append(out.Deliveries, resultOf(row))
		switch row.Status {
		case StatusAccepted:
			out.Accepted++
		case StatusGone:
			out.Gone++
		case StatusFailed:
			out.Failed++
		case StatusUnknown:
			out.Unknown++
		case StatusExpired:
			out.Expired++
		default:
			out.Pending++
		}
	}
	return nil
}

type claim struct {
	ID            string `db:"id"`
	Job           string `db:"job"`
	Auth          string `db:"auth"`
	Recipient     string `db:"recipient"`
	Provider      string `db:"provider"`
	Device        string `db:"subscription"`
	Generation    int    `db:"attempts"`
	Ambiguous     bool   `db:"ambiguous"`
	Payload       string `db:"payload"`
	TTL           int    `db:"ttl"`
	Urgency       string `db:"urgency"`
	Topic         string `db:"topic"`
	RequiredTopic string `db:"required_topic"`
	Expires       int64  `db:"expires"`
}

func nextClaim(app core.App, now int64) (claim, error) { return claimFor(app, now, "") }

func claimFor(app core.App, now int64, provider string) (claim, error) {
	var row claim
	p := dbx.Params{"now": now, "lease": now + 45000, "provider": provider}
	var ready int
	if err := app.DB().NewQuery(`SELECT EXISTS(SELECT 1 FROM ` + delTable + ` WHERE job IS NOT NULL AND status IN ('pending','retry','sending') AND due<={:now} AND ({:provider}='' OR provider={:provider}))`).Bind(p).Row(&ready); err != nil || ready == 0 {
		return row, err
	}
	err := app.RunInTransaction(func(tx core.App) error {
		if _, err := tx.DB().NewQuery(`UPDATE ` + attemptTable + ` SET status='unknown',finished={:now},error='lease expired'
   WHERE finished IS NULL AND delivery IN (SELECT id FROM ` + delTable + ` WHERE status='sending' AND lease<={:now} AND ({:provider}='' OR provider={:provider}))`).Bind(p).Execute(); err != nil {
			return err
		}
		if _, err := tx.DB().NewQuery(`UPDATE ` + delTable + ` SET status=CASE WHEN ambiguous=1 OR status='sending' THEN 'unknown' ELSE 'expired' END,
   completed={:now}, error='dispatch deadline or attempt limit exceeded'
   WHERE job IS NOT NULL AND ({:provider}='' OR provider={:provider}) AND ((status IN ('pending','retry') AND job IN (SELECT id FROM ` + jobTable + ` WHERE expires<={:now}))
    OR (status='sending' AND lease<={:now} AND (attempts>=` + strconv.Itoa(maxAttempts) + ` OR job IN (SELECT id FROM ` + jobTable + ` WHERE expires<={:now} OR ttl=0))))`).Bind(p).Execute(); err != nil {
			return err
		}
		// Push back interrupted work so fresh rows and other providers get a turn.
		err := tx.DB().NewQuery(`UPDATE ` + delTable + `
   SET ambiguous=CASE WHEN status='sending' THEN 1 ELSE ambiguous END, status='sending', attempts=attempts+1,lease={:lease},due={:lease}
   WHERE seq=(SELECT seq FROM ` + delTable + ` WHERE job IS NOT NULL AND status IN ('pending','retry','sending') AND due<={:now} AND ({:provider}='' OR provider={:provider}) ORDER BY due,seq LIMIT 1)
   RETURNING id,job,auth,recipient,provider,subscription,attempts,ambiguous`).Bind(p).One(&row)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		p["id"] = row.ID
		p["job"] = row.Job
		p["generation"] = row.Generation
		if _, err = tx.DB().NewQuery(`INSERT INTO ` + attemptTable + `(delivery,generation,started) VALUES({:id},{:generation},{:now})`).Bind(p).Execute(); err != nil {
			return err
		}
		return tx.DB().NewQuery(`SELECT payload,ttl,urgency,topic,expires,required_topic FROM ` + jobTable + ` WHERE id={:job}`).Bind(p).One(&row)
	})
	return row, err
}

func completeClaim(app core.App, row claim, res DeliveryResult, now int64) error {
	next := int64(0)
	status := res.Status
	var done any = now
	if res.retry && row.TTL != 0 && row.Generation < maxAttempts {
		delay := time.Second * time.Duration(1<<uint(row.Generation-1))
		if res.HTTPStatus == 429 {
			delay = max(delay, time.Minute)
		}
		delay = max(res.retryAfter, delay) + time.Duration(now%251)*time.Millisecond
		next = now + delay.Milliseconds()
		if next < row.Expires {
			status = StatusRetry
			done = nil
		}
	}
	ambiguous := row.Ambiguous || res.Status == StatusUnknown
	if status != StatusAccepted && status != StatusRetry && ambiguous {
		status = StatusUnknown
	}
	p := dbx.Params{"id": row.ID, "gen": row.Generation, "status": status, "code": nil, "err": res.Error, "provider_id": res.ProviderID, "next": next, "now": now, "done": done, "ambiguous": boolInt(ambiguous), "dev": row.Device, "job": row.Job}
	if res.HTTPStatus > 0 {
		p["code"] = res.HTTPStatus
	}
	return app.RunInTransaction(func(tx core.App) error {
		n, err := tx.DB().NewQuery(`UPDATE ` + delTable + ` SET status={:status},http_status={:code},error={:err},provider_id={:provider_id},due={:next},completed={:done},lease=0,ambiguous={:ambiguous}
   WHERE id={:id} AND attempts={:gen} AND status='sending'`).Bind(p).Execute()
		if err != nil {
			return err
		}
		if affected, _ := n.RowsAffected(); affected == 0 {
			return nil
		} // superseded lease
		p["attempt_status"] = res.Status
		if _, err := tx.DB().NewQuery(`UPDATE ` + attemptTable + ` SET status={:attempt_status},finished={:now},http_status={:code},error={:err} WHERE delivery={:id} AND generation={:gen}`).Bind(p).Execute(); err != nil {
			return err
		}
		if res.Status == StatusGone {
			table := deviceTable
			if row.Provider == "web" || row.Provider == "unifiedpush" {
				table = subsTable
			}
			if _, err := tx.DB().NewQuery(`DELETE FROM ` + table + ` WHERE id={:dev}`).Bind(p).Execute(); err != nil {
				return err
			}
		}
		_, err = tx.DB().NewQuery(`UPDATE ` + jobTable + ` SET payload='' WHERE id={:job} AND NOT EXISTS(SELECT 1 FROM ` + delTable + ` WHERE job={:job} AND status IN ('pending','retry','sending'))`).Bind(p).Execute()
		return err
	})
}

func transmit(ctx context.Context, app core.App, row claim) DeliveryResult {
	now := time.Now().UnixMilli()
	if now >= row.Expires {
		return DeliveryResult{Status: StatusExpired}
	}
	ctx, cancel := context.WithDeadline(ctx, time.UnixMilli(row.Expires))
	defer cancel()
	opt := SendOptions{TTL: row.TTL, Urgency: row.Urgency, Topic: row.Topic}
	if row.TTL > 0 {
		opt.TTL = int((row.Expires - now + 999) / 1000)
	}
	var content map[string]json.RawMessage
	if err := json.Unmarshal([]byte(row.Payload), &content); err != nil {
		return DeliveryResult{Status: StatusFailed, Error: "invalid stored payload"}
	}
	content["deliveryId"], _ = json.Marshal(row.ID)
	content["deviceId"], _ = json.Marshal(row.Device)
	payload, _ := json.Marshal(content)
	col, err := app.FindCachedCollectionByNameOrId(row.Auth)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && (!col.IsAuth() || col.Name == "_superusers")) {
		return DeliveryResult{Status: StatusGone, Error: "recipient no longer exists"}
	}
	if err != nil {
		return DeliveryResult{Status: StatusFailed, Error: "could not validate recipient", retry: true}
	}
	if _, err := app.FindRecordById(col, row.Recipient); errors.Is(err, sql.ErrNoRows) {
		return DeliveryResult{Status: StatusGone, Error: "recipient no longer exists"}
	} else if err != nil {
		return DeliveryResult{Status: StatusFailed, Error: "could not validate recipient", retry: true}
	}
	p := dbx.Params{"id": row.Device, "c": row.Auth, "r": row.Recipient, "now": now}
	if row.RequiredTopic != "" {
		p["topic"] = row.RequiredTopic
		var still int
		if err := app.DB().NewQuery(`SELECT EXISTS(SELECT 1 FROM ` + topicTable + ` WHERE device={:id} AND auth={:c} AND recipient={:r} AND topic={:topic})`).Bind(p).Row(&still); err != nil {
			return DeliveryResult{Status: StatusFailed, Error: "could not recheck topic consent", retry: true}
		}
		if still == 0 {
			return DeliveryResult{Status: StatusExpired, Error: "the installation left the topic"}
		}
	}
	if row.Provider == "web" || row.Provider == "unifiedpush" {
		var sub Subscription
		err := app.DB().NewQuery(`SELECT ` + subColumns + ` FROM ` + subsTable + ` WHERE id={:id} AND auth={:c} AND recipient={:r} AND (expiration IS NULL OR expiration>{:now})`).Bind(p).One(&sub)
		if errors.Is(err, sql.ErrNoRows) {
			return DeliveryResult{Status: StatusGone, Error: "installation no longer registered"}
		}
		if err != nil {
			return DeliveryResult{Status: StatusFailed, Error: "could not load installation", retry: true}
		}
		if row.Provider == "unifiedpush" && !allowedDistributor(sub.Endpoint) {
			return DeliveryResult{Status: StatusFailed, Error: "UnifiedPush distributor is not enabled"}
		}
		cfg, err := loadBoundConfig(app, sub.VAPID)
		if err != nil {
			return DeliveryResult{Status: StatusFailed, Error: "subscription must be renewed for its VAPID key"}
		}
		return postWeb(ctx, egress(app), cfg, sub, payload, opt)
	}
	return transmitNative(ctx, app, row, p, content, opt)
}

func startWorker(app core.App) {
	if core.Quiet(app) != nil {
		startQuietWorker(app)
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	var wg sync.WaitGroup
	app.OnTerminate().BindFunc(func(e *core.TerminateEvent) error { cancel(); wg.Wait(); return e.Next() })
	for _, provider := range []string{"web", "fcm", "apns", "unifiedpush", "campaign"} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			ticker := time.NewTicker(500 * time.Millisecond)
			defer ticker.Stop()
			for {
				if ctx.Err() != nil {
					return
				}
				var found bool
				var err error
				if provider == "campaign" {
					found, err = workCampaign(app)
				} else {
					found, err = workProvider(ctx, app, provider)
				}
				if err != nil {
					app.Logger().Warn("push outbox worker", "error", "storage operation failed")
				}
				if !found || err != nil {
					select {
					case <-ctx.Done():
						return
					case <-ticker.C:
					}
				}
			}
		}()
	}
}

func workOne(ctx context.Context, app core.App) (bool, error) {
	return workProvider(ctx, app, "")
}

func workProvider(ctx context.Context, app core.App, provider string) (bool, error) {
	lock := dispatchLock(app)
	lock.RLock()
	defer lock.RUnlock()
	if dispatchPaused(app) {
		return false, nil
	}
	row, err := claimFor(app, time.Now().UnixMilli(), provider)
	if err != nil {
		return false, err
	}
	if row.ID == "" {
		return false, nil
	}
	res := transmit(ctx, app, row)
	return true, completeClaim(app, row, res, time.Now().UnixMilli())
}

func retryAfter(raw string) time.Duration {
	if n, err := strconv.ParseInt(raw, 10, 32); err == nil && n > 0 {
		return time.Duration(n) * time.Second
	}
	if t, err := http.ParseTime(raw); err == nil {
		return max(0, time.Until(t))
	}
	return 0
}

func transient(code int) bool { return code == 429 || code == 408 || code >= 500 }

const restorePauseFile = ".novabase-push-restore-paused"

func dispatchLock(app core.App) *sync.RWMutex {
	return app.Store().Get("novabase.push.dispatchLock").(*sync.RWMutex)
}
func dispatchPaused(app core.App) bool {
	if os.Getenv("NB_PUSH_PAUSED") == "1" {
		return true
	}
	_, err := os.Stat(filepath.Join(app.DataDir(), restorePauseFile))
	return !errors.Is(err, os.ErrNotExist)
}
func pauseForRestore(e *core.BackupEvent) error {
	pausePath := filepath.Join(e.App.DataDir(), restorePauseFile)
	if err := os.WriteFile(pausePath, []byte("Restore safety hold: review pending push jobs before removing this file.\n"), 0600); err != nil {
		return err
	}
	e.Exclude = append(e.Exclude, restorePauseFile)
	// Wait for dispatches that passed the pause check to finish before moving DB files.
	lock := dispatchLock(e.App)
	lock.Lock()
	lock.Unlock()
	return e.Next()
}

func sweepQueue(app core.App) error {
	now := time.Now()
	return app.RunInTransaction(func(tx core.App) error {
		p := dbx.Params{"before": now.Add(-30 * 24 * time.Hour).UnixMilli()}
		// Keep audit and deduplication for 30 days after expiry; never keep completed payloads.
		_, err := tx.DB().NewQuery(`UPDATE ` + jobTable + ` SET payload='' WHERE payload!='' AND NOT EXISTS(
  SELECT 1 FROM ` + delTable + ` WHERE job=` + jobTable + `.id AND status IN ('pending','retry','sending'));
  DELETE FROM ` + delTable + ` WHERE job IN (SELECT id FROM ` + jobTable + ` WHERE expires<{:before}) AND status NOT IN ('pending','retry','sending');
  DELETE FROM ` + jobTable + ` WHERE expires<{:before} AND NOT EXISTS(SELECT 1 FROM ` + delTable + ` WHERE job=` + jobTable + `.id);
  `).Bind(p).Execute()
		return err
	})
}
