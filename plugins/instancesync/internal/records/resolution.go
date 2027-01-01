package records

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"

	"github.com/pocketbase/dbx"
	"github.com/segz7448/novabase/core"
	"github.com/segz7448/novabase/plugins/instancesync/internal/causal"
)

var ErrStaleConflict = errors.New("instance conflict changed; reload the latest state")

// Conflict is for the direct owner control plane, not the ordinary app data
// API. It carries both options and an opaque revision for optimistic review.
type Conflict struct {
	Record
	Revision string `json:"revision"`
}

// ListConflicts lists up to 100 current conflicts for one selected collection.
func ListConflicts(app core.App, collection, after string) ([]Conflict, error) {
	values := []string{}
	err := app.DB().NewQuery(`SELECT state FROM _nb_instance_versions WHERE conflict=1 AND collection={:c} AND id>{:i} ORDER BY id LIMIT 100`).Bind(dbx.Params{"c": collection, "i": after}).Column(&values)
	if err != nil {
		return nil, err
	}
	items := make([]Conflict, 0, len(values))
	for _, v := range values {
		var r Record
		if err := json.Unmarshal([]byte(v), &r); err != nil {
			return nil, err
		}
		items = append(items, Conflict{r, revision([]byte(v))})
	}
	return items, nil
}

func revision(raw []byte) string {
	h := sha256.Sum256(raw)
	return hex.EncodeToString(h[:])
}

// Resolve records an owner's choice of replica slot for each field being
// resolved. Presence uses the special name @row. The caller must apply the
// new projection and queue the resulting causal state in the same transaction.
func Resolve(tx core.App, replica uint8, collection, id, expected string, choices map[string]uint8) (Record, error) {
	r, err := Load(tx, collection, id)
	if err != nil {
		return Record{}, err
	}
	raw, err := json.Marshal(r)
	if err != nil {
		return Record{}, err
	}
	if !r.Conflicted() || revision(raw) != expected {
		return Record{}, ErrStaleConflict
	}
	if len(choices) == 0 || len(choices) > 501 {
		return Record{}, errors.New("select at least one conflicting value")
	}
	for name, who := range choices {
		f := r.Fields[name]
		if name == "@row" {
			f = r.Presence
		}
		if who >= causal.MaxReplicas || !disagrees(f) || f.Live[who] == nil {
			return Record{}, errors.New("unknown conflict selection")
		}
		f, err = f.Assign(replica, f.Live[who].Value)
		if err != nil {
			return Record{}, err
		}
		if name == "@row" {
			r.Presence = f
		} else {
			r.Fields[name] = f
		}
	}
	if err := save(tx, r); err != nil {
		return Record{}, err
	}
	return r, nil
}
