package instancesync

import (
	"net/http"
	"time"

	"github.com/segz7448/novabase/core"
	"github.com/segz7448/novabase/plugins/instancesync/internal/elected"
)

type localReplication struct {
	Applied int64 `json:"appliedPosition" db:"applied"`
	Durable int64 `json:"durablePosition" db:"durable"`
	Queued  int64 `json:"queuedWriteWindows" db:"queued"`
}

type memberReplication struct {
	Slot         uint8 `json:"slot"`
	Voter        bool  `json:"voter"`
	Confirmed    int64 `json:"confirmedPosition"`
	Behind       int64 `json:"framesBehind"`
	HoldsHistory bool  `json:"holdsHistory"`
}

// health is a manual read of positions, not a network probe. Values from a
// follower are scoped to what it has committed, rather than a cluster-wide
// liveness verdict. No heartbeat, timer, or extra disk write is needed.
func (f *failoverRuntime) health(e *core.RequestEvent) error {
	e.Response.Header().Set("Cache-Control", "no-store")
	var local localReplication
	if err := f.p.app.ConcurrentDB().NewQuery(`SELECT
		(SELECT CAST(value AS INTEGER) FROM _nb_cdc_state WHERE key='instance-failover-feed') AS applied,
		(SELECT CAST(value AS INTEGER) FROM _nb_cdc_state WHERE key='instance-failover-durable') AS durable,
		max(0, coalesce((SELECT CAST(value AS INTEGER) FROM _nb_cdc_state WHERE key='instance-outbox-head'),0)
		 - (SELECT CAST(value AS INTEGER) FROM _nb_cdc_state WHERE key='instance-failover-sent')) AS queued`).WithContext(e.Request.Context()).One(&local); err != nil {
		return e.Error(http.StatusServiceUnavailable, "Replication state unavailable.", nil)
	}
	out := struct {
		SampledAt time.Time           `json:"sampledAt"`
		Slot      uint8               `json:"slot"`
		Role      string              `json:"role"`
		Leader    *uint8              `json:"observedLeaderSlot"`
		Local     localReplication    `json:"local"`
		Relay     *elected.Relay      `json:"relay"`
		Replicas  []memberReplication `json:"replicas,omitempty"`
	}{SampledAt: time.Now().UTC(), Slot: f.p.config.Slot, Role: "writer", Local: local}
	if n := f.node.Load(); n != nil {
		out.Role = "preparing voter"
		if n.Active() {
			out.Role = "voter"
		}
		if id := n.Leader(); id != 0 {
			if slot, ok := elected.VoterSlot(id); ok {
				out.Leader = &slot
				if id == n.ID() {
					out.Role = "hub"
				}
			}
		}
		relay, err := n.Relay()
		if err != nil {
			return e.Error(http.StatusServiceUnavailable, "Replication state unavailable.", nil)
		}
		out.Relay = &relay
		for slot, position := range relay.Confirmed {
			if position < 0 {
				continue
			}
			out.Replicas = append(out.Replicas, memberReplication{Slot: uint8(slot), Voter: slot < voterCount, Confirmed: position,
				Behind: relay.Head - position, HoldsHistory: position == relay.ConfirmedFloor && position < relay.Head})
		}
	}
	return e.JSON(http.StatusOK, out)
}
