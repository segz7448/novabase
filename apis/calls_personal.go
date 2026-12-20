package apis

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/pocketbase/dbx"
	"github.com/segz7448/novabase/core"
	"github.com/segz7448/novabase/tools/router"
)

const personalTTL = 45 * time.Second
const personalMaxDuration = 12 * time.Hour
const personalRetention = 30 * 24 * time.Hour

var personalKey = regexp.MustCompile(`^[0-9a-f]{32}$`)

func isPersonalRoom(id string) bool {
	return strings.HasPrefix(id, "p-") && personalKey.MatchString(id[2:])
}
func personalDevice(s string) string {
	if !personalKey.MatchString(s) {
		return ""
	}
	v := sha256.Sum256([]byte(s))
	return hex.EncodeToString(v[:])
}

type personalCall struct {
	ID           string `db:"id" json:"id"`
	Caller       string `db:"caller" json:"caller"`
	Callee       string `db:"callee" json:"callee"`
	CallerDevice string `db:"caller_device" json:"-"`
	AnswerDevice string `db:"answer_device" json:"-"`
	Mode         string `db:"mode" json:"mode"`
	State        string `db:"state" json:"state"`
	Reason       string `db:"reason" json:"reason,omitempty"`
	Created      int64  `db:"created" json:"createdAt"`
	Deadline     int64  `db:"deadline" json:"deadline"`
	RingingAt    int64  `db:"ringing_at" json:"ringingAt,omitempty"`
	AnsweredAt   int64  `db:"answered_at" json:"answeredAt,omitempty"`
	EndedAt      int64  `db:"ended_at" json:"endedAt,omitempty"`
	Room         string `db:"-" json:"room,omitempty"`
}

func loadPersonal(app core.App, id, owner string) (personalCall, error) {
	var row personalCall
	err := app.DB().Select("*").From("_nova_personal_calls").Where(dbx.NewExp(`id={:id} AND (caller={:owner} OR callee={:owner})`, dbx.Params{"id": id, "owner": owner})).One(&row)
	return row, err
}

func personalController(e *core.RequestEvent) (*callsController, error) {
	c, _ := e.App.Store().Get(callsStoreKey).(*callsController)
	if c == nil || e.HasSuperuserAuth() || !c.personalCollections[e.Auth.Collection().Id] {
		return nil, e.NotFoundError("Personal Calls are not available.", nil)
	}
	return c, nil
}

func bindPersonalCalls(auth *router.RouterGroup[*core.RequestEvent]) {
	group := auth.Group("/personal")
	group.POST("", createPersonal)
	group.GET("", listPersonal).Bind(SkipSuccessActivityLog())
	group.GET("/events", personalEvents).Bind(SkipSuccessActivityLog())
	group.POST("/{id}/actions", updatePersonal)
}

func listPersonal(e *core.RequestEvent) error {
	if _, err := personalController(e); err != nil {
		return err
	}
	rows := make([]personalCall, 0)
	owner := callIdentity(e.Auth)
	q := e.App.DB().Select("*").From("_nova_personal_calls").Where(dbx.NewExp(`(caller={:owner} OR callee={:owner})`, dbx.Params{"owner": owner})).OrderBy("created DESC", "id DESC").Limit(100)
	if e.Request.URL.Query().Get("history") == "1" {
		q.AndWhere(dbx.HashExp{"state": "ended"})
	}
	if err := q.All(&rows); err != nil {
		return e.InternalServerError("Could not read call history.", err)
	}
	for i := range rows {
		if rows[i].State == "answered" {
			rows[i].Room = "p-" + rows[i].ID
		}
	}
	return e.JSON(http.StatusOK, rows)
}

func createPersonal(e *core.RequestEvent) error {
	c, err := personalController(e)
	if err != nil {
		return err
	}
	var input struct {
		Callee string `json:"callee"`
		Mode   string `json:"mode"`
		Device string `json:"device"`
	}
	if decodeCallJSON(e, &input) != nil || input.Mode != "voice" && input.Mode != "video" || len(input.Callee) > 160 {
		return e.BadRequestError("Set a valid callee, device and call mode.", nil)
	}
	collection, account, ok := strings.Cut(input.Callee, ":")
	device := personalDevice(input.Device)
	owner := callIdentity(e.Auth)
	if !ok || device == "" || input.Callee == owner {
		return e.BadRequestError("Set a valid callee, device and call mode.", nil)
	}
	// Do not expose or enable invitations to another application's auth
	// collection. A caller must know the destination's existing record ID.
	if collection != e.Auth.Collection().Id || account == "" || strings.Contains(account, ":") {
		return e.NotFoundError("Destination unavailable.", nil)
	}
	var raw [16]byte
	rand.Read(raw[:])
	id := hex.EncodeToString(raw[:])
	now := time.Now()
	row := personalCall{ID: id, Caller: owner, Callee: input.Callee, CallerDevice: device, Mode: input.Mode, State: "pending", Created: now.Unix(), Deadline: now.Add(personalTTL).Unix()}
	c.mu.Lock()
	err = e.App.RunInTransaction(func(tx core.App) error {
		if _, err := tx.FindRecordById(collection, account); errors.Is(err, sql.ErrNoRows) {
			return e.NotFoundError("Destination unavailable.", nil)
		} else if err != nil {
			return err
		}
		var recent int
		if err := tx.DB().NewQuery(`SELECT count(*) FROM _nova_personal_calls WHERE caller={:owner} AND created>{:cutoff}`).Bind(dbx.Params{"owner": owner, "cutoff": now.Add(-time.Minute).Unix()}).Row(&recent); err != nil {
			return err
		}
		if recent >= 5 {
			return e.TooManyRequestsError("Personal call invite limit reached.", nil)
		}
		var callerBusy int
		if err := tx.DB().NewQuery(`SELECT count(*) FROM _nova_personal_calls WHERE (caller={:owner} AND state<>'ended' OR callee={:owner} AND state='answered') AND deadline>{:now}`).Bind(dbx.Params{"owner": owner, "now": now.Unix()}).Row(&callerBusy); err != nil {
			return err
		}
		if callerBusy > 0 {
			return router.NewApiError(http.StatusConflict, "Finish your current personal call first.", nil)
		}
		var calleeBusy int
		if err := tx.DB().NewQuery(`SELECT count(*) FROM _nova_personal_calls WHERE (caller={:owner} OR callee={:owner}) AND state='answered' AND deadline>{:now}`).Bind(dbx.Params{"owner": row.Callee, "now": now.Unix()}).Row(&calleeBusy); err != nil {
			return err
		}
		var incoming int
		if err := tx.DB().NewQuery(`SELECT count(*) FROM _nova_personal_calls WHERE callee={:owner} AND state IN ('pending','ringing') AND deadline>{:now}`).Bind(dbx.Params{"owner": row.Callee, "now": now.Unix()}).Row(&incoming); err != nil {
			return err
		}
		if calleeBusy > 0 || incoming >= 3 {
			row.State, row.Reason, row.EndedAt = "ended", "busy", now.Unix()
		}
		_, err := tx.DB().Insert("_nova_personal_calls", dbx.Params{"id": row.ID, "caller": row.Caller, "callee": row.Callee, "caller_device": row.CallerDevice, "mode": row.Mode, "state": row.State, "reason": row.Reason, "created": row.Created, "deadline": row.Deadline, "ended_at": row.EndedAt}).Execute()
		return err
	})
	c.mu.Unlock()
	if err != nil {
		return err
	}
	c.personalNotice(row)
	return e.JSON(http.StatusCreated, row)
}

func updatePersonal(e *core.RequestEvent) error {
	c, err := personalController(e)
	if err != nil {
		return err
	}
	var input struct {
		Action string `json:"action"`
		Device string `json:"device"`
	}
	id, owner := e.Request.PathValue("id"), callIdentity(e.Auth)
	if !personalKey.MatchString(id) {
		return e.NotFoundError("Call not found.", nil)
	}
	if decodeCallJSON(e, &input) != nil {
		return e.BadRequestError("Invalid call action.", nil)
	}
	device := personalDevice(input.Device)
	if device == "" {
		return e.BadRequestError("Missing call device.", nil)
	}
	c.mu.Lock()
	var row personalCall
	changed := false
	now := time.Now().Unix()
	err = e.App.RunInTransaction(func(tx core.App) error {
		var err error
		row, err = loadPersonal(tx, id, owner)
		if errors.Is(err, sql.ErrNoRows) {
			return e.NotFoundError("Call not found.", nil)
		}
		if err != nil {
			return err
		}
		if row.State == "ended" {
			return router.NewApiError(http.StatusConflict, "Call already ended.", nil)
		}
		isCaller := owner == row.Caller
		allowedDevice := isCaller && device == row.CallerDevice || !isCaller && device == row.AnswerDevice
		if now >= row.Deadline {
			expirePersonal(&row, now)
		} else {
			switch input.Action {
			case "ring":
				if isCaller || row.State != "pending" && row.State != "ringing" {
					break
				}
				if row.State == "ringing" {
					return nil
				}
				row.State, row.RingingAt = "ringing", now
				changed = true
			case "answer":
				if isCaller || row.State != "pending" && row.State != "ringing" {
					break
				}
				var busy int
				if err := tx.DB().NewQuery(`SELECT count(*) FROM _nova_personal_calls WHERE id<>{:id} AND state='answered' AND deadline>{:now} AND (caller IN ({:caller},{:callee}) OR callee IN ({:caller},{:callee}))`).Bind(dbx.Params{"id": id, "caller": row.Caller, "callee": row.Callee, "now": now}).Row(&busy); err != nil {
					return err
				}
				if busy != 0 {
					row.finish("busy", now)
					changed = true
					break
				}
				row.State, row.AnswerDevice, row.AnsweredAt, row.Deadline, row.Room = "answered", device, now, now+int64(personalMaxDuration/time.Second), "p-"+id
				members, _ := json.Marshal([]string{row.Caller, row.Callee})
				if _, err := tx.DB().Insert("_nova_call_rooms", dbx.Params{"id": row.Room, "name": "Personal Call", "members": string(members)}).Execute(); err != nil {
					return err
				}
				changed = true
			case "decline":
				if !isCaller && (row.State == "pending" || row.State == "ringing") {
					row.finish("declined", now)
					changed = true
				}
			case "cancel":
				if isCaller && allowedDevice && (row.State == "pending" || row.State == "ringing") {
					row.finish("canceled", now)
					changed = true
				}
			case "end":
				if allowedDevice && row.State == "answered" {
					row.finish("hangup", now)
					changed = true
				}
			}
			if !changed {
				return router.NewApiError(http.StatusConflict, "Call action is no longer available on this device.", nil)
			}
		}
		changed = true
		return savePersonal(tx, row)
	})
	if err == nil && changed && row.State == "ended" {
		c.media.Evict("p-"+row.ID, nil)
	}
	c.mu.Unlock()
	if err != nil {
		return err
	}
	if changed {
		c.personalNotice(row)
	}
	return e.JSON(http.StatusOK, row)
}

func (c *personalCall) finish(reason string, now int64) {
	c.State, c.Reason, c.EndedAt, c.Room = "ended", reason, now, ""
}
func expirePersonal(row *personalCall, now int64) {
	switch row.State {
	case "ringing":
		row.finish("no_answer", now)
	case "answered":
		row.finish("duration_limit", now)
	default:
		row.finish("expired", now)
	}
}
func savePersonal(tx core.App, row personalCall) error {
	_, err := tx.DB().Update("_nova_personal_calls", dbx.Params{"state": row.State, "reason": row.Reason, "answer_device": row.AnswerDevice, "ringing_at": row.RingingAt, "answered_at": row.AnsweredAt, "ended_at": row.EndedAt, "deadline": row.Deadline}, dbx.HashExp{"id": row.ID}).Execute()
	if err != nil {
		return err
	}
	if row.State == "ended" {
		_, err = tx.DB().Delete("_nova_call_rooms", dbx.HashExp{"id": "p-" + row.ID}).Execute()
	}
	return err
}

func (c *callsController) reapPersonal(ctx context.Context, app core.App) {
	pulse := time.NewTicker(5 * time.Second)
	defer pulse.Stop()
	historyPulse := time.NewTicker(time.Hour)
	defer historyPulse.Stop()
	prune := func(now time.Time) {
		_, err := app.DB().Delete("_nova_personal_calls", dbx.NewExp(`state='ended' AND ended_at<{:cutoff}`, dbx.Params{"cutoff": now.Add(-personalRetention).Unix()})).Execute()
		if err != nil && ctx.Err() == nil {
			app.Logger().Error("Calls history cleanup failed", "error", err)
		}
	}
	prune(time.Now())
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-historyPulse.C:
			prune(now)
		case t := <-pulse.C:
			var expired []personalCall
			// Read the deadline index before taking a write transaction. On a
			// phone with no invites this is a short bounded index check.
			if err := app.DB().Select("*").From("_nova_personal_calls").Where(dbx.NewExp(`state<>'ended' AND deadline<={:now}`, dbx.Params{"now": t.Unix()})).Limit(128).All(&expired); err != nil || len(expired) == 0 {
				continue
			}
			c.mu.Lock()
			ended := make([]personalCall, 0, len(expired))
			err := app.RunInTransaction(func(tx core.App) error {
				for _, prior := range expired {
					row, err := loadPersonal(tx, prior.ID, prior.Caller)
					if errors.Is(err, sql.ErrNoRows) {
						continue
					}
					if err != nil {
						return err
					}
					if row.State == "ended" || row.Deadline > t.Unix() {
						continue
					}
					expirePersonal(&row, t.Unix())
					if err := savePersonal(tx, row); err != nil {
						return err
					}
					ended = append(ended, row)
				}
				return nil
			})
			if err == nil {
				for _, row := range ended {
					c.media.Evict("p-"+row.ID, nil)
				}
			}
			c.mu.Unlock()
			if err == nil {
				for _, row := range ended {
					c.personalNotice(row)
				}
			}
		}
	}
}

func (c *callsController) personalNotice(row personalCall) {
	c.noticeMu.Lock()
	defer c.noticeMu.Unlock()
	for _, id := range []string{row.Caller, row.Callee} {
		for ch := range c.notices[id] {
			select {
			case ch <- struct{}{}:
			default:
			}
		}
	}
}

func personalEvents(e *core.RequestEvent) error {
	c, err := personalController(e)
	if err != nil {
		return err
	}
	owner := callIdentity(e.Auth)
	ch := make(chan struct{}, 1)
	c.noticeMu.Lock()
	if c.noticeCount >= 128 || len(c.notices[owner]) >= 4 {
		c.noticeMu.Unlock()
		return e.TooManyRequestsError("Call event stream capacity reached.", nil)
	}
	if c.notices[owner] == nil {
		c.notices[owner] = make(map[chan struct{}]struct{})
	}
	c.notices[owner][ch] = struct{}{}
	c.noticeCount++
	c.noticeMu.Unlock()
	defer func() {
		c.noticeMu.Lock()
		defer c.noticeMu.Unlock()
		delete(c.notices[owner], ch)
		if len(c.notices[owner]) == 0 {
			delete(c.notices, owner)
		}
		c.noticeCount--
	}()
	e.Response.Header().Set("Content-Type", "text/event-stream")
	e.Response.Header().Set("X-Accel-Buffering", "no")
	rc := http.NewResponseController(e.Response)
	write := func(v string) error {
		_ = rc.SetWriteDeadline(time.Now().Add(3 * time.Second))
		if _, err := fmt.Fprint(e.Response, v); err != nil {
			return err
		}
		return rc.Flush()
	}
	if err := write("data: changed\n\n"); err != nil {
		return nil
	}
	stop := time.NewTimer(55 * time.Second)
	defer stop.Stop()
	pulse := time.NewTicker(18 * time.Second)
	defer pulse.Stop()
	for {
		select {
		case <-c.ctx.Done():
			return nil
		case <-e.Request.Context().Done():
			return nil
		case <-stop.C:
			return nil
		case <-pulse.C:
			if write(": keepalive\n\n") != nil {
				return nil
			}
		case <-ch:
			if write("data: changed\n\n") != nil {
				return nil
			}
		}
	}
}
