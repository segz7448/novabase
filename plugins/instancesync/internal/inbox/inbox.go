// Package inbox applies a staged change window and its receipt in one SQLite
// transaction. The caller must authenticate the sender and stage a complete
// window ending at an observed committed head before invoking this package.
package inbox

import (
	"errors"
	"fmt"
	"regexp"

	"github.com/pocketbase/dbx"
	"github.com/segz7448/novabase/core"
)

var identity = regexp.MustCompile(`^[a-zA-Z0-9_-]{16,100}$`)

var (
	ErrGap     = errors.New("instance sync window starts after the stored receipt")
	ErrOverlap = errors.New("instance sync window partially overlaps the stored receipt")
	ErrEpoch   = errors.New("instance sync origin epoch changed; re-pair from a verified baseline")
)

// Window is specific to one sender's durable incarnation. A snapshot restore
// must use a new incarnation; it must not roll an existing sender back in time.
type Window struct {
	Sender string
	Epoch  string
	After  int64
	Head   int64
}

type receipt struct {
	Epoch string `db:"epoch"`
	Head  int64  `db:"head"`
}

func Install(app core.App) error {
	_, err := app.DB().NewQuery(`CREATE TABLE IF NOT EXISTS _nb_instance_inbox (
  sender TEXT NOT NULL PRIMARY KEY, epoch TEXT NOT NULL, head INTEGER NOT NULL CHECK(head>=0)
 ) STRICT`).Execute()
	return err
}

// Enroll establishes a baseline from an already verified snapshot. Repeating
// enrollment does not clear a receipt or switch the peer's incarnation.
func Enroll(app core.App, sender, epoch string, head int64) error {
	if !identity.MatchString(sender) || !identity.MatchString(epoch) || head < 0 {
		return errors.New("invalid baseline")
	}
	res, err := app.DB().NewQuery(`INSERT INTO _nb_instance_inbox (sender,epoch,head) VALUES ({:s},{:e},{:h}) ON CONFLICT(sender) DO NOTHING`).
		Bind(dbx.Params{"s": sender, "e": epoch, "h": head}).Execute()
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return errors.New("sender is already enrolled")
	}
	return nil
}

// Apply calls mutate only for the next contiguous window. The callback may
// perform SQLite work through tx but must not perform external side effects.
// Explicitly reject a partial overlap: slicing it can bisect a transaction.
func Apply(app core.App, w Window, mutate func(tx core.App) error) (replayed bool, err error) {
	if !identity.MatchString(w.Sender) || !identity.MatchString(w.Epoch) || w.After < 0 || w.Head <= w.After || mutate == nil {
		return false, errors.New("invalid staged window")
	}
	err = app.RunInTransaction(func(tx core.App) error {
		args := dbx.Params{"s": w.Sender, "e": w.Epoch, "a": w.After, "h": w.Head}
		// Acquire SQLite's writer before reading. Besides local requests, independent
		// processes can be writing; avoid a deferred snapshot-to-writer upgrade.
		if _, err := tx.DB().NewQuery(`UPDATE _nb_instance_inbox SET head=head WHERE sender={:s}`).Bind(args).Execute(); err != nil {
			return err
		}
		var r receipt
		if err := tx.DB().NewQuery(`SELECT epoch,head FROM _nb_instance_inbox WHERE sender={:s}`).Bind(args).One(&r); err != nil {
			return fmt.Errorf("read sender receipt: %w", err)
		}
		if r.Epoch != w.Epoch {
			return ErrEpoch
		}
		if w.Head <= r.Head {
			replayed = true
			return nil
		}
		if w.After < r.Head {
			return ErrOverlap
		}
		if w.After > r.Head {
			return ErrGap
		}
		if err := mutate(tx); err != nil {
			return err
		}
		res, err := tx.DB().NewQuery(`UPDATE _nb_instance_inbox SET head={:h} WHERE sender={:s} AND epoch={:e} AND head={:a}`).Bind(args).Execute()
		if err != nil {
			return err
		}
		if n, err := res.RowsAffected(); err != nil || n != 1 {
			return fmt.Errorf("sender receipt did not advance (%d): %v", n, err)
		}
		return nil
	})
	if err != nil {
		return false, err
	}
	return replayed, nil
}
