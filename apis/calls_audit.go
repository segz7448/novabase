package apis

import (
	"context"
	"strconv"
	"time"

	"github.com/pocketbase/dbx"
	"github.com/segz7448/novabase/core"
	"github.com/segz7448/novabase/tools/calls"
)

const callsAuditRetention = 7 * 24 * time.Hour
const callsAuditLimit = 2048

func (c *callsController) persistCallAudit(ctx context.Context, app core.App) {
	flush := time.NewTicker(time.Minute)
	defer flush.Stop()
	prune := time.NewTicker(time.Hour)
	defer prune.Stop()
	var prev calls.TurnTotals
	events := c.media.AuditEvents()
	q := func(event calls.AuditEvent) bool {
		if err := app.RunInTransaction(func(tx core.App) error {
			if _, err := tx.DB().Insert("_nova_calls_audit", dbx.Params{"at": event.At, "kind": event.Kind, "node": event.Node, "generation": event.Generation, "accepted": event.Accepted, "rejected": event.Rejected, "limited": event.Limited, "relayed_bytes": event.RelayedBytes}).Execute(); err != nil {
				return err
			}
			_, err := tx.DB().NewQuery(`DELETE FROM _nova_calls_audit WHERE seq<=(SELECT max(seq)-{:maximum} FROM _nova_calls_audit)`).Bind(dbx.Params{"maximum": callsAuditLimit}).Execute()
			return err
		}); err != nil {
			if ctx.Err() == nil {
				app.Logger().Error("Could not persist redacted Calls audit", "error", err)
			}
			return false
		}
		return true
	}
	pruneOld := func(now time.Time) {
		_, err := app.DB().Delete("_nova_calls_audit", dbx.NewExp("at<={:cutoff}", dbx.Params{"cutoff": now.Add(-callsAuditRetention).Unix()})).Execute()
		if err != nil && ctx.Err() == nil {
			app.Logger().Error("Could not prune Calls audit", "error", err)
		}
	}
	pruneOld(time.Now())
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-prune.C:
			pruneOld(now)
		case event := <-events:
			q(event)
		case now := <-flush.C:
			next := c.media.TurnTotals()
			if next != prev && q(calls.AuditEvent{At: now.Unix(), Kind: "turn_summary", Accepted: next.Accepted - prev.Accepted, Rejected: next.Rejected - prev.Rejected, Limited: next.Limited - prev.Limited, RelayedBytes: next.RelayedBytes - prev.RelayedBytes}) {
				prev = next
			}
		}
	}
}

func listCallsAudit(e *core.RequestEvent) error {
	limit := 60
	if raw := e.Request.URL.Query().Get("limit"); raw != "" {
		v, err := strconv.Atoi(raw)
		if err != nil || v < 1 || v > 200 {
			return e.BadRequestError("Set a Calls audit limit between 1 and 200.", nil)
		}
		limit = v
	}
	rows := make([]calls.AuditEvent, 0)
	if err := e.App.DB().Select("at", "kind", "node", "generation", "accepted", "rejected", "limited", "relayed_bytes").From("_nova_calls_audit").OrderBy("seq DESC").Limit(int64(limit)).All(&rows); err != nil {
		return e.InternalServerError("Could not read Calls audit.", err)
	}
	return e.JSON(200, rows)
}
