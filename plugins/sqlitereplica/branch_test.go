package sqlitereplica

import (
	"context"
	"database/sql"
	"errors"
	"io"
	"os"
	"path/filepath"
	"testing"

	_ "modernc.org/sqlite"
)

func copyTestFile(source, dest string) error {
	in, err := os.Open(source)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dest, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	_, err = io.Copy(out, in)
	return errors.Join(err, out.Close())
}

func TestBranchCopiesCommittedWALAndDiverges(t *testing.T) {
	for _, kind := range []string{"reflink-seam", "portable"} {
		t.Run(kind, func(t *testing.T) {
			ctx := context.Background()
			root := t.TempDir()
			source := filepath.Join(root, "data.db")
			parent, err := sql.Open("sqlite", source)
			if err != nil {
				t.Fatal(err)
			}
			defer parent.Close()
			parent.SetMaxOpenConns(1)
			if _, err = parent.Exec(`PRAGMA journal_mode=WAL; PRAGMA wal_autocheckpoint=0;
				CREATE TABLE items(name TEXT PRIMARY KEY); INSERT INTO items VALUES ('before fork')`); err != nil {
				t.Fatal(err)
			}
			wal, err := os.Stat(source + "-wal")
			if err != nil || wal.Size() == 0 {
				t.Fatalf("test requires uncheckpointed data: %v", err)
			}
			clone := copyTestFile
			want := "reflink"
			if kind == "portable" {
				clone = func(string, string) error { return errNoReflink }
				want = "sqlite-copy"
			}
			target := filepath.Join(root, "child")
			branch, err := createBranch(ctx, source, target, false, clone)
			if err != nil {
				t.Fatal(err)
			}
			if branch.Method != want || branch.Database != filepath.Join(target, BranchName) {
				t.Fatal(branch)
			}
			if _, err := createBranch(ctx, source, target, false, clone); !errors.Is(err, os.ErrExist) {
				t.Fatalf("must not overwrite branch: %v", err)
			}
			if _, err = parent.Exec(`INSERT INTO items VALUES ('parent only')`); err != nil {
				t.Fatal(err)
			}
			child, err := sql.Open("sqlite", branch.Database)
			if err != nil {
				t.Fatal(err)
			}
			defer child.Close()
			var before string
			if err = child.QueryRow(`SELECT group_concat(name) FROM items`).Scan(&before); err != nil || before != "before fork" {
				t.Fatalf("wrong fork snapshot: %q %v", before, err)
			}
			if _, err = child.Exec(`INSERT INTO items VALUES ('branch only')`); err != nil {
				t.Fatal(err)
			}
			var leaked int
			if err = parent.QueryRow(`SELECT count(*) FROM items WHERE name='branch only'`).Scan(&leaked); err != nil || leaked != 0 {
				t.Fatalf("branch altered source: %d %v", leaked, err)
			}
			if err = Verify(ctx, branch.Database); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestStrictBranchDoesNotFallBack(t *testing.T) {
	root := t.TempDir()
	source := filepath.Join(root, "data.db")
	db, err := sql.Open("sqlite", source)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err = db.Exec(`PRAGMA journal_mode=WAL; CREATE TABLE x(id)`); err != nil {
		t.Fatal(err)
	}
	dest := filepath.Join(root, "child")
	if _, err = createBranch(context.Background(), source, dest, true, func(string, string) error { return errNoReflink }); !errors.Is(err, errNoReflink) {
		t.Fatal(err)
	}
	if _, err = os.Stat(dest); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("failed creation left published directory: %v", err)
	}
}

func TestWALWriterCannotChangeSnapshotDuringClone(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	source := filepath.Join(root, "data.db")
	parent, err := sql.Open("sqlite", source+"?_pragma=busy_timeout(25)")
	if err != nil {
		t.Fatal(err)
	}
	defer parent.Close()
	if _, err = parent.Exec(`PRAGMA journal_mode=WAL; CREATE TABLE items(n INTEGER); INSERT INTO items VALUES(1)`); err != nil {
		t.Fatal(err)
	}
	var checked bool
	clone := func(src, dst string) error {
		if src == source {
			if _, writeErr := parent.Exec(`INSERT INTO items VALUES(2)`); writeErr == nil {
				t.Error("a second writer changed the frozen WAL")
			}
			checked = true
		}
		return copyTestFile(src, dst)
	}
	out, err := createBranch(ctx, source, filepath.Join(root, "child"), true, clone)
	if err != nil || !checked {
		t.Fatalf("clone: %v %v", out, err)
	}
	if _, err = parent.Exec(`INSERT INTO items VALUES(3)`); err != nil {
		t.Fatal(err)
	}
	view, err := OpenReadOnly(out.Database)
	if err != nil {
		t.Fatal(err)
	}
	defer view.Close()
	var sum int
	if err = view.QueryRow(`SELECT sum(n) FROM items`).Scan(&sum); err != nil || sum != 1 {
		t.Fatalf("snapshot crossed writer boundary: %d %v", sum, err)
	}
}

func TestActualReflinkWhenSupported(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	source := filepath.Join(root, "data.db")
	parent, err := sql.Open("sqlite", source)
	if err != nil {
		t.Fatal(err)
	}
	defer parent.Close()
	if _, err = parent.Exec(`PRAGMA journal_mode=WAL; CREATE TABLE items(id INTEGER); INSERT INTO items VALUES(100)`); err != nil {
		t.Fatal(err)
	}
	out, err := CreateBranch(ctx, source, filepath.Join(root, "fork"), true)
	if errors.Is(err, errNoReflink) {
		t.Skip("filesystem does not accept shared-block cloning")
	}
	if err != nil {
		t.Fatal(err)
	}
	fork, err := sql.Open("sqlite", out.Database)
	if err != nil {
		t.Fatal(err)
	}
	defer fork.Close()
	if _, err = fork.Exec(`INSERT INTO items VALUES(101)`); err != nil {
		t.Fatal(err)
	}
	var count int
	if err = parent.QueryRow(`SELECT count(*) FROM items`).Scan(&count); err != nil || count != 1 {
		t.Fatalf("source mutated: %d %v", count, err)
	}
}
