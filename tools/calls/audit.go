package calls

import "time"

// AuditEvent intentionally excludes any client IP, auth token, call identifier,
// SDP, key or payload. Relay auth failures are aggregated before persistence.
type AuditEvent struct {
	At           int64  `db:"at" json:"at"`
	Kind         string `db:"kind" json:"kind"`
	Node         string `db:"node" json:"node,omitempty"`
	Generation   uint64 `db:"generation" json:"generation"`
	Accepted     uint64 `db:"accepted" json:"accepted,omitempty"`
	Rejected     uint64 `db:"rejected" json:"rejected,omitempty"`
	Limited      uint64 `db:"limited" json:"limited,omitempty"`
	RelayedBytes uint64 `db:"relayed_bytes" json:"relayedBytes,omitempty"`
}

type TurnTotals struct{ Accepted, Rejected, Limited, RelayedBytes uint64 }

func (p *Pool) recordLocked(kind, node string) {
	event := AuditEvent{At: time.Now().Unix(), Kind: kind, Node: node, Generation: p.generation}
	select {
	case p.audit <- event:
	default:
		p.auditDropped++
	}
}
func (p *Pool) AuditEvents() <-chan AuditEvent { return p.audit }
func (p *Pool) TurnTotals() TurnTotals {
	var totals TurnTotals
	for _, s := range p.servers {
		totals.Accepted += s.turnStats.accepted.Load()
		totals.Rejected += s.turnStats.rejected.Load()
		totals.Limited += s.turnStats.limited.Load()
		totals.RelayedBytes += s.turnStats.bytes.Load()
	}
	return totals
}
