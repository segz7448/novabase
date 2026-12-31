// Package sqlitereplica creates verified, point-in-time SQLite copies for reads
// and reporting. It does not replicate transaction streams or application state.
package sqlitereplica

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"

	"github.com/segz7448/novabase/core"
	"github.com/spf13/cobra"
)

func Register(app core.App, root *cobra.Command) {
	cmd := &cobra.Command{Use: "replica", Short: "Manage point-in-time, read-only SQLite replicas"}
	cmd.AddCommand(&cobra.Command{Use: "snapshot OUTPUT", Short: "Create and verify a new data.db replica without overwriting an existing file", Args: cobra.ExactArgs(1), Annotations: map[string]string{core.SkipBootstrapAnnotation: "true"}, RunE: func(cmd *cobra.Command, args []string) error {
		if _, err := Snapshot(cmd.Context(), app, args[0]); err != nil {
			return err
		}
		fmt.Fprintln(cmd.OutOrStdout(), "Verified read-only SQLite snapshot created.")
		return nil
	}})
	cmd.AddCommand(&cobra.Command{Use: "verify FILE", Short: "Run SQLite integrity_check on a read-only snapshot", Args: cobra.ExactArgs(1), Annotations: map[string]string{core.SkipBootstrapAnnotation: "true"}, RunE: func(cmd *cobra.Command, args []string) error {
		if err := Verify(cmd.Context(), args[0]); err != nil {
			return err
		}
		fmt.Fprintln(cmd.OutOrStdout(), "SQLite integrity check passed.")
		return nil
	}})
	root.AddCommand(cmd)
}

// Snapshot uses SQLite's online VACUUM INTO snapshot. It produces data.db only,
// excluding auxiliary.db, files and settings stored outside the primary DB.
// Caller must keep the resulting file private: SQL reads bypass API rules.
func Snapshot(ctx context.Context, app core.App, path string) (string, error) {
	if app.TxInfo() != nil {
		return "", errors.New("SQLite snapshot must run outside a transaction")
	}
	return SnapshotFile(ctx, filepath.Join(app.DataDir(), "data.db"), path)
}

// SnapshotFile copies a SQLite database without starting NOVABASE.
func SnapshotFile(ctx context.Context, source, path string) (string, error) {
	target, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	if _, err := os.Lstat(target); err == nil || !errors.Is(err, os.ErrNotExist) {
		if err == nil {
			err = errors.New("snapshot destination already exists")
		}
		return "", err
	}
	parent, err := filepath.EvalSymlinks(filepath.Dir(target))
	if err != nil {
		return "", err
	}
	target = filepath.Join(parent, filepath.Base(target))
	// Temporary sibling directory protects the complete copy until all checks pass.
	work, err := os.MkdirTemp(parent, ".novabase-replica-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(work)
	copy := filepath.Join(work, "snapshot.sqlite")
	db, err := OpenReadOnly(source)
	if err != nil {
		return "", err
	}
	defer db.Close()
	if _, err := db.ExecContext(ctx, "VACUUM INTO ?", copy); err != nil {
		return "", err
	}
	// Flush through a writable handle before the copy becomes read-only:
	// Windows refuses to flush a handle without write access.
	data, err := os.OpenFile(copy, os.O_RDWR, 0)
	if err != nil {
		return "", err
	}
	err = data.Sync()
	closeErr := data.Close()
	if err != nil || closeErr != nil {
		return "", errors.Join(err, closeErr)
	}
	if err := os.Chmod(copy, 0400); err != nil {
		return "", err
	}
	if err := Verify(ctx, copy); err != nil {
		return "", err
	}
	if err := os.Link(copy, target); err != nil {
		return "", fmt.Errorf("publish SQLite snapshot without overwrite: %w", err)
	}
	return target, nil
}

// Verify opens a regular file with SQLite read-only mode and checks integrity.
func Verify(ctx context.Context, path string) error {
	db, err := OpenReadOnly(path)
	if err != nil {
		return err
	}
	defer db.Close()
	rows, err := db.QueryContext(ctx, "PRAGMA integrity_check")
	if err != nil {
		return err
	}
	defer rows.Close()
	n := 0
	for rows.Next() {
		var status string
		if err := rows.Scan(&status); err != nil {
			return err
		}
		if status != "ok" {
			return errors.New("SQLite integrity check failed")
		}
		n++
	}
	if n != 1 {
		return errors.New("unexpected SQLite integrity result")
	}
	return rows.Err()
}

// OpenReadOnly opens an existing SQLite database without write access.
// URIPath formats an absolute file path for a "file:" SQLite URI. A Windows
// drive letter needs a leading slash, or SQLite reads it as the URI authority.
func URIPath(abs string) string {
	p := filepath.ToSlash(abs)
	if len(p) >= 2 && p[1] == ':' {
		return "/" + p
	}
	return p
}

func OpenReadOnly(path string) (*sql.DB, error) {
	a, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	info, err := os.Stat(a)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Size() == 0 {
		return nil, errors.New("expected a nonempty regular SQLite file")
	}
	uri := (&url.URL{Scheme: "file", Path: URIPath(a), RawQuery: "mode=ro&_pragma=busy_timeout(10000)&_defensive=1"}).String()
	return sql.Open("sqlite", uri)
}
