package instancesync

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/segz7448/novabase/core"
	"github.com/segz7448/novabase/plugins/instancesync/internal/elected"
	"github.com/segz7448/novabase/plugins/instancesync/internal/pair"
	"github.com/segz7448/novabase/plugins/instancesync/internal/wire"
	"github.com/segz7448/novabase/plugins/sqlitereplica"
)

// JoinCopy writes a data directory for a member that was added to a running
// elected group: this copy's database, renamed to the new member, plus its
// local files. It never changes the source or overwrites a destination.
//
// The copy is the whole primary database, including accounts and settings, so
// it must be moved and stored as privately as the source.
func JoinCopy(ctx context.Context, app core.App, node, dest string) error {
	if app.TxInfo() != nil {
		return errors.New("join copy must run outside a transaction")
	}
	abs, err := filepath.Abs(dest)
	if err != nil {
		return err
	}
	if _, err := os.Lstat(abs); err == nil || !errors.Is(err, os.ErrNotExist) {
		return errors.New("choose a new join directory")
	}
	work, err := os.MkdirTemp(filepath.Dir(abs), ".nb-instance-join-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(work)
	snapshot, err := sqlitereplica.Snapshot(ctx, app, filepath.Join(work, "data.db"))
	if err != nil {
		return err
	}
	if err := os.Chmod(snapshot, 0600); err != nil {
		return err
	}
	if err := adopt(ctx, snapshot, node); err != nil {
		return err
	}
	if err := sqlitereplica.Verify(ctx, snapshot); err != nil {
		return err
	}
	// Files come after the database. One replaced in between is replaced
	// again on the new member by the later change in the feed.
	if err := copyFiles(filepath.Join(app.DataDir(), "storage"), filepath.Join(work, "storage")); err != nil {
		return err
	}
	return os.Rename(work, abs)
}

// adopt turns a private snapshot of one member into the named new member.
func adopt(ctx context.Context, path, node string) error {
	return adoptCopy(ctx, path, node, nil)
}

func adoptVoter(ctx context.Context, path, node string, seed elected.Seed) error {
	return adoptCopy(ctx, path, node, &seed)
}

func adoptCopy(ctx context.Context, path, node string, seed *elected.Seed) error {
	uri := (&url.URL{Scheme: "file", Path: filepath.ToSlash(path), RawQuery: "mode=rw&_pragma=journal_mode(DELETE)&_pragma=synchronous(FULL)"}).String()
	db, err := sql.Open("sqlite", uri)
	if err != nil {
		return err
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var raw string
	var member pair.Pair
	if err := tx.QueryRowContext(ctx, `SELECT value FROM _nb_cdc_state WHERE key='instance-manifest'`).Scan(&raw); err != nil {
		return errors.New("this instance is not enrolled")
	}
	if err := json.Unmarshal([]byte(raw), &member); err != nil {
		return err
	}
	if !member.Failover {
		return errors.New("only an elected group can take new members")
	}
	donor, donorEpoch := member.LocalID, member.Epoch
	if node == donor {
		return errors.New("name the new member, not the source")
	}
	if err := tx.QueryRowContext(ctx, `SELECT slot,epoch FROM _nb_instance_members WHERE node=? AND active=1`, node).Scan(&member.Slot, &member.Epoch); err != nil {
		return errors.New("that member has not been added, or this copy has not caught up to the addition")
	}
	// Anything the group has not received yet would exist only on the source
	// and the new member, so require the source to be fully delivered.
	var pending, unread int
	if err := tx.QueryRowContext(ctx, `SELECT (SELECT count(*) FROM _nb_instance_outbox),
		(SELECT COALESCE((SELECT max(seq) FROM sqlite_sequence WHERE name='_nb_changes'),0)
			-COALESCE((SELECT seq FROM _nb_cdc_cursors WHERE name='turbo-x100.instance-sync'),0))`).Scan(&pending, &unread); err != nil {
		return err
	}
	if pending != 0 || unread != 0 {
		return errors.New("this instance still has edits to deliver; let it sync, then try again")
	}
	var restored int64
	if seed != nil {
		var feed int64
		if err := tx.QueryRowContext(ctx, `SELECT coalesce((SELECT head FROM _nb_instance_inbox WHERE sender=? AND epoch=?),0),
			(SELECT CAST(value AS INTEGER) FROM _nb_cdc_state WHERE key='instance-failover-feed')`, node, member.Epoch).Scan(&restored, &feed); err != nil {
			return err
		}
		if restored != seed.Head || feed < seed.Floor {
			return errors.New("source database does not yet match the restored voter prefix; use a caught-up surviving voter")
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO _nb_cdc_state(key,value) VALUES('instance-voter-id',?) ON CONFLICT(key) DO UPDATE SET value=excluded.value`, strconv.FormatUint(seed.NewID, 10)); err != nil {
			return err
		}
	} else if _, err := tx.ExecContext(ctx, `DELETE FROM _nb_cdc_state WHERE key='instance-voter-id'`); err != nil {
		return err
	}
	member.LocalID = node
	manifest, err := json.Marshal(member)
	if err != nil {
		return err
	}
	for _, q := range []struct {
		sql  string
		args []any
	}{
		// The new member must remember how far the source's own windows go.
		{`INSERT INTO _nb_instance_inbox(sender,epoch,head) SELECT ?,?,CAST(value AS INTEGER) FROM _nb_cdc_state WHERE key='instance-failover-sent'
			ON CONFLICT(sender) DO UPDATE SET epoch=excluded.epoch,head=excluded.head`, []any{donor, donorEpoch}},
		{`DELETE FROM _nb_instance_inbox WHERE sender=?`, []any{node}},
		{`UPDATE _nb_cdc_state SET value=? WHERE key='instance-manifest'`, []any{string(manifest)}},
		{`INSERT INTO _nb_cdc_state(key,value) VALUES('instance-outbox-head',?) ON CONFLICT(key) DO UPDATE SET value=excluded.value`, []any{restored}},
		{`UPDATE _nb_cdc_state SET value=? WHERE key='instance-failover-sent'`, []any{restored}},
		{`UPDATE _nb_cdc_state SET value=(SELECT value FROM _nb_cdc_state WHERE key='instance-failover-feed') WHERE key='instance-failover-durable'`, nil},
	} {
		if _, err := tx.ExecContext(ctx, q.sql, q.args...); err != nil {
			return err
		}
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	return db.Close()
}

func copyFiles(from, to string) error {
	if _, err := os.Stat(from); errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return filepath.WalkDir(from, func(path string, entry fs.DirEntry, err error) error {
		if errors.Is(err, os.ErrNotExist) {
			return nil // removed while copying
		}
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(from, path)
		if err != nil {
			return err
		}
		target := filepath.Join(to, rel)
		if entry.IsDir() {
			return os.MkdirAll(target, 0700)
		}
		if !entry.Type().IsRegular() {
			return errors.New("storage contains something that is not a regular file")
		}
		in, err := os.Open(path)
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		if err != nil {
			return err
		}
		defer in.Close()
		out, err := os.OpenFile(target, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		if err != nil {
			return err
		}
		_, err = io.Copy(out, in)
		return errors.Join(err, out.Sync(), out.Close())
	})
}

// CatchUp prepares a later member from an untouched baseline copy: it fetches
// the synced rows from a voter and merges them. Accounts, settings and other
// collections stay as the baseline has them.
func CatchUp(ctx context.Context, app core.App, configPath string, transport http.RoundTripper) error {
	config, err := LoadConfig(configPath)
	if err != nil {
		return err
	}
	if !config.Failover {
		return errors.New("only an elected group can be caught up")
	}
	group, err := describe(app, config)
	if err != nil {
		return err
	}
	if err := group.ValidateBinding(app); err != nil {
		if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if _, err := group.Baseline(ctx, app, strings.ToLower(config.BaselineDigest)); err != nil {
			return err
		}
	}
	client := &http.Client{Transport: transport, Timeout: 30 * time.Minute, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	failure := errors.New("no voter supplied a snapshot")
	for slot := uint8(0); slot < voterCount; slot++ {
		link, ok := config.Links[slot]
		if !ok {
			continue
		}
		token := os.Getenv(link.OutboundTokenEnv)
		if err := wire.ValidateCredentials(os.Getenv(link.InboundTokenEnv), token); err != nil {
			return err
		}
		// The same HTTPS origin rules as every other replication request.
		if _, err := wire.NewHubSender(link.Origin, config.Slot, func() string { return token }, transport); err != nil {
			return err
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimSuffix(link.Origin, "/")+electedPath+strconv.Itoa(int(config.Slot))+"/snapshot", nil)
		if err != nil {
			return err
		}
		req.Header.Set("Authorization", "Bearer "+token)
		res, err := client.Do(req)
		if err != nil {
			failure = errors.Join(failure, err)
			continue
		}
		if res.StatusCode != http.StatusOK {
			res.Body.Close()
			failure = errors.Join(failure, fmt.Errorf("voter %d answered %d", slot, res.StatusCode))
			continue
		}
		err = group.Import(ctx, app, res.Body)
		res.Body.Close()
		if err == nil {
			return nil
		}
		failure = errors.Join(failure, err)
	}
	return failure
}
