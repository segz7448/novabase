package cdc

import (
	"database/sql"
	"errors"
	"fmt"

	"github.com/pocketbase/dbx"
	"github.com/segz7448/novabase/core"
)

// ConsumeWindow runs fn for all changes through a committed source head and
// advances name past the complete window, or commits nothing. It never hands
// fn a truncated window. An oversized backlog requires a separately verified
// snapshot. maxRows bounds work, not the count returned from each SQL page.
// The consumer must register before retention can remove needed changes.
func ConsumeWindow(app core.App, name string, maxRows, maxBytes int, fn func(tx core.App, after, head int64, changes []Change) error) error {
	if name == "" || maxRows < 1 || maxBytes < 1 || fn == nil {
		return errors.New("invalid CDC window consumer")
	}
	return app.RunInTransaction(func(tx core.App) error {
		args := dbx.Params{"n": name}
		// Take the write lock before reading the source head, so another process
		// cannot commit between the reading of the log and the saving of effects.
		if _, err := tx.DB().NewQuery(`UPDATE _nb_cdc_cursors SET seq=seq WHERE name={:n}`).Bind(args).Execute(); err != nil {
			return err
		}
		var after int64
		err := tx.DB().NewQuery(`SELECT seq FROM _nb_cdc_cursors WHERE name={:n}`).Bind(args).Row(&after)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		head, err := Head(tx)
		if err != nil {
			return err
		}
		floor, err := Pruned(tx)
		if err != nil {
			return err
		}
		if after < floor {
			return ErrCursorExpired
		}
		if after > head {
			return ErrCursorAhead
		}
		if after == head {
			_, err = tx.DB().NewQuery(`INSERT INTO _nb_cdc_cursors (name,seq) VALUES ({:n},{:h}) ON CONFLICT(name) DO NOTHING`).Bind(dbx.Params{"n": name, "h": head}).Execute()
			return err
		}
		args["a"], args["h"] = after, head
		var size, count int
		bytes := "length(CAST(data AS BLOB)) + 128"
		if hasBefore(tx) {
			bytes += " + length(CAST(old_data AS BLOB))"
		}
		if err := tx.DB().NewQuery(`SELECT count(*),COALESCE(SUM(`+bytes+`),0) FROM _nb_changes WHERE seq>{:a} AND seq<={:h}`).Bind(args).Row(&count, &size); err != nil {
			return err
		}
		if count > maxRows || size > maxBytes {
			return fmt.Errorf("CDC window exceeds review limits (%d rows, %d bytes); baseline required", count, size)
		}
		changes := make([]Change, 0, count)
		for until := after; until < head; {
			page, err := ReadRange(tx, until, head, maxLimit, "")
			if err != nil {
				return err
			}
			if len(page) == 0 {
				break
			}
			changes = append(changes, page...)
			until = page[len(page)-1].Seq
		}
		if len(changes) != count {
			return errors.New("CDC page count changed in a single transaction")
		}
		if err := fn(tx, after, head, changes); err != nil {
			return err
		}
		_, err = tx.DB().NewQuery(`INSERT INTO _nb_cdc_cursors (name,seq) VALUES ({:n},{:h}) ON CONFLICT(name) DO UPDATE SET seq=excluded.seq`).Bind(args).Execute()
		return err
	})
}

// ConsumerCaughtUp is an inexpensive read-only hint for an idle polling
// worker. ConsumeWindow still checks all cursors under its writer transaction.
func ConsumerCaughtUp(app core.App, name string) (bool, error) {
	var caughtUp bool
	err := app.ConcurrentDB().NewQuery(`SELECT COALESCE((SELECT seq FROM _nb_cdc_cursors WHERE name={:name}), -1)=COALESCE((SELECT seq FROM sqlite_sequence WHERE name='_nb_changes'),0)`).Bind(dbx.Params{"name": name}).Row(&caughtUp)
	return caughtUp, err
}

// ConsumerBacklog is a read-only estimate of what the next ConsumeWindow call
// for a registered consumer would have to take, counted like its limits.
func ConsumerBacklog(app core.App, name string) (rows, size int, err error) {
	bytes := "length(CAST(data AS BLOB)) + 128"
	if hasBefore(app) {
		bytes += " + length(CAST(old_data AS BLOB))"
	}
	err = app.ConcurrentDB().NewQuery(`SELECT count(*),COALESCE(SUM(`+bytes+`),0) FROM _nb_changes WHERE seq>(SELECT seq FROM _nb_cdc_cursors WHERE name={:name})`).Bind(dbx.Params{"name": name}).Row(&rows, &size)
	return rows, size, err
}

// SetConsumerBaseline initializes a new consumer at the current head. Call
// inside the same transaction that captured and verified the data snapshot.
// It cannot replace a receipt, reset a consumer, or silently skip a backlog
// for a previously registered consumer.
func SetConsumerBaseline(tx core.App, name string) (int64, error) {
	if _, ok := tx.NonconcurrentDB().(*dbx.Tx); !ok || name == "" {
		return 0, errors.New("baseline requires a named consumer and active transaction")
	}
	head, err := Head(tx)
	if err != nil {
		return 0, err
	}
	_, err = tx.DB().NewQuery(`INSERT INTO _nb_cdc_cursors (name,seq) VALUES ({:n},{:h})`).Bind(dbx.Params{"n": name, "h": head}).Execute()
	return head, err
}
