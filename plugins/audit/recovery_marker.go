package audit

import "github.com/segz7448/novabase/tools/types"

// RecoveryMarker builds the first entry of a new chain. The snapshot ID and
// report checksum are hash-covered, including when audit HMAC is configured.
func RecoveryMarker(key, id, report string) (ts, diff, hash string) {
	ts = types.NowDateTime().String()
	diff = `{"auditGap":true}`
	hash = entryHash(key, "", 1, "create", "_nb_owner_quarantine", id+":"+report, "", "", "", diff, ts)
	return
}
