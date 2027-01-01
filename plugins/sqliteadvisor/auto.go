package sqliteadvisor

import (
	"context"
	"crypto/sha256"
	"fmt"
	"time"

	"github.com/pocketbase/dbx"
	"github.com/segz7448/novabase/core"
)

// Automatic indexing is deliberately cautious. An index costs every later write
// and holds the write lock while it is built.
const (
	autoMinCount   = 50
	autoMinRows    = 1_000
	autoMaxRows    = 1_000_000
	autoPerTable   = 3
	autoInterval   = time.Minute
	autoIndexTable = "_nb_auto_indexes"
)

// autoMinP95 is a variable so tests need not depend on machine speed.
var autoMinP95 = 2 * time.Millisecond

type autoIndex struct {
	Name       string  `json:"name" db:"name"`
	Collection string  `json:"collection" db:"collection"`
	Field      string  `json:"field" db:"field"`
	SortField  string  `json:"sortField,omitempty" db:"sort_field"`
	State      string  `json:"state" db:"state"` // active, unused or removed
	BeforeP95  float64 `json:"beforeP95Micros" db:"before_p95"`
	Created    string  `json:"created" db:"created"`
}

func autoIndexes(app core.App) []autoIndex {
	out := []autoIndex{}
	if !app.HasTable(autoIndexTable) {
		return out
	}
	if err := app.DB().NewQuery("SELECT * FROM " + autoIndexTable + " ORDER BY created, name").All(&out); err != nil {
		app.Logger().Warn("advisor: cannot list automatic indexes", "error", err)
		return []autoIndex{}
	}
	// An index the owner dropped stays dropped, and is reported as such.
	for i := range out {
		var n int
		err := app.DB().NewQuery("SELECT count(*) FROM sqlite_schema WHERE type='index' AND name={:n}").Bind(dbx.Params{"n": out[i].Name}).Row(&n)
		if err == nil && n == 0 && out[i].State == "active" {
			out[i].State = "removed"
		}
	}
	return out
}

// Optimize creates at most one index, for the slowest recognized filter that
// qualifies. It never tries the same index twice, so removing one is final.
func (a *Advisor) Optimize(ctx context.Context, app core.App) (*autoIndex, error) {
	if !a.AutoIndex || !a.enabled {
		return nil, nil
	}
	if _, err := app.NonconcurrentDB().NewQuery(`CREATE TABLE IF NOT EXISTS ` + autoIndexTable + `(
		name TEXT PRIMARY KEY, collection TEXT NOT NULL, field TEXT NOT NULL, sort_field TEXT NOT NULL,
		state TEXT NOT NULL, before_p95 REAL NOT NULL, created TEXT NOT NULL)`).Execute(); err != nil {
		return nil, err
	}
	for _, f := range a.read(ctx, app).Findings {
		p95 := time.Duration(f.P95Micros * float64(time.Microsecond))
		if f.Suggestion == "" || f.Count < autoMinCount || p95 < autoMinP95 {
			continue
		}
		col, err := app.FindCollectionByNameOrId(f.Collection)
		if err != nil {
			continue
		}
		sum := sha256.Sum256([]byte(col.Id + "\x00" + f.Field + "\x00" + f.SortField))
		index := &autoIndex{Name: fmt.Sprintf("idx_nb_auto_%x", sum[:10]), Collection: col.Name, Field: f.Field,
			SortField: f.SortField, State: "active", BeforeP95: f.P95Micros, Created: time.Now().UTC().Format(time.RFC3339)}
		var tried, existing, rows int
		if err := app.DB().NewQuery("SELECT count(*) FROM " + autoIndexTable + " WHERE name={:n}").Bind(dbx.Params{"n": index.Name}).Row(&tried); err != nil {
			return nil, err
		}
		if err := app.DB().NewQuery("SELECT count(*) FROM " + autoIndexTable + " WHERE collection={:c} AND state='active'").Bind(dbx.Params{"c": col.Name}).Row(&existing); err != nil {
			return nil, err
		}
		if tried != 0 || existing >= autoPerTable {
			continue
		}
		if err := app.DB().NewQuery("SELECT count(*) FROM (SELECT 1 FROM " + quote(col.Name) + fmt.Sprintf(" LIMIT %d)", autoMaxRows+1)).WithContext(ctx).Row(&rows); err != nil {
			return nil, err
		}
		if rows < autoMinRows || rows > autoMaxRows {
			continue
		}
		columns := "`" + f.Field + "`"
		if f.SortField != "" {
			columns += ", `" + f.SortField + "`"
		}
		// The collection definition and the record of why it changed commit together.
		err = app.RunInTransaction(func(tx core.App) error {
			fresh, err := tx.FindCollectionByNameOrId(col.Id)
			if err != nil {
				return err
			}
			fresh.AddIndex(index.Name, false, columns, "")
			if err := tx.Save(fresh); err != nil {
				return err
			}
			status, _ := explain(ctx, tx.NonconcurrentDB(), key{col.Name, f.Field, f.SortField, f.Direction}, fresh.Fields.GetByName(f.Field).Type())
			if status != "indexed" {
				index.State = "unused"
				fresh.RemoveIndex(index.Name)
				if err := tx.Save(fresh); err != nil {
					return err
				}
			}
			_, err = tx.NonconcurrentDB().Insert(autoIndexTable, dbx.Params{"name": index.Name, "collection": index.Collection,
				"field": index.Field, "sort_field": index.SortField, "state": index.State, "before_p95": index.BeforeP95, "created": index.Created}).Execute()
			return err
		})
		if err != nil {
			return nil, err
		}
		a.forget(col.Name, f.Field) // later timings describe the new plan
		app.Logger().Info("advisor: automatic index", "name", index.Name, "collection", index.Collection, "state", index.State)
		return index, nil
	}
	return nil, nil
}

func (a *Advisor) forget(table, field string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	for k := range a.groups {
		if k.table == table && k.field == field {
			delete(a.groups, k)
		}
	}
}

func (a *Advisor) runAutoIndex(app core.App) {
	var stop context.CancelFunc
	var done chan struct{}
	halt := func() {
		if stop != nil {
			stop()
			<-done
			stop = nil
		}
	}
	app.OnServe().BindFunc(func(e *core.ServeEvent) error {
		halt()
		ctx, cancel := context.WithCancel(context.Background())
		stop, done = cancel, make(chan struct{})
		go func(finished chan struct{}) {
			defer close(finished)
			tick := time.NewTicker(autoInterval)
			defer tick.Stop()
			for {
				select {
				case <-ctx.Done():
					return
				case <-tick.C:
					if _, err := a.Optimize(ctx, e.App); err != nil && ctx.Err() == nil {
						e.App.Logger().Warn("advisor: automatic indexing failed", "error", err)
					}
				}
			}
		}(done)
		return e.Next()
	})
	app.OnTerminate().BindFunc(func(e *core.TerminateEvent) error {
		halt()
		return e.Next()
	})
}
