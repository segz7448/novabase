package instancesync

import (
	"context"
	"crypto/rand"
	"database/sql"
	"database/sql/driver"
	"errors"
	"math/big"
	"os"
	"path/filepath"
	"strconv"

	"github.com/pocketbase/dbx"
	"github.com/segz7448/novabase/core"
	"github.com/segz7448/novabase/plugins/instancesync/internal/elected"
	"github.com/segz7448/novabase/plugins/sqlitereplica"
)

// bindVoter treats a missing consensus file as loss, never as permission to
// cast a new vote under the same ID. For upgraded voters the marker first
// lands before they participate under this version.
func bindVoter(app core.App, slot uint8) (uint64, error) {
	var text string
	err := app.ConcurrentDB().NewQuery(`SELECT value FROM _nb_cdc_state WHERE key='instance-voter-id'`).Row(&text)
	path := filepath.Join(app.DataDir(), elected.FileName)
	if err == nil {
		id, err := strconv.ParseUint(text, 10, 64)
		s, ok := elected.VoterSlot(id)
		if err != nil || !ok || s != slot {
			return 0, errors.New("configured slot does not match the application voter ID")
		}
		if fi, err := os.Stat(path); err != nil || !fi.Mode().IsRegular() || fi.Size() == 0 {
			return 0, errors.New("voter consensus database is missing; prepare a replacement from a surviving voter")
		}
		return id, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return 0, err
	}
	id := uint64(slot) + 1
	return id, nil
}

func recordVoterID(ctx context.Context, app core.App, id uint64) error {
	var have string
	want := strconv.FormatUint(id, 10)
	if err := app.ConcurrentDB().NewQuery(`SELECT value FROM _nb_cdc_state WHERE key='instance-voter-id'`).Row(&have); err == nil {
		if have == want {
			return nil
		}
		return errors.New("voter identity has already been set")
	} else if !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	db, ok := app.NonconcurrentDB().(*dbx.DB)
	if !ok {
		return errors.New("durable voter identity needs the primary SQLite pool")
	}
	conn, err := db.DB().Conn(ctx)
	if err != nil {
		return err
	}
	defer conn.Close()
	var original int
	if err := conn.QueryRowContext(ctx, `PRAGMA synchronous`).Scan(&original); err != nil {
		return err
	}
	if _, err = conn.ExecContext(ctx, `PRAGMA synchronous=FULL`); err != nil {
		return err
	}
	defer func() {
		if _, err := conn.ExecContext(context.Background(), "PRAGMA synchronous="+strconv.Itoa(original)); err != nil {
			_ = conn.Raw(func(any) error { return driver.ErrBadConn })
		}
	}()
	_, err = conn.ExecContext(ctx, `INSERT INTO _nb_cdc_state(key,value) VALUES('instance-voter-id',?)`, want)
	return err
}

// VoterCopy creates a private copy of a surviving voter's application data
// and committed consensus prefix. This is recovery of the replicated scope,
// not reconstruction of non-replicated state on the lost machine.
func VoterCopy(ctx context.Context, app core.App, configPath string, target uint8, dest string) (elected.Seed, error) {
	var out elected.Seed
	config, err := LoadConfig(configPath)
	if err != nil {
		return out, err
	}
	if !config.Failover || config.Slot >= voterCount || target >= voterCount || target == config.Slot {
		return out, errors.New("use a surviving voter config and another voter slot")
	}
	group, err := describe(app, config)
	if err != nil {
		return out, err
	}
	if err = group.ValidateBinding(app); err != nil {
		return out, err
	}
	abs, err := filepath.Abs(dest)
	if err != nil {
		return out, err
	}
	if _, err = os.Lstat(abs); err == nil || !errors.Is(err, os.ErrNotExist) {
		return out, errors.New("choose a new voter directory")
	}
	work, err := os.MkdirTemp(filepath.Dir(abs), ".nb-voter-recovery-")
	if err != nil {
		return out, err
	}
	defer os.RemoveAll(work)
	consensus := filepath.Join(work, elected.FileName)
	if _, err = sqlitereplica.SnapshotFile(ctx, filepath.Join(app.DataDir(), elected.FileName), consensus); err != nil {
		return out, err
	}
	if err = os.Chmod(consensus, 0600); err != nil {
		return out, err
	}
	generation, err := rand.Int(rand.Reader, big.NewInt(1<<40))
	if err != nil {
		return out, err
	}
	out, err = elected.PrepareSeed(ctx, consensus, group.ContractID(), config.Slot, target, generation.Uint64()+1)
	if err != nil {
		return out, err
	}
	if err = sqlitereplica.Verify(ctx, consensus); err != nil {
		return out, err
	}
	path, err := sqlitereplica.Snapshot(ctx, app, filepath.Join(work, "data.db"))
	if err != nil {
		return out, err
	}
	if err = os.Chmod(path, 0600); err != nil {
		return out, err
	}
	m := config.Members[target]
	if err = adoptVoter(ctx, path, m.Node, out); err != nil {
		return out, err
	}
	if err = sqlitereplica.Verify(ctx, path); err != nil {
		return out, err
	}
	if err = copyFiles(filepath.Join(app.DataDir(), "storage"), filepath.Join(work, "storage")); err != nil {
		return out, err
	}
	if err = os.Rename(work, abs); err != nil {
		return out, err
	}
	return out, nil
}
