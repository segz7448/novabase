// Package pitr provides opt-in, embedded SQLite point-in-time recovery.
package pitr

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/benbjohnson/litestream"
	lsfile "github.com/benbjohnson/litestream/file"
	"github.com/segz7448/novabase/apis"
	"github.com/segz7448/novabase/core"
	"github.com/segz7448/novabase/plugins/sqlitereplica"
	"github.com/spf13/cobra"
	"github.com/superfly/ltx"
)

const archivedMeta = ".data.db" + litestream.MetaDirSuffix
const timeLimit = 7 * 24 * time.Hour
const warnBytes = 4 << 30
const snapshotInterval = 6 * time.Hour

type service struct {
	app             core.App
	archive         string
	mu              sync.Mutex
	db              *litestream.DB
	remote          *litestream.Replica
	stop            context.CancelFunc
	done            chan struct{}
	lastSync        time.Time
	archivePressure bool
	note            string
}

type status struct {
	Enabled         bool      `json:"enabled"`
	Healthy         bool      `json:"healthy"`
	Status          string    `json:"status"`
	ArchivePressure bool      `json:"archivePressure"`
	Earliest        time.Time `json:"earliest"`
	Latest          time.Time `json:"latest"`
	ArchivedThrough time.Time `json:"archivedThrough"`
}

func replica(source, archive string) (*litestream.DB, *litestream.Replica) {
	db := litestream.NewDB(source)
	db.MonitorInterval = 0 // this service owns sync scheduling and health
	db.ShutdownSyncTimeout = 2 * time.Second
	client := lsfile.NewReplicaClient(archive)
	r := litestream.NewReplicaWithClient(db, client)
	r.MonitorEnabled = false
	client.Replica = r
	db.Replica = r
	return db, r
}

// Register configures primary SQLite archive handling, not app/backup restores.
func Register(app core.App, root *cobra.Command, archive string) {
	s := &service{app: app, archive: strings.TrimSpace(archive), note: "Recovery is not configured."}
	if s.archive != "" {
		core.WALAutoCheckpoint = 0
	}
	app.OnServe().BindFunc(func(e *core.ServeEvent) error {
		g := e.Router.Group("/api/novabase/pitr").Bind(apis.RequireSuperuserAuth())
		g.GET("", s.httpStatus)
		g.POST("/check", s.httpCheck).Bind(apis.BodyLimit(2048))
		if s.archive != "" {
			if runtime.GOOS == "windows" {
				return errors.New("point-in-time recovery requires Unix filesystem permissions")
			}
			if err := s.start(); err != nil {
				return fmt.Errorf("start point-in-time recovery: %w", err)
			}
		}
		return e.Next()
	})
	if s.archive != "" {
		app.OnBackupRestore().BindFunc(func(e *core.BackupEvent) error {
			return errors.New("disable point-in-time recovery and choose a new archive before restoring a full backup")
		})
		app.OnTerminate().BindFunc(func(e *core.TerminateEvent) error { s.close(); return e.Next() })
	}
	// Internal Litestream staging never belongs in the portable app backup.
	app.OnBackupCreate().BindFunc(func(e *core.BackupEvent) error { e.Exclude = append(e.Exclude, archivedMeta); return e.Next() })
	cmd := &cobra.Command{Use: "pitr", Short: "Check or recover the archived SQLite primary database"}
	var asOf string
	restore := &cobra.Command{Use: "restore OUTPUT", Short: "Write a verified private recovery copy, never overwrite the live database", Args: cobra.ExactArgs(1), Annotations: map[string]string{core.SkipBootstrapAnnotation: "true"}, RunE: func(c *cobra.Command, args []string) error {
		at, err := time.Parse(time.RFC3339Nano, asOf)
		if err != nil {
			return errors.New("use --at with an RFC3339 timestamp, including timezone")
		}
		resolved, err := validatedDir(s.archive, app.DataDir(), false)
		if err != nil {
			return err
		}
		found, err := restoreCopy(c.Context(), app.DataDir(), resolved, args[0], at)
		if err != nil {
			return err
		}
		fmt.Fprintf(c.OutOrStdout(), "Verified primary SQLite recovery copy (archive transaction %s). Live database unchanged.\n", found)
		return nil
	}}
	restore.Flags().StringVar(&asOf, "at", "", "Archived timestamp, RFC3339 including timezone")
	cmd.AddCommand(restore)
	root.AddCommand(cmd)
}

func inside(root, path string) bool {
	r, err := filepath.Rel(root, path)
	return err == nil && r != ".." && !strings.HasPrefix(r, ".."+string(os.PathSeparator))
}

func validatedDir(archive, dataDir string, create bool) (string, error) {
	if archive == "" {
		return "", errors.New("set NOVABASE_PITR_DIR to a private directory outside the live data directory")
	}
	if !filepath.IsAbs(archive) {
		return "", errors.New("recovery archive directory must be absolute")
	}
	parent, err := filepath.EvalSymlinks(filepath.Dir(archive))
	if err != nil {
		return "", err
	}
	candidate := filepath.Join(parent, filepath.Base(archive))
	data, err := filepath.Abs(dataDir)
	if err != nil {
		return "", err
	}
	if resolved, err := filepath.EvalSymlinks(data); err == nil {
		data = resolved
	}
	if inside(data, candidate) || inside(candidate, data) {
		return "", errors.New("use a recovery archive directory separate from the live data directory")
	}
	if create {
		if err := os.Mkdir(candidate, 0700); err != nil && !errors.Is(err, os.ErrExist) {
			return "", err
		}
	}
	st, err := os.Lstat(candidate)
	if err != nil {
		return "", err
	}
	if !st.IsDir() || st.Mode().Perm()&0077 != 0 {
		return "", errors.New("recovery archive must be a private directory, not a link")
	}
	return candidate, nil
}

func (s *service) start() error {
	archive, err := validatedDir(s.archive, s.app.DataDir(), true)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db != nil {
		return errors.New("recovery archive already active")
	}
	db, r := replica(filepath.Join(s.app.DataDir(), "data.db"), archive)
	db.Logger = s.app.Logger().With("subsystem", "pitr")
	if err = db.Open(); err != nil {
		return err
	}
	ctx, cancel := context.WithCancel(context.Background())
	s.stop = cancel
	s.done = make(chan struct{})
	s.db, s.remote = db, r
	s.note = "Waiting for first archived checkpoint."
	if q := core.Quiet(s.app); q != nil {
		s.done = nil
		var lastPrune time.Time
		var run func()
		run = func() {
			if ctx.Err() != nil {
				return
			}
			s.sync(ctx, archive, &lastPrune)
			if ctx.Err() == nil {
				now := time.Now()
				q.Scheduler.Request("pitr.archive", now.Truncate(5*time.Second).Add(5*time.Second), run)
			}
		}
		q.Scheduler.Request("pitr.archive", time.Time{}, run)
	} else {
		go s.loop(ctx, s.done, archive)
	}
	return nil
}
func (s *service) close() {
	s.mu.Lock()
	cancel, done, db := s.stop, s.done, s.db
	s.mu.Unlock()
	if cancel == nil {
		return
	}
	cancel()
	if done != nil {
		<-done
	} else if q := core.Quiet(s.app); q != nil {
		q.Scheduler.Cancel("pitr.archive")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db != db {
		return
	}
	ctx, stop := context.WithTimeout(context.Background(), 5*time.Second)
	defer stop()
	if err := db.Close(ctx); err != nil {
		s.app.Logger().Warn("PITR shutdown sync failed", "error", err)
	}
	s.db, s.remote, s.stop = nil, nil, nil
}
func (s *service) loop(ctx context.Context, done chan struct{}, archive string) {
	defer close(done)
	t := time.NewTicker(time.Second)
	defer t.Stop()
	var lastPrune time.Time
	for {
		s.sync(ctx, archive, &lastPrune)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}
func (s *service) sync(ctx context.Context, archive string, lastPrune *time.Time) {
	contextSync, cancel := context.WithTimeout(ctx, 20*time.Second)
	s.mu.Lock()
	if ctx.Err() != nil || s.db == nil {
		s.mu.Unlock()
		cancel()
		return
	}
	err := s.db.SyncAndWait(contextSync)
	if err == nil && time.Since(*lastPrune) > time.Minute {
		err = s.prune(contextSync, archive)
		*lastPrune = time.Now()
	}
	if err == nil {
		s.lastSync = time.Now().UTC()
		s.note = "Archiving committed SQLite changes."
	} else if ctx.Err() == nil {
		if s.note != "Archiving paused or degraded; check the server log." {
			s.app.Logger().Error("PITR archive degraded", "error", err)
		}
		s.note = "Archiving paused or degraded; check the server log."
	}
	s.mu.Unlock()
	cancel()
}
func (s *service) prune(ctx context.Context, archive string) error {
	status, err := s.db.SyncStatus(ctx)
	if err != nil {
		return err
	}
	if !status.InSync {
		return nil
	}
	prior, err := s.remote.MaxLTXFileInfo(ctx, litestream.SnapshotLevel)
	if err != nil && !errors.Is(err, os.ErrNotExist) && !errors.Is(err, io.EOF) {
		return err
	}
	if (prior.MaxTXID == 0 || time.Since(prior.CreatedAt) > snapshotInterval) && prior.MaxTXID != status.RemoteTXID {
		if _, err = s.db.Snapshot(ctx); err != nil {
			return err
		}
	}
	floor, err := s.db.EnforceSnapshotRetention(ctx, time.Now().Add(-timeLimit))
	if err != nil {
		return err
	}
	if floor > 0 {
		for level := 0; level < litestream.SnapshotLevel; level++ {
			if err := s.db.EnforceRetentionByTXID(ctx, level, floor); err != nil {
				return err
			}
		}
	}
	var bytes int64
	for _, dir := range []string{archive, filepath.Join(s.app.DataDir(), archivedMeta)} {
		err = filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
			if errors.Is(err, os.ErrNotExist) {
				return nil
			}
			if err != nil {
				return err
			}
			if !d.Type().IsRegular() {
				return nil
			}
			i, err := d.Info()
			if err != nil {
				return err
			}
			bytes += i.Size()
			return nil
		})
		if err != nil {
			return err
		}
	}
	s.archivePressure = bytes >= warnBytes
	return nil
}

func (s *service) httpStatus(e *core.RequestEvent) error {
	e.Response.Header().Set("Cache-Control", "no-store")
	s.mu.Lock()
	defer s.mu.Unlock()
	out := status{Enabled: s.archive != "", Status: s.note, ArchivePressure: s.archivePressure, ArchivedThrough: s.lastSync, Healthy: s.db != nil && !s.lastSync.IsZero() && time.Since(s.lastSync) < 30*time.Second && s.note == "Archiving committed SQLite changes."}
	if s.remote != nil {
		var err error
		out.Earliest, out.Latest, err = s.remote.TimeBounds(e.Request.Context())
		if err != nil {
			out.Healthy = false
			out.Status = "Archive metadata not readable."
		}
	}
	return e.JSON(200, out)
}
func (s *service) httpCheck(e *core.RequestEvent) error {
	e.Response.Header().Set("Cache-Control", "no-store")
	var in struct {
		At string `json:"at"`
	}
	if e.BindBody(&in) != nil {
		return e.BadRequestError("Supply an RFC3339 timestamp.", nil)
	}
	at, err := time.Parse(time.RFC3339Nano, in.At)
	if err != nil {
		return e.BadRequestError("Supply an RFC3339 timestamp.", nil)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.remote == nil {
		return e.Error(409, "Recovery archive is not enabled.", nil)
	}
	a, b, err := s.remote.TimeBounds(e.Request.Context())
	if err != nil {
		return e.InternalServerError("Archive metadata not readable.", nil)
	}
	if a.IsZero() || at.Before(a) || at.After(b) {
		return e.Error(409, "The time is outside the currently archived range.", nil)
	}
	plan, err := litestream.CalcRestorePlan(e.Request.Context(), s.remote.Client, 0, at.Add(time.Nanosecond), s.app.Logger())
	if err != nil || len(plan) == 0 {
		return e.Error(409, "A contiguous archive plan could not be confirmed for that time.", nil)
	}
	return e.JSON(200, map[string]any{"requested": at, "checkpoint": plan[len(plan)-1].CreatedAt, "segments": len(plan), "message": "Recovery plan found. Restore to a private copy to verify database integrity."})
}

func restoreCopy(ctx context.Context, data, archive, output string, at time.Time) (ltx.TXID, error) {
	target, err := filepath.Abs(output)
	if err != nil {
		return 0, err
	}
	parent, err := filepath.EvalSymlinks(filepath.Dir(target))
	if err != nil {
		return 0, err
	}
	target = filepath.Join(parent, filepath.Base(target))
	abs, err := filepath.Abs(data)
	if err != nil {
		return 0, err
	}
	if r, e := filepath.EvalSymlinks(abs); e == nil {
		abs = r
	}
	if inside(abs, target) || inside(archive, target) {
		return 0, errors.New("restore output must be outside the live data and archive directories")
	}
	if _, err := os.Lstat(target); !errors.Is(err, os.ErrNotExist) {
		return 0, errors.New("restore destination already exists or cannot be checked")
	}
	work, err := os.MkdirTemp(parent, ".novabase-recovery-")
	if err != nil {
		return 0, err
	}
	defer os.RemoveAll(work)
	private := filepath.Join(work, "data.db")
	_, r := replica(filepath.Join(abs, "data.db"), archive)
	opts := litestream.NewRestoreOptions()
	opts.OutputPath = private
	opts.Timestamp = at.Add(time.Nanosecond) // Litestream chooses checkpoints strictly before; NovaBase includes equality.
	opts.IntegrityCheck = litestream.IntegrityCheckFull
	tx, err := r.RestoreWithTXID(ctx, opts)
	if err != nil {
		return 0, err
	}
	if err = os.Chmod(private, 0400); err != nil {
		return 0, err
	}
	if err = sqlitereplica.Verify(ctx, private); err != nil {
		return 0, err
	}
	db, err := sqlitereplica.OpenReadOnly(private)
	if err != nil {
		return 0, err
	}
	defer db.Close()
	var check string
	if err = db.QueryRowContext(ctx, `SELECT name FROM sqlite_schema WHERE type='table' AND name='_collections'`).Scan(&check); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return 0, errors.New("recovery copy is not a NovaBase primary database")
		}
		return 0, err
	}
	if err = os.Link(private, target); err != nil {
		return 0, err
	}
	return tx, nil
}
