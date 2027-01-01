// Package recovery performs SQLite migration rehearsal and backup checks without
// opening or replacing a live NOVABASE store for writes.
package recovery

import (
	"archive/zip"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/segz7448/novabase/core"
	"github.com/segz7448/novabase/plugins/backupcrypt"
	"github.com/segz7448/novabase/plugins/sqlitereplica"
	"github.com/spf13/cobra"
)

const maxExtractBytes int64 = 2 << 30

var offline = map[string]string{core.SkipBootstrapAnnotation: "true"}

func Register(app core.App, root *cobra.Command) {
	var dir string
	cmd := &cobra.Command{Use: "rehearse-migrations", Short: "Apply trusted migrations to an isolated SQLite rehearsal copy", Long: "Apply trusted migrations to a private SQLite copy. This command is not a code sandbox; run only scripts you already trust, without external side effects.", SilenceUsage: true, Args: cobra.NoArgs, Annotations: offline, RunE: func(cmd *cobra.Command, _ []string) error {
		if dir == "" {
			dir = filepath.Join(filepath.Dir(app.DataDir()), "pb_migrations")
		}
		dir, err := filepath.Abs(dir)
		if err != nil {
			return err
		}
		if s, err := os.Stat(dir); err != nil || !s.IsDir() {
			return errors.New("migration folder is missing; set --migration-source explicitly")
		}
		ctx, cancel := context.WithTimeout(cmd.Context(), 5*time.Minute)
		defer cancel()
		changes, err := rehearse(ctx, app.DataDir(), dir)
		if err != nil {
			return err
		}
		for _, c := range changes {
			fmt.Fprintln(cmd.OutOrStdout(), c)
		}
		fmt.Fprintln(cmd.OutOrStdout(), "Migration rehearsal passed on an isolated SQLite copy; primary database was opened read-only by the rehearsal command.")
		return nil
	}}
	cmd.Flags().StringVar(&dir, "migration-source", "", "Folder containing trusted application migration scripts")
	root.AddCommand(cmd)
	root.AddCommand(&cobra.Command{Use: "verify-backup ZIP", Short: "Check SQLite integrity, isolated startup, and sign-in readiness", SilenceUsage: true, Args: cobra.ExactArgs(1), Annotations: offline, RunE: func(cmd *cobra.Command, args []string) error {
		ctx, cancel := context.WithTimeout(cmd.Context(), 5*time.Minute)
		defer cancel()
		n, err := verifyBackup(ctx, args[0], app)
		if err != nil {
			return err
		}
		fmt.Fprintf(cmd.OutOrStdout(), "Restored and checked %d archive entries in an isolated copy. Both SQLite databases passed integrity checks, and NovaBase health, collections, superusers, and sign-in readiness passed.\n", n)
		return nil
	}})
}

func rehearse(ctx context.Context, sourceDir, migrations string) ([]string, error) {
	sandbox, err := os.MkdirTemp("", "nb-migration-rehearsal-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(sandbox)
	data := filepath.Join(sandbox, "data")
	scripts := filepath.Join(sandbox, "migrations")
	hooks := filepath.Join(sandbox, "empty-hooks")
	funcs := filepath.Join(sandbox, "empty-functions")
	for _, folder := range []string{data, scripts, hooks, funcs} {
		if err := os.Mkdir(folder, 0700); err != nil {
			return nil, err
		}
	}
	for _, name := range []string{"data.db", "auxiliary.db"} {
		dst := filepath.Join(data, name)
		if _, err := sqlitereplica.SnapshotFile(ctx, filepath.Join(sourceDir, name), dst); err != nil {
			return nil, fmt.Errorf("copy %s: %w", name, err)
		}
		if err := os.Chmod(dst, 0600); err != nil {
			return nil, err
		}
	}
	entries, err := os.ReadDir(migrations)
	if err != nil {
		return nil, err
	}
	var copied int
	var total int64
	for _, entry := range entries {
		if entry.IsDir() || (!strings.HasSuffix(entry.Name(), ".js") && !strings.HasSuffix(entry.Name(), ".ts")) {
			continue
		}
		if !entry.Type().IsRegular() {
			return nil, errors.New("migration scripts must be regular files, not links")
		}
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		f, err := os.Open(filepath.Join(migrations, entry.Name()))
		if err != nil {
			return nil, err
		}
		st, err := f.Stat()
		if err != nil || st.Size() > 8<<20 {
			f.Close()
			return nil, errors.New("migration script exceeds the copy limit")
		}
		df, err := os.OpenFile(filepath.Join(scripts, entry.Name()), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		if err != nil {
			f.Close()
			return nil, err
		}
		n, writeErr := io.Copy(df, io.LimitReader(f, (8<<20)+1))
		err = errors.Join(writeErr, df.Close(), f.Close())
		if err != nil {
			return nil, err
		}
		total += n
		copied++
		if n > 8<<20 || n != st.Size() || total > 128<<20 || copied > 1000 {
			return nil, errors.New("migration inputs changed or exceeded the copy limits")
		}
	}
	before, err := schema(ctx, filepath.Join(data, "data.db"))
	if err != nil {
		return nil, err
	}
	executable, err := os.Executable()
	if err != nil {
		return nil, err
	}
	child := exec.CommandContext(ctx, executable, "migrate", "up", "--dir", data, "--migrationsDir", scripts, "--hooksDir", hooks, "--functionsDir", funcs, "--hooksWatch=false", "--automigrate=false")
	child.Dir = sandbox
	// Carry the host runtime essentials, but no provider secrets or app env settings.
	for _, k := range []string{"PATH", "SYSTEMROOT", "WINDIR", "LANG", "TZ"} {
		if v, ok := os.LookupEnv(k); ok {
			child.Env = append(child.Env, k+"="+v)
		}
	}
	child.Env = append(child.Env, "HOME="+sandbox, "TMPDIR="+sandbox, "TEMP="+sandbox, "TMP="+sandbox)
	if err := child.Run(); err != nil {
		return nil, fmt.Errorf("migration failed on the rehearsal copy (%w); primary database was opened read-only by the rehearsal command", err)
	}
	after, err := schema(ctx, filepath.Join(data, "data.db"))
	if err != nil {
		return nil, err
	}
	for _, name := range []string{"data.db", "auxiliary.db"} {
		if err := sqlitereplica.Verify(ctx, filepath.Join(data, name)); err != nil {
			return nil, fmt.Errorf("post-migration integrity check: %w", err)
		}
	}
	out := []string{}
	for name, d := range after {
		if prev, ok := before[name]; !ok {
			out = append(out, "Added: "+name)
		} else if prev != d {
			out = append(out, "Review changed: "+name)
		}
	}
	for name := range before {
		if _, ok := after[name]; !ok {
			out = append(out, "Review removed: "+name)
		}
	}
	sort.Strings(out)
	if len(out) == 0 {
		out = append(out, "No SQLite schema changes detected.")
	}
	return out, nil
}

func schema(ctx context.Context, path string) (map[string]string, error) {
	db, err := sqlitereplica.OpenReadOnly(path)
	if err != nil {
		return nil, err
	}
	defer db.Close()
	rows, err := db.QueryContext(ctx, `SELECT type, name, coalesce(sql,'') FROM sqlite_schema WHERE name NOT LIKE 'sqlite_%'`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var typ, name, definition string
		if err := rows.Scan(&typ, &name, &definition); err != nil {
			return nil, err
		}
		out[typ+" "+name] = definition
	}
	return out, rows.Err()
}

func verifyBackup(ctx context.Context, src string, sources ...core.App) (int, error) {
	src, done, err := backupcrypt.Plaintext(ctx, src)
	if err != nil {
		return 0, err
	}
	defer done()
	zr, err := zip.OpenReader(src)
	if err != nil {
		return 0, err
	}
	defer zr.Close()
	if len(zr.File) > 100000 {
		return 0, errors.New("backup contains too many entries")
	}
	root, err := os.MkdirTemp("", "nb-verify-backup-")
	if err != nil {
		return 0, err
	}
	defer os.RemoveAll(root)
	remaining := maxExtractBytes
	seen := map[string]bool{}
	n := 0
	for _, f := range zr.File {
		if err := ctx.Err(); err != nil {
			return n, err
		}
		name := strings.TrimSuffix(f.Name, "/")
		if !filepath.IsLocal(name) || strings.Contains(name, "\\") || filepath.ToSlash(filepath.Clean(name)) != name || seen[name] {
			return n, errors.New("unsafe or duplicate archive entry")
		}
		seen[name] = true
		if name == recoveryKeyDir || strings.HasPrefix(name, recoveryKeyDir+"/") {
			return n, errors.New("backup unexpectedly includes local settings keys")
		}
		if f.FileInfo().IsDir() {
			if err := os.MkdirAll(filepath.Join(root, name), 0700); err != nil {
				return n, err
			}
			continue
		}
		if !f.Mode().IsRegular() || f.UncompressedSize64 > uint64(remaining) {
			return n, errors.New("backup extraction limit exceeded or invalid archive entry")
		}
		dst := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(dst), 0700); err != nil {
			return n, err
		}
		if err := extract(ctx, f, dst, remaining); err != nil {
			return n, err
		}
		remaining -= int64(f.UncompressedSize64)
		n++
	}
	for _, entry := range []struct{ file, table string }{{"data.db", "_collections"}, {"auxiliary.db", "_logs"}} {
		path := filepath.Join(root, entry.file)
		if err := sqlitereplica.Verify(ctx, path); err != nil {
			return n, fmt.Errorf("%s: %w", entry.file, err)
		}
		tables, err := schema(ctx, path)
		if err != nil {
			return n, fmt.Errorf("%s: %w", entry.file, err)
		}
		if _, ok := tables["table "+entry.table]; !ok {
			return n, fmt.Errorf("%s: required application table %s missing", entry.file, entry.table)
		}
	}
	if err := bootBackupProof(ctx, root, sources...); err != nil {
		return n, err
	}
	return n, nil
}

func extract(ctx context.Context, src *zip.File, dst string, budget int64) error {
	r, err := src.Open()
	if err != nil {
		return err
	}
	defer r.Close()
	w, err := os.OpenFile(dst, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	n, err := io.Copy(w, io.LimitReader(contextReader{ctx: ctx, r: r}, min(budget, int64(src.UncompressedSize64))+1))
	if err := errors.Join(err, w.Close()); err != nil {
		return err
	}
	if n != int64(src.UncompressedSize64) {
		return errors.New("backup entry size mismatch")
	}
	return nil
}

type contextReader struct {
	ctx context.Context
	r   io.Reader
}

func (r contextReader) Read(p []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.r.Read(p)
}
