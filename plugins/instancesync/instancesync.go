// Package instancesync connects enrolled NovaBase application instances
// with Turbo Engine X100 transactional CDC windows. Configuration is opt-in.
package instancesync

import (
	"context"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/segz7448/novabase/apis"
	"github.com/segz7448/novabase/core"
	"github.com/segz7448/novabase/plugins/cdc"
	"github.com/segz7448/novabase/plugins/instancesync/internal/causal"
	"github.com/segz7448/novabase/plugins/instancesync/internal/inbox"
	"github.com/segz7448/novabase/plugins/instancesync/internal/pair"
	"github.com/segz7448/novabase/plugins/instancesync/internal/records"
	"github.com/segz7448/novabase/plugins/instancesync/internal/wire"
	"github.com/segz7448/novabase/tools/hook"
)

type Config struct {
	Node             string              `json:"node"`
	Epoch            string              `json:"epoch"`
	Slot             uint8               `json:"slot"`
	Peer             string              `json:"peer"`
	PeerEpoch        string              `json:"peerEpoch"`
	PeerOrigin       string              `json:"peerOrigin"`
	BaselineDigest   string              `json:"baselineDigest"`
	Collections      map[string][]string `json:"collections"` // stable collection IDs
	InboundTokenEnv  string              `json:"inboundTokenEnv"`
	OutboundTokenEnv string              `json:"outboundTokenEnv"`
	Members          []pair.Member       `json:"members,omitempty"`
	Links            map[uint8]Link      `json:"links,omitempty"`
	Failover         bool                `json:"failover,omitempty"`
	// CRDT names fields whose concurrent edits combine instead of conflicting.
	CRDT map[string]map[string]string `json:"crdt,omitempty"` // collection ID, field, kind
}

// Link describes one authenticated direct connection to the hub or a spoke.
type Link struct {
	Origin           string `json:"origin"`
	InboundTokenEnv  string `json:"inboundTokenEnv"`
	OutboundTokenEnv string `json:"outboundTokenEnv"`
}

var identityPattern = regexp.MustCompile(`^[a-zA-Z0-9_-]{16,100}$`)
var envPattern = regexp.MustCompile(`^[A-Z][A-Z0-9_]{0,79}$`)

func LoadConfig(path string) (Config, error) {
	f, err := os.Open(path)
	if err != nil {
		return Config{}, err
	}
	defer f.Close()
	meta, err := f.Stat()
	if err != nil {
		return Config{}, err
	}
	if !meta.Mode().IsRegular() || meta.Size() > 32<<10 {
		return Config{}, errors.New("instance sync config must be a regular file up to 32 KiB")
	}
	d := json.NewDecoder(io.LimitReader(f, (32<<10)+1))
	d.DisallowUnknownFields()
	var c Config
	if err := d.Decode(&c); err != nil {
		return Config{}, err
	}
	if err := d.Decode(new(any)); !errors.Is(err, io.EOF) {
		return Config{}, errors.New("configuration must contain one JSON object")
	}
	return c, c.validate()
}

func (c Config) validate() error {
	if c.Failover || len(c.Members) > 0 || len(c.Links) > 0 {
		return c.validateHub()
	}
	if c.Slot > 1 || c.Node == c.Peer || !identityPattern.MatchString(c.Node) || !identityPattern.MatchString(c.Epoch) || !identityPattern.MatchString(c.Peer) || !identityPattern.MatchString(c.PeerEpoch) || len(c.Collections) == 0 || len(c.Collections) > 64 {
		return errors.New("invalid instance sync identities or scope")
	}
	if c.InboundTokenEnv == c.OutboundTokenEnv || !envPattern.MatchString(c.InboundTokenEnv) || !envPattern.MatchString(c.OutboundTokenEnv) {
		return errors.New("use separate credential environment variables for each replication direction")
	}
	return nil
}

func (c Config) validateHub() error {
	if len(c.Members) < 3 || len(c.Members) > causal.MaxReplicas || int(c.Slot) >= causal.MaxReplicas || (!c.Failover && int(c.Slot) >= len(c.Members)) || len(c.Collections) == 0 || len(c.Collections) > 64 {
		return errors.New("invalid hub membership or scope")
	}
	if c.Peer != "" || c.PeerEpoch != "" || c.PeerOrigin != "" || c.InboundTokenEnv != "" || c.OutboundTokenEnv != "" {
		return errors.New("cannot combine pair and hub configuration")
	}
	// A member added while the group runs is not in the starting list.
	joining := int(c.Slot) >= len(c.Members) ||
		c.Failover && c.Slot >= voterCount && c.Members[c.Slot] != (pair.Member{Node: c.Node, Epoch: c.Epoch})
	if joining && (!identityPattern.MatchString(c.Node) || !identityPattern.MatchString(c.Epoch)) {
		return errors.New("invalid joining member identity")
	}
	if !joining && c.Members[c.Slot] != (pair.Member{Node: c.Node, Epoch: c.Epoch}) {
		return errors.New("local identity must match the assigned hub slot")
	}
	seen := map[string]bool{}
	used := map[string]bool{}
	expected := 0
	for i, m := range c.Members {
		if !identityPattern.MatchString(m.Node) || !identityPattern.MatchString(m.Epoch) || seen[m.Node] {
			return errors.New("invalid or duplicate hub member")
		}
		seen[m.Node] = true
		if i == int(c.Slot) || (!c.Failover && c.Slot != 0 && i != 0) || (c.Failover && c.Slot >= voterCount && i >= voterCount) {
			continue
		}
		expected++
		l, ok := c.Links[uint8(i)]
		if !ok || l.InboundTokenEnv == l.OutboundTokenEnv || !envPattern.MatchString(l.InboundTokenEnv) || !envPattern.MatchString(l.OutboundTokenEnv) || used[l.InboundTokenEnv] || used[l.OutboundTokenEnv] {
			return errors.New("each hub link needs two different credential environment variables")
		}
		used[l.InboundTokenEnv], used[l.OutboundTokenEnv] = true, true
	}
	// Voters may also carry links for free slots, ready for later members.
	if c.Failover && c.Slot < voterCount {
		for slot := len(c.Members); slot < causal.MaxReplicas; slot++ {
			l, ok := c.Links[uint8(slot)]
			if !ok {
				continue
			}
			expected++
			if l.InboundTokenEnv == l.OutboundTokenEnv || !envPattern.MatchString(l.InboundTokenEnv) || !envPattern.MatchString(l.OutboundTokenEnv) || used[l.InboundTokenEnv] || used[l.OutboundTokenEnv] {
				return errors.New("each hub link needs two different credential environment variables")
			}
			used[l.InboundTokenEnv], used[l.OutboundTokenEnv] = true, true
		}
	}
	if len(c.Links) != expected {
		return errors.New("unexpected links for the configured replication topology")
	}
	return nil
}

type linkedPeer struct {
	inbound func() string
	sender  *wire.Sender
}

type plugin struct {
	app     core.App
	config  Config
	pair    pair.Pair
	inbound func() string
	sender  *wire.Sender
	peers   map[uint8]linkedPeer
	elected *failoverRuntime
	mu      sync.Mutex
	cancel  context.CancelFunc
	done    chan struct{}
}

// Register sets up an opt-in pair. With no path, it creates no data tables or
// network endpoints. Secrets are read from the process environment by name.
func Register(app core.App, path string) error {
	return register(app, path, nil)
}

func register(app core.App, path string, transport http.RoundTripper) error {
	app.OnBackupRestore().Bind(&hook.Handler[*core.BackupEvent]{Priority: -9000, Func: func(e *core.BackupEvent) error {
		// Do not replay old counters under the same peer epoch, even when
		// the operator disabled the network config before attempting restore.
		if e.App.HasTable("_nb_instance_scope") {
			return errors.New("an enrolled instance must recover to a detached copy and a new pairing")
		}
		return e.Next()
	}})
	if path == "" {
		return nil
	}
	config, err := LoadConfig(path)
	if err != nil {
		return err
	}
	if b, err := hex.DecodeString(config.BaselineDigest); err != nil || len(b) != 32 {
		return errors.New("a verified baseline SHA-256 is required for instance sync")
	}
	p := &plugin{app: app, config: config}
	if config.Failover {
		p.elected, err = newFailoverRuntime(p, transport)
		if err != nil {
			return err
		}
	} else if len(config.Members) == 0 {
		p.inbound = func() string { return os.Getenv(config.InboundTokenEnv) }
		p.sender, err = wire.NewSender(config.PeerOrigin, func() string { return os.Getenv(config.OutboundTokenEnv) }, transport)
		if err != nil {
			return err
		}
		if err := wire.ValidateCredentials(p.inbound(), os.Getenv(config.OutboundTokenEnv)); err != nil {
			return err
		}
	} else {
		p.peers = make(map[uint8]linkedPeer, len(config.Links))
		used := map[string]bool{}
		for slot, l := range config.Links {
			in, out := os.Getenv(l.InboundTokenEnv), os.Getenv(l.OutboundTokenEnv)
			if err := wire.ValidateCredentials(in, out); err != nil {
				return err
			}
			if used[in] || used[out] {
				return errors.New("hub link credentials may not be reused")
			}
			used[in], used[out] = true, true
			sender, err := wire.NewHubSender(l.Origin, config.Slot, func() string { return os.Getenv(l.OutboundTokenEnv) }, transport)
			if err != nil {
				return err
			}
			p.peers[slot] = linkedPeer{func() string { return os.Getenv(l.InboundTokenEnv) }, sender}
		}
	}
	app.OnBootstrap().Bind(&hook.Handler[*core.BootstrapEvent]{Priority: -7000, Func: func(e *core.BootstrapEvent) error {
		if err := e.Next(); err != nil {
			return err
		}
		return p.bootstrap(e.App)
	}})
	app.OnServe().BindFunc(func(e *core.ServeEvent) error {
		if p.elected != nil {
			pending, err := pair.Joining(e.App)
			if err != nil {
				return err
			}
			if pending {
				return errors.New(`run "instance-sync catch-up CONFIG" before serving this new member`)
			}
		}
		if p.elected != nil {
			p.elected.routes(e)
		} else if len(p.peers) == 0 {
			e.Router.POST(wire.Path, p.receive)
		} else {
			e.Router.POST(wire.HubPath+"/{slot}", p.receiveHub)
		}
		admin := e.Router.Group("/api/novabase/instance-sync/v1/admin").Bind(apis.RequireSuperuserAuth())
		admin.GET("/conflicts/{collection}", p.conflicts)
		if p.elected != nil {
			admin.GET("/election", p.elected.status)
			admin.GET("/health", p.elected.health)
			admin.POST("/members", p.elected.members).Bind(apis.BodyLimit(1 << 10))
			admin.POST("/voters/replace", p.elected.replaceVoter).Bind(apis.BodyLimit(1 << 10))
		}
		admin.POST("/conflicts/{collection}/{record}", p.resolve).Bind(apis.BodyLimit(16 << 10))
		if err := e.Next(); err != nil {
			return err
		}
		if p.elected != nil {
			return p.elected.start()
		}
		p.start()
		return nil
	})
	app.OnTerminate().Bind(&hook.Handler[*core.TerminateEvent]{Priority: -7000, Func: func(e *core.TerminateEvent) error { p.stop(); return e.Next() }})
	app.OnBootstrapClear().Bind(&hook.Handler[*core.BootstrapEvent]{Priority: -7000, Func: func(e *core.BootstrapEvent) error { p.stop(); return e.Next() }})
	core.EnableScopedAtomicRecordWrites(app, func(record *core.Record) bool {
		for _, name := range config.Collections[record.Collection().Id] {
			if _, ok := record.Collection().Fields.GetByName(name).(*core.FileField); ok {
				return true
			}
		}
		return false
	})
	archive := func(e *core.RecordEvent) error {
		if err := pair.ArchiveUploads(e.App, e.Record, config.Collections[e.Record.Collection().Id]); err != nil {
			return err
		}
		return e.Next()
	}
	// Freeze and archive inputs inside the SQL transaction before NovaBase's
	// storage interceptor saves them (priority 99).
	app.OnRecordCreateExecute().Bind(&hook.Handler[*core.RecordEvent]{Priority: 80, Func: archive})
	app.OnRecordUpdateExecute().Bind(&hook.Handler[*core.RecordEvent]{Priority: 80, Func: archive})
	core.AddSchemaGuard(app, core.SchemaGuard{Before: func(tx core.App, c *core.Collection) error {
		if _, selected := config.Collections[c.Id]; !selected || !tx.HasTable("_nb_instance_scope") {
			return nil
		}
		return errors.New("deactivate and re-pair instance sync before changing this collection schema")
	}})
	app.OnCollectionDeleteExecute().Bind(&hook.Handler[*core.CollectionEvent]{Priority: -8000, Func: func(e *core.CollectionEvent) error {
		if _, selected := config.Collections[e.Collection.Id]; selected && e.App.HasTable("_nb_instance_scope") {
			return errors.New("deactivate and re-pair instance sync before deleting this collection")
		}
		return e.Next()
	}})
	return nil
}

func (p *plugin) bootstrap(app core.App) error {
	if !cdc.Enabled(app) {
		return errors.New("instance sync requires change data capture")
	}
	v, err := describe(app, p.config)
	if err != nil {
		return err
	}
	if err := v.ValidateBinding(app); err != nil {
		if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if _, err := v.Baseline(context.Background(), app, strings.ToLower(p.config.BaselineDigest)); err != nil {
			return err
		}
	}
	p.pair = v
	return nil
}

func describe(app core.App, c Config) (pair.Pair, error) {
	for id := range c.CRDT {
		if _, ok := c.Collections[id]; !ok {
			return pair.Pair{}, errors.New("conflict-free fields must belong to a synced collection")
		}
	}
	v := pair.Pair{LocalID: c.Node, Epoch: c.Epoch, Slot: c.Slot, RemoteID: c.Peer, RemoteEpoch: c.PeerEpoch, Scope: map[string]pair.Projection{}, BaselineDigest: strings.ToLower(c.BaselineDigest), Members: c.Members, Failover: c.Failover}
	for id, fields := range c.Collections {
		col, err := app.FindCollectionByNameOrId(id)
		if err != nil {
			return pair.Pair{}, err
		}
		if col.Id != id {
			return pair.Pair{}, errors.New("use stable collection IDs in instance sync configuration")
		}
		schema, err := cdc.SchemaID(app, col)
		if err != nil {
			return pair.Pair{}, err
		}
		keys := map[string]bool{}
		for _, field := range fields {
			if keys[field] {
				return pair.Pair{}, errors.New("duplicate field in instance sync scope")
			}
			keys[field] = true
		}
		kinds, err := describeKinds(col, keys, c.CRDT[id])
		if err != nil {
			return pair.Pair{}, err
		}
		v.Scope[id] = pair.Projection{Schema: schema, Fields: keys, Kinds: kinds}
	}
	return v, nil
}

func (p *plugin) receive(e *core.RequestEvent) error {
	return p.receiveFrom(e, p.pair.RemoteID, p.pair.RemoteEpoch, p.inbound)
}

func (p *plugin) receiveHub(e *core.RequestEvent) error {
	slot, err := strconv.ParseUint(e.Request.PathValue("slot"), 10, 8)
	peer, ok := p.peers[uint8(slot)]
	if err != nil || !ok {
		return e.NotFoundError("Replication link is not enrolled.", nil)
	}
	m := p.config.Members[slot]
	return p.receiveFrom(e, m.Node, m.Epoch, peer.inbound)
}

func (p *plugin) receiveFrom(e *core.RequestEvent, node, epoch string, secret func() string) error {
	r := wire.Receiver{Sender: node, Epoch: epoch, Secret: secret, Apply: func(ctx context.Context, w pair.Window) (bool, error) {
		replayed, err := p.pair.Apply(p.app, w, func(tx core.App, r records.Record) error { return p.pair.Project(ctx, tx, r) })
		if errors.Is(err, inbox.ErrGap) || errors.Is(err, inbox.ErrOverlap) || errors.Is(err, inbox.ErrEpoch) {
			return false, wire.ErrPeerWindow
		}
		return replayed, err
	}, ReportError: func(err error) {
		p.app.Logger().Warn("Instance sync rejected a staged window", "detail", errorClass(err))
	}}
	r.ServeHTTP(e.Response, e.Request)
	return nil
}

func (p *plugin) conflicts(e *core.RequestEvent) error {
	e.Response.Header().Set("Cache-Control", "no-store")
	if err := p.pair.ValidateBinding(e.App); err != nil {
		return e.InternalServerError("Instance scope is not available.", nil)
	}
	col := e.Request.PathValue("collection")
	if _, ok := p.pair.Scope[col]; !ok {
		return e.NotFoundError("Collection is not enrolled.", nil)
	}
	after := e.Request.URL.Query().Get("after")
	if len(after) > 100 {
		return e.BadRequestError("Invalid conflict cursor.", nil)
	}
	out, err := records.ListConflicts(e.App, col, after)
	if err != nil {
		return e.InternalServerError("Could not read conflict state.", nil)
	}
	next := ""
	if len(out) == 100 {
		next = out[len(out)-1].ID
	}
	return e.JSON(200, map[string]any{"items": out, "nextCursor": next})
}

func (p *plugin) resolve(e *core.RequestEvent) error {
	e.Response.Header().Set("Cache-Control", "no-store")
	if err := p.pair.ValidateBinding(e.App); err != nil {
		return e.InternalServerError("Instance scope is not available.", nil)
	}
	col := e.Request.PathValue("collection")
	if _, ok := p.pair.Scope[col]; !ok {
		return e.NotFoundError("Collection is not enrolled.", nil)
	}
	var req struct {
		Revision string           `json:"revision"`
		Choices  map[string]uint8 `json:"choices"`
	}
	if err := e.BindBody(&req); err != nil || len(req.Revision) != 64 || len(req.Choices) == 0 {
		return e.BadRequestError("Supply a current revision and a selected replica slot per field.", nil)
	}
	err := p.pair.Resolve(e.Request.Context(), e.App, col, e.Request.PathValue("record"), req.Revision, req.Choices)
	if errors.Is(err, records.ErrStaleConflict) {
		return e.Error(409, "Conflict has changed. Refresh it before resolving.", nil)
	}
	if err != nil {
		return e.BadRequestError("The chosen replication conflict could not be resolved.", nil)
	}
	return e.NoContent(204)
}

func errorClass(err error) string {
	switch {
	case errors.Is(err, cdc.ErrCursorExpired), errors.Is(err, cdc.ErrCursorAhead):
		return "baseline required"
	case errors.Is(err, wire.ErrPeerWindow):
		return "peer receipt mismatch"
	case errors.Is(err, context.Canceled):
		return "canceled"
	default:
		return fmt.Sprintf("%T", err) // database errors may contain record contents
	}
}

func (p *plugin) start() {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.cancel != nil {
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	p.cancel = cancel
	p.done = make(chan struct{})
	done := p.done
	go func() {
		defer close(done)
		var relief sync.WaitGroup
		relief.Add(1)
		go func() { defer relief.Done(); p.relieve(ctx) }()
		if len(p.peers) == 0 {
			p.run(ctx, p.exchange)
		} else {
			for slot, peer := range p.peers {
				relief.Add(1)
				go func() {
					defer relief.Done()
					p.run(ctx, func(ctx context.Context) error { return p.exchangeHub(ctx, slot, peer) })
				}()
			}
			if p.config.Slot == 0 {
				p.run(ctx, func(context.Context) error { return p.pair.StagePending(p.app) })
			}
		}
		relief.Wait()
	}()
}

func (p *plugin) stop() {
	if p.elected != nil {
		p.elected.stop()
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.cancel == nil {
		return
	}
	p.cancel()
	<-p.done
	p.cancel = nil
}

func (p *plugin) run(ctx context.Context, exchange func(context.Context) error) {
	p.runCapped(ctx, time.Minute, exchange)
}

// runCapped is run with a chosen ceiling for the failure backoff.
func (p *plugin) runCapped(ctx context.Context, ceiling time.Duration, exchange func(context.Context) error) {
	delay := time.Second
	var lastLog time.Time
	for ctx.Err() == nil {
		err := exchange(ctx)
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			if time.Since(lastLog) >= time.Minute {
				p.app.Logger().Warn("Instance sync paused before acknowledgment", "detail", errorClass(err))
				lastLog = time.Now()
			}
			delay = min(delay*2, ceiling)
		} else {
			delay = time.Second
		}
		timer := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
	}
}

// relieve keeps the unstaged backlog inside the window limits while run is
// backing off or waiting on a slow delivery.
func (p *plugin) relieve(ctx context.Context) {
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	var lastLog time.Time
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
		if err := p.pair.StageUnderPressure(p.app); err != nil && ctx.Err() == nil && time.Since(lastLog) >= time.Minute {
			p.app.Logger().Warn("Instance sync could not stage its backlog", "detail", errorClass(err))
			lastLog = time.Now()
		}
	}
}

func (p *plugin) exchange(ctx context.Context) error {
	if err := p.pair.StagePending(p.app); err != nil {
		return err
	}
	return p.deliver(ctx, p.sender, pair.Next, pair.Acknowledge)
}

func (p *plugin) exchangeHub(ctx context.Context, slot uint8, peer linkedPeer) error {
	if p.config.Slot != 0 {
		if err := p.pair.StagePending(p.app); err != nil {
			return err
		}
		return p.deliver(ctx, peer.sender, pair.Next, pair.Acknowledge)
	}
	return p.deliver(ctx, peer.sender,
		func(app core.App) (*pair.Window, error) { return pair.NextFor(app, slot) },
		func(app core.App, head int64) error { return pair.AcknowledgeFor(app, slot, head) })
}

func (p *plugin) deliver(ctx context.Context, sender *wire.Sender, next func(core.App) (*pair.Window, error), acknowledge func(core.App, int64) error) error {
	for i := 0; i < 4; i++ { // bounded work per tick, even for a large existing backlog
		w, err := next(p.app)
		if err != nil || w == nil {
			return err
		}
		if err := p.pair.ValidateBinding(p.app); err != nil {
			return err
		}
		ack, err := sender.Deliver(ctx, *w)
		if err != nil {
			return err
		}
		if err := acknowledge(p.app, ack.Head); err != nil {
			return err
		}
	}
	return nil
}

var _ http.Handler = wire.Receiver{}

// describeKinds refuses field settings under which a correct merge could still
// fail local validation and stop replication.
func describeKinds(col *core.Collection, synced map[string]bool, wanted map[string]string) (map[string]string, error) {
	if len(wanted) == 0 {
		return nil, nil
	}
	for name, kind := range wanted {
		if !synced[name] {
			return nil, errors.New("conflict-free field is not in the sync scope: " + name)
		}
		switch f := col.Fields.GetByName(name).(type) {
		case *core.NumberField:
			if kind != records.KindCounter || !f.OnlyInt || f.Required || f.Min != nil || f.Max != nil {
				return nil, errors.New("a counter must be a whole-number field with no required, minimum or maximum setting: " + name)
			}
		case *core.SelectField:
			if kind != records.KindSet || !f.IsMultiple() || f.MaxSelect < len(f.Values) || f.Required {
				return nil, errors.New("a set must be an optional multiple select that allows every choice at once: " + name)
			}
		default:
			return nil, errors.New("only number and multiple select fields can be conflict-free: " + name)
		}
	}
	return wanted, nil
}
