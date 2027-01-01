package sqlitereplica

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/url"
	"os"
	"path/filepath"
	"time"

	"github.com/segz7448/novabase/core"
	"github.com/spf13/cobra"
)

const BranchName = "branch.db"

var errNoReflink = errors.New("this filesystem cannot create a shared-block branch")

type BranchResult struct {
	Database string `json:"database"`
	Method   string `json:"method"`
}

func RegisterBranch(app core.App, root *cobra.Command) {
	cmd := &cobra.Command{Use: "branch", Short: "Create isolated writable SQLite branches"}
	var requireReflink bool
	create := &cobra.Command{Use: "create DIRECTORY", Short: "Fork data.db into a new private directory", Args: cobra.ExactArgs(1),
		Annotations: map[string]string{core.SkipBootstrapAnnotation: "true"}, RunE: func(cmd *cobra.Command, args []string) error {
			r, err := CreateBranch(cmd.Context(), filepath.Join(app.DataDir(), "data.db"), args[0], requireReflink)
			if err != nil {
				return err
			}
			return json.NewEncoder(cmd.OutOrStdout()).Encode(r)
		}}
	create.Flags().BoolVar(&requireReflink, "require-reflink", false, "Fail rather than copy the database if shared-block cloning is unavailable")
	cmd.AddCommand(create)
	root.AddCommand(cmd)
}

type cloneFile func(string, string) error

// CreateBranch does not start a server, restore a backup, or change the live
// database. branch.db is not a NovaBase server data directory: opening a
// branch cannot start the parent's jobs or inherit its live instance identity.
func CreateBranch(ctx context.Context, source, dest string, requireReflink bool) (BranchResult, error) {
	return createBranch(ctx, source, dest, requireReflink, sharedClone)
}

func createBranch(ctx context.Context, source, dest string, requireReflink bool, clone cloneFile) (BranchResult, error) {
	var out BranchResult
	source, err := filepath.Abs(source)
	if err != nil {
		return out, err
	}
	fi, err := os.Stat(source)
	if err != nil {
		return out, err
	}
	if !fi.Mode().IsRegular() || fi.Size() == 0 {
		return out, errors.New("expected a nonempty regular SQLite database")
	}
	dest, err = filepath.Abs(dest)
	if err != nil {
		return out, err
	}
	if err = os.Mkdir(dest, 0700); err != nil {
		return out, err
	}
	// A failed operation only cleans up its own files, never recursively
	// deletes an operator's directory or anything the parent already held.
	published := false
	defer func() {
		if !published {
			_ = os.Remove(dest)
		}
	}()
	work, err := os.MkdirTemp(filepath.Dir(dest), ".nb-branch-")
	if err != nil {
		return out, err
	}
	defer os.RemoveAll(work)
	copy := filepath.Join(work, BranchName)
	method := "reflink"
	if err = reflinkBranch(ctx, source, copy, clone); err != nil {
		if requireReflink || !errors.Is(err, errNoReflink) {
			return out, err
		}
		_ = os.Remove(copy)
		_ = os.Remove(copy + "-wal")
		if _, err = SnapshotFile(ctx, source, copy); err != nil {
			return out, err
		}
		if err = os.Chmod(copy, 0600); err != nil {
			return out, err
		}
		method = "sqlite-copy"
	}
	if err = checkBranch(ctx, copy); err != nil {
		return out, err
	}
	for _, path := range []string{copy, copy + "-wal"} {
		f, err := os.OpenFile(path, os.O_RDWR, 0)
		if path != copy && errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return out, err
		}
		if err = errors.Join(f.Sync(), f.Close()); err != nil {
			return out, err
		}
	}
	// Write the WAL first, if present. The public database pathname is created
	// last, so a successful open can never see just half a branch. A directory
	// abandoned by interruption is incomplete if it has no branch.db.
	wal := filepath.Join(dest, BranchName+"-wal")
	if err = os.Link(copy+"-wal", wal); err != nil && !errors.Is(err, os.ErrNotExist) {
		return out, err
	}
	db := filepath.Join(dest, BranchName)
	if err = os.Link(copy, db); err != nil {
		if _, statErr := os.Stat(copy + "-wal"); statErr == nil {
			_ = os.Remove(wal)
		}
		return out, err
	}
	published = true
	return BranchResult{Database: db, Method: method}, nil
}

func reflinkBranch(ctx context.Context, source, dest string, clone cloneFile) error {
	// In WAL mode this briefly holds SQLite's writer lock, which also prevents
	// resetting or truncating the WAL. A checkpoint may update the database
	// file, but only using frames in that same frozen WAL; opening both cloned
	// files replays the complete committed state. Never clone -shm, which is
	// process-local state and is rebuilt on open.
	u := (&url.URL{Scheme: "file", Path: URIPath(source), RawQuery: "mode=rw&_pragma=busy_timeout(75)&_defensive=1"}).String()
	db, err := sql.Open("sqlite", u)
	if err != nil {
		return err
	}
	defer db.Close()
	conn, err := db.Conn(ctx)
	if err != nil {
		return err
	}
	defer conn.Close()
	if _, err = conn.ExecContext(ctx, "BEGIN IMMEDIATE"); err != nil {
		return err
	}
	defer func() {
		c, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		_, _ = conn.ExecContext(c, "ROLLBACK")
	}()
	var mode string
	if err = conn.QueryRowContext(ctx, "PRAGMA journal_mode").Scan(&mode); err != nil {
		return err
	}
	if mode != "wal" {
		return errNoReflink
	}
	if err = clone(source, dest); err != nil {
		return err
	}
	if wal, err := os.Stat(source + "-wal"); err == nil && wal.Size() > 0 {
		if err = clone(source+"-wal", dest+"-wal"); err != nil {
			return err
		}
	} else if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

func checkBranch(ctx context.Context, path string) error {
	// Read enough to open the schema and WAL. Do not scan a potentially huge
	// reflink: the full-copy fallback already ran SQLite integrity_check.
	db, err := OpenReadOnly(path)
	if err != nil {
		return err
	}
	defer db.Close()
	var schema int
	return db.QueryRowContext(ctx, "PRAGMA schema_version").Scan(&schema)
}
