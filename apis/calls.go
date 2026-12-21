package apis

import (
	"context"
	"database/sql"
	_ "embed"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/pocketbase/dbx"
	validation "github.com/pocketbase/ozzo-validation/v4"
	"github.com/segz7448/novabase/core"
	"github.com/segz7448/novabase/tools/calls"
	"github.com/segz7448/novabase/tools/router"
)

//go:embed callclient/novabase-calls.mjs
var callsClient []byte

//go:embed callclient/e2ee.mjs
var callsE2EE []byte

//go:embed callclient/e2ee-sframe.mjs
var callsSFrame []byte

//go:embed callclient/e2ee-worker.mjs
var callsE2EEWorker []byte

const callsStoreKey = "novabase.nativeCalls"

var callRoomID = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,63}$`)

type callsController struct {
	personalCollections map[string]bool
	ctx                 context.Context
	noticeMu            sync.Mutex
	notices             map[string]map[chan struct{}]struct{}
	noticeCount         int
	media               *calls.Pool
	mu                  sync.RWMutex // coordinates room edits with membership checks for joining
}

// StartCalls enables signaling and starts native media listeners for this app.
// An embedding app may call it before NewRouter and must close the returned function.
func StartCalls(app core.App, cfg calls.Config) (func(), error) {
	media, err := calls.NewPool(cfg)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithCancel(context.Background())
	controller := &callsController{media: media, ctx: ctx, notices: make(map[string]map[chan struct{}]struct{}), personalCollections: make(map[string]bool)}
	for _, id := range cfg.PersonalCollections {
		controller.personalCollections[id] = true
	}
	if found := app.Store().GetOrSet(callsStoreKey, func() any { return controller }); found != controller {
		cancel()
		media.Close()
		return nil, errors.New("calls service is already running")
	}
	go controller.reapPersonal(ctx, app)
	go controller.persistCallAudit(ctx, app)
	return sync.OnceFunc(func() {
		cancel()
		media.Close()
		app.Store().Remove(callsStoreKey)
	}), nil
}

func bindCallsAPI(app core.App, rg *router.RouterGroup[*core.RequestEvent]) {
	bindCallAccountDeletion(app)
	sub := rg.Group("/calls")
	sub.GET("/client.mjs", func(e *core.RequestEvent) error {
		e.Response.Header().Set("Cache-Control", "public, max-age=3600")
		return e.Blob(http.StatusOK, "text/javascript; charset=utf-8", callsClient)
	}).Bind(SkipSuccessActivityLog())
	for path, script := range map[string][]byte{"/e2ee.mjs": callsE2EE, "/e2ee-sframe.mjs": callsSFrame, "/e2ee-worker.mjs": callsE2EEWorker} {
		sub.GET(path, func(e *core.RequestEvent) error {
			e.Response.Header().Set("Cache-Control", "no-cache")
			e.Response.Header().Set("X-Content-Type-Options", "nosniff")
			return e.Blob(http.StatusOK, "text/javascript; charset=utf-8", script)
		}).Bind(SkipSuccessActivityLog())
	}

	auth := sub.Group("").Bind(RequireAuth(), BodyLimit(64<<10)).BindFunc(func(e *core.RequestEvent) error {
		e.Response.Header().Set("Cache-Control", "no-store")
		return e.Next()
	})
	admin := auth.Group("/admin").Bind(RequireSuperuserAuth())
	admin.GET("/status", func(e *core.RequestEvent) error {
		controller, ok := app.Store().Get(callsStoreKey).(*callsController)
		if !ok {
			return e.JSON(200, map[string]any{"enabled": false})
		}
		status := controller.media.Status()
		return e.JSON(200, map[string]any{"enabled": true, "routeState": status.RouteState, "mediaAddress": status.MediaAddress, "mediaAddresses": status.MediaAddresses, "roomCapacity": calls.MaxRoomParticipants, "personalEnabled": len(controller.personalCollections) > 0, "stats": status.Stats, "relayRoutes": status.Routes, "routeGeneration": status.Generation, "deviceGuard": status.Guard, "auditDropped": status.AuditDropped})
	}).Bind(SkipSuccessActivityLog())
	admin.GET("/relay-audit", listCallsAudit).Bind(SkipSuccessActivityLog())
	admin.GET("/rooms", listCallRooms).Bind(SkipSuccessActivityLog())
	admin.GET("/rooms/{room}/stats", func(e *core.RequestEvent) error {
		controller, _ := app.Store().Get(callsStoreKey).(*callsController)
		id := e.Request.PathValue("room")
		if controller == nil || !callRoomID.MatchString(id) {
			return e.NotFoundError("Call room stats unavailable.", nil)
		}
		var room string
		if err := e.App.DB().Select("id").From("_nova_call_rooms").Where(dbx.HashExp{"id": id}).Row(&room); err != nil {
			return e.NotFoundError("Call room stats unavailable.", nil)
		}
		return e.JSON(http.StatusOK, controller.media.Selected().RoomStats(room))
	}).Bind(SkipSuccessActivityLog())
	admin.PUT("/rooms/{room}", putCallRoom)
	admin.DELETE("/rooms/{room}", deleteCallRoom)

	bindPersonalCalls(auth)
	auth.GET("/rooms", listCallRooms).Bind(SkipSuccessActivityLog())
	room := auth.Group("/rooms/{room}")
	room.POST("/sessions", withCallRoom(func(e *core.RequestEvent, c *callsController, room, owner string) error {
		name := strings.TrimSpace(e.Auth.GetString("name"))
		if name == "" {
			name = "Participant"
		}
		runes := []rune(name)
		if len(runes) > 64 {
			name = string(runes[:64])
		}
		personal := false
		protected := false
		if isPersonalRoom(room) {
			row, err := loadPersonal(e.App, room[2:], owner)
			if err != nil && !errors.Is(err, sql.ErrNoRows) {
				return e.InternalServerError("Could not check personal call access.", err)
			}
			personal = err == nil
			if personal {
				var input struct {
					Device string `json:"device"`
				}
				if decodeCallJSON(e, &input) != nil {
					return e.NotFoundError("Personal call not available on this device.", nil)
				}
				device := personalDevice(input.Device)
				if row.State != "answered" || row.Deadline <= time.Now().Unix() || !c.personalCollections[e.Auth.Collection().Id] || device == "" || !(owner == row.Caller && device == row.CallerDevice || owner == row.Callee && device == row.AnswerDevice) {
					return e.NotFoundError("Personal call not available on this device.", nil)
				}
			}
		} else {
			var input struct {
				MediaEncryption string `json:"mediaEncryption"`
			}
			if err := decodeCallJSON(e, &input); err != nil && !errors.Is(err, io.EOF) || input.MediaEncryption != "" && input.MediaEncryption != "sframe" {
				return e.BadRequestError("Invalid call media policy.", nil)
			}
			var members int
			if err := e.App.DB().NewQuery(`SELECT require_e2ee, json_array_length(members) FROM _nova_call_rooms WHERE id={:id}`).Bind(dbx.Params{"id": room}).Row(&protected, &members); err != nil {
				return e.InternalServerError("Could not check call media policy.", err)
			}
			if protected != (input.MediaEncryption == "sframe") || protected && members != 2 {
				return router.NewApiError(http.StatusConflict, "The requested media protection does not match this room. No fallback was selected.", validation.Errors{"reason": validation.NewError("e2ee_policy", "The room requires a different media protection mode.")})
			}
		}
		ticket, err := c.media.Join(room, owner, name, personal || protected)
		if err != nil {
			return callError(e, err)
		}
		return e.JSON(http.StatusCreated, ticket)
	}, true))
	session := room.Group("/sessions/{session}")
	session.GET("/roster", withCallRoom(func(e *core.RequestEvent, c *callsController, room, owner string) error {
		list, err := c.media.Selected().Roster(room, owner, e.Request.PathValue("session"))
		if err != nil {
			return callError(e, err)
		}
		return e.JSON(http.StatusOK, list)
	}, false)).Bind(SkipSuccessActivityLog())
	session.GET("/roster/events", withCallRoom(callRosterEvents, false)).Bind(SkipSuccessActivityLog())
	session.DELETE("", withCallRoom(func(e *core.RequestEvent, c *callsController, room, owner string) error {
		if err := c.media.Selected().Leave(room, owner, e.Request.PathValue("session")); err != nil {
			return callError(e, err)
		}
		return e.NoContent(http.StatusNoContent)
	}, false))
	session.POST("/ice", withCallRoom(func(e *core.RequestEvent, c *callsController, room, owner string) error {
		ticket, err := c.media.Selected().RefreshTicket(room, owner, e.Request.PathValue("session"))
		if err != nil {
			return callError(e, err)
		}
		return e.JSON(http.StatusOK, ticket)
	}, false)).Bind(SkipSuccessActivityLog())
	session.POST("/publish", withCallRoom(negotiateCall(false), false)).Bind(SkipSuccessActivityLog())
	session.POST("/subscribe/{source}", withCallRoom(negotiateCall(true), false)).Bind(SkipSuccessActivityLog())
	session.POST("/publish/restart", withCallRoom(restartCall(false), false)).Bind(SkipSuccessActivityLog())
	session.POST("/subscribe/{source}/restart", withCallRoom(restartCall(true), false)).Bind(SkipSuccessActivityLog())
	session.DELETE("/publish", withCallRoom(func(e *core.RequestEvent, c *callsController, room, owner string) error {
		if err := c.media.Selected().Unpublish(room, owner, e.Request.PathValue("session")); err != nil {
			return callError(e, err)
		}
		return e.NoContent(http.StatusNoContent)
	}, false)).Bind(SkipSuccessActivityLog())
	session.DELETE("/subscribe/{source}", withCallRoom(func(e *core.RequestEvent, c *callsController, room, owner string) error {
		if err := c.media.Selected().Unsubscribe(room, owner, e.Request.PathValue("session"), e.Request.PathValue("source")); err != nil {
			return callError(e, err)
		}
		return e.NoContent(http.StatusNoContent)
	}, false)).Bind(SkipSuccessActivityLog())
}

type callRoomRow struct {
	ID          string   `db:"id" json:"id"`
	Name        string   `db:"name" json:"name"`
	MembersJSON string   `db:"members" json:"-"`
	Members     []string `db:"-" json:"members,omitempty"`
	RequireE2EE bool     `db:"require_e2ee" json:"requireE2EE,omitempty"`
}

func callIdentity(r *core.Record) string { return r.Collection().Id + ":" + r.Id }

func listCallRooms(e *core.RequestEvent) error {
	rows := make([]callRoomRow, 0)
	q := e.App.DB().Select("id", "name", "members", "require_e2ee").From("_nova_call_rooms").OrderBy("name", "id")
	if !e.HasSuperuserAuth() {
		q.AndWhere(dbx.NewExp("EXISTS (SELECT 1 FROM json_each(_nova_call_rooms.members) AS member WHERE member.value={:identity})", dbx.Params{"identity": callIdentity(e.Auth)}))
	}
	if err := q.All(&rows); err != nil {
		return e.InternalServerError("Could not list call rooms.", err)
	}
	if e.HasSuperuserAuth() {
		for i := range rows {
			if err := json.Unmarshal([]byte(rows[i].MembersJSON), &rows[i].Members); err != nil {
				return e.InternalServerError("Could not read call room members.", err)
			}
		}
	}
	return e.JSON(http.StatusOK, rows)
}

func putCallRoom(e *core.RequestEvent) error {
	id := e.Request.PathValue("room")
	var input struct {
		Name        string   `json:"name"`
		Members     []string `json:"members"`
		RequireE2EE *bool    `json:"requireE2EE"`
	}
	if !callRoomID.MatchString(id) || isPersonalRoom(id) || decodeCallJSON(e, &input) != nil {
		return e.BadRequestError("Invalid call room identifier or body.", nil)
	}
	input.Name = strings.TrimSpace(input.Name)
	if input.Name == "" || utf8.RuneCountInString(input.Name) > 80 || len(input.Members) > 128 {
		return e.BadRequestError("Set a room name of 1-80 characters and at most 128 member identities.", nil)
	}
	controller, _ := e.App.Store().Get(callsStoreKey).(*callsController)
	if controller != nil {
		controller.mu.Lock()
		defer controller.mu.Unlock()
	}
	members := make([]string, 0, len(input.Members))
	keep := make(map[string]bool, len(input.Members)+1)
	var protected, disconnectAll bool
	err := e.App.RunInTransaction(func(tx core.App) error {
		var prior callRoomRow
		priorErr := tx.DB().Select("id", "name", "members", "require_e2ee").From("_nova_call_rooms").Where(dbx.HashExp{"id": id}).One(&prior)
		if priorErr != nil && !errors.Is(priorErr, sql.ErrNoRows) {
			return e.InternalServerError("Could not read existing call room policy.", priorErr)
		}
		protected = prior.RequireE2EE
		if input.RequireE2EE != nil {
			protected = *input.RequireE2EE
		}
		for _, entry := range input.Members {
			collection, id, ok := strings.Cut(entry, ":")
			if !ok || collection == "" || id == "" || len(entry) > 160 || strings.Contains(id, ":") {
				return e.BadRequestError("Members must be auth collection ID and record ID pairs separated by a colon.", nil)
			}
			model, err := tx.FindCollectionByNameOrId(collection)
			if err != nil || !model.IsAuth() || model.Id != collection {
				return e.BadRequestError("A member's auth collection ID does not exist.", nil)
			}
			member, err := tx.FindRecordById(model, id)
			if errors.Is(err, sql.ErrNoRows) {
				return e.BadRequestError("A call room member does not exist.", nil)
			}
			if err != nil {
				return e.InternalServerError("Could not check a call room member.", err)
			}
			key := callIdentity(member)
			if !keep[key] {
				members = append(members, key)
				keep[key] = true
			}
		}
		if protected && len(members) != 2 {
			return e.BadRequestError("A protected room must have exactly two distinct members.", nil)
		}
		slices.Sort(members)
		encoded, err := json.Marshal(members)
		if err != nil {
			return e.InternalServerError("Could not save call room members.", err)
		}
		disconnectAll = priorErr == nil && (protected != prior.RequireE2EE || protected && string(encoded) != prior.MembersJSON)
		const upsert = `INSERT INTO _nova_call_rooms (id, name, members, require_e2ee)
			SELECT {:id},{:name},{:members},{:protected} WHERE (SELECT count(*) FROM _nova_call_rooms) < 512 OR EXISTS (SELECT 1 FROM _nova_call_rooms WHERE id={:id})
			ON CONFLICT(id) DO UPDATE SET name=excluded.name, members=excluded.members, require_e2ee=excluded.require_e2ee`
		result, err := tx.DB().NewQuery(upsert).Bind(dbx.Params{"id": id, "name": input.Name, "members": string(encoded), "protected": protected}).Execute()
		if err != nil {
			return e.InternalServerError("Could not save call room.", err)
		}
		if n, err := result.RowsAffected(); err != nil || n != 1 {
			return router.NewApiError(http.StatusConflict, "Call room limit reached.", nil)
		}
		return nil
	})
	if err != nil {
		return err
	}
	if controller != nil {
		// Superusers can configure rooms, but must be invited explicitly to join them.
		if disconnectAll {
			keep = nil
		}
		controller.media.Evict(id, keep)
	}
	return e.JSON(http.StatusOK, callRoomRow{ID: id, Name: input.Name, Members: members, RequireE2EE: protected})
}

func deleteCallRoom(e *core.RequestEvent) error {
	id := e.Request.PathValue("room")
	if !callRoomID.MatchString(id) || isPersonalRoom(id) {
		return e.NotFoundError("Call room not found.", nil)
	}
	controller, _ := e.App.Store().Get(callsStoreKey).(*callsController)
	if controller != nil {
		controller.mu.Lock()
		defer controller.mu.Unlock()
	}
	result, err := e.App.DB().Delete("_nova_call_rooms", dbx.HashExp{"id": id}).Execute()
	if err != nil {
		return e.InternalServerError("Could not delete call room.", err)
	}
	if n, err := result.RowsAffected(); err != nil || n != 1 {
		return e.NotFoundError("Call room not found.", nil)
	}
	if controller != nil {
		controller.media.Evict(id, nil)
	}
	return e.NoContent(http.StatusNoContent)
}

func withCallRoom(fn func(*core.RequestEvent, *callsController, string, string) error, holdMembership bool) func(*core.RequestEvent) error {
	return func(e *core.RequestEvent) error {
		id, owner := e.Request.PathValue("room"), callIdentity(e.Auth)
		if !callRoomID.MatchString(id) {
			return e.NotFoundError("Call room not found.", nil)
		}
		controller, _ := e.App.Store().Get(callsStoreKey).(*callsController)
		if controller == nil {
			return router.NewApiError(http.StatusServiceUnavailable, "Calls are disabled on this server.", nil)
		}
		if holdMembership {
			controller.mu.RLock()
			defer controller.mu.RUnlock()
		}
		var exists string
		err := e.App.DB().NewQuery(`SELECT id FROM _nova_call_rooms WHERE id={:room}
			AND EXISTS (SELECT 1 FROM json_each(_nova_call_rooms.members) AS member WHERE member.value={:identity})`).
			Bind(dbx.Params{"room": id, "identity": owner}).Row(&exists)
		if errors.Is(err, sql.ErrNoRows) {
			return e.NotFoundError("Call room not found.", nil)
		}
		if err != nil {
			return e.InternalServerError("Could not check call room access.", err)
		}
		return fn(e, controller, id, owner)
	}
}

func negotiateCall(subscribe bool) func(*core.RequestEvent, *callsController, string, string) error {
	return func(e *core.RequestEvent, c *callsController, room, owner string) error {
		var input struct {
			SDP         string `json:"sdp"`
			Publication string `json:"publication"`
			Quality     string `json:"quality"`
		}
		if err := decodeCallJSON(e, &input); err != nil {
			return e.BadRequestError("Invalid call offer body.", nil)
		}
		ctx, id := e.Request.Context(), e.Request.PathValue("session")
		if subscribe {
			a, err := c.media.Selected().Subscribe(ctx, room, owner, id, e.Request.PathValue("source"), input.Publication, input.SDP, input.Quality)
			if err != nil {
				return callError(e, err)
			}
			return e.JSON(http.StatusOK, a)
		}
		a, err := c.media.Selected().Publish(ctx, room, owner, id, input.SDP)
		if err != nil {
			return callError(e, err)
		}
		return e.JSON(http.StatusOK, a)
	}
}

func restartCall(subscribe bool) func(*core.RequestEvent, *callsController, string, string) error {
	return func(e *core.RequestEvent, c *callsController, room, owner string) error {
		var input struct {
			SDP         string `json:"sdp"`
			Publication string `json:"publication"`
		}
		if err := decodeCallJSON(e, &input); err != nil {
			return e.BadRequestError("Invalid ICE restart offer.", nil)
		}
		source := ""
		if subscribe {
			source = e.Request.PathValue("source")
		}
		answer, err := c.media.Selected().Restart(e.Request.Context(), room, owner, e.Request.PathValue("session"), source, input.Publication, input.SDP)
		if err != nil {
			return callError(e, err)
		}
		return e.JSON(http.StatusOK, answer)
	}
}

func decodeCallJSON(e *core.RequestEvent, out any) error {
	d := json.NewDecoder(e.Request.Body)
	d.DisallowUnknownFields()
	if err := d.Decode(out); err != nil {
		return err
	}
	if err := d.Decode(new(any)); err != io.EOF {
		return errors.New("expected one JSON object")
	}
	return nil
}

func callError(e *core.RequestEvent, err error) error {
	switch {
	case errors.Is(err, calls.ErrDeviceGuard):
		return router.NewApiError(http.StatusServiceUnavailable, "The Calls device is protecting its resources. Try later.", map[string]any{"reason": "device_protection"})
	case errors.Is(err, calls.ErrMediaUnavailable):
		return router.NewApiError(http.StatusServiceUnavailable, "No reachable NovaBase media route is configured. Use the existing fallback if available.", nil)
	case errors.Is(err, calls.ErrMissing):
		return e.NotFoundError("Call session or publication not found.", nil)
	case errors.Is(err, calls.ErrCapacity):
		return e.TooManyRequestsError("Call capacity reached.", nil)
	case errors.Is(err, calls.ErrBusy):
		return router.NewApiError(http.StatusConflict, "Call negotiation already in progress. Try again shortly.", nil)
	case errors.Is(err, calls.ErrOffer):
		return e.BadRequestError("Invalid WebRTC media offer.", nil)
	default:
		return e.InternalServerError("Call signaling failed.", err)
	}
}
