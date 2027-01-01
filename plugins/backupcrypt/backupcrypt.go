// Package backupcrypt lets the owner encrypt backups. It does nothing unless
// asked: with no environment variable set, backups stay plain zip files.
//
//	NOVABASE_BACKUP_ENCRYPTION  aes-256-gcm, xchacha20-poly1305 or aegis-256
//	NOVABASE_BACKUP_KEY_FILE    key files, comma separated; the first protects
//	                            new backups and all of them open old ones
package backupcrypt

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/segz7448/novabase/core"
	"github.com/segz7448/novabase/tools/seal"
	"github.com/spf13/cobra"
)

const (
	envAlgorithm = "NOVABASE_BACKUP_ENCRYPTION"
	envKeys      = "NOVABASE_BACKUP_KEY_FILE"
)

func keyFiles() (out []string) {
	for _, p := range strings.Split(os.Getenv(envKeys), ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

func loadKeys() (*seal.LocalKeys, error) {
	var keys [][]byte
	defer func() {
		for _, k := range keys {
			clear(k)
		}
	}()
	for _, path := range keyFiles() {
		key, err := seal.ReadKeyFile(path)
		if err != nil {
			return nil, err
		}
		keys = append(keys, key)
	}
	if len(keys) == 0 {
		return nil, fmt.Errorf("set %s to a key file; `novabase encryption keygen <file>` makes one", envKeys)
	}
	return seal.NewLocalKeys(keys...)
}

// inside reports whether path is dir or lies below it, following links.
func inside(path, dir string) bool {
	resolve := func(p string) string {
		p, _ = filepath.Abs(p)
		if r, err := filepath.EvalSymlinks(p); err == nil {
			return r
		}
		return p
	}
	rel, err := filepath.Rel(resolve(dir), resolve(path))
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// Register applies the owner's choice to every backup and restore, and adds
// the "encryption" commands. A choice that cannot be honored is an error, so
// that a server never writes a plain backup by mistake.
func Register(app core.App, root *cobra.Command) error {
	root.AddCommand(command())

	algorithm := seal.Algorithm(strings.TrimSpace(os.Getenv(envAlgorithm)))
	if algorithm == "off" || algorithm == "none" {
		algorithm = ""
	}
	if algorithm == "" && len(keyFiles()) == 0 {
		return nil
	}
	if algorithm != "" {
		if err := seal.Available(algorithm); err != nil {
			return err
		}
	}
	keys, err := loadKeys()
	if err != nil {
		return err
	}

	// a key kept with the data would travel inside the backups it protects
	checkPlace := func(a core.App) error {
		for _, path := range keyFiles() {
			if inside(path, a.DataDir()) {
				return errors.New("keep the backup key file outside the data directory")
			}
		}
		return nil
	}
	app.OnBootstrap().BindFunc(func(e *core.BootstrapEvent) error {
		if err := checkPlace(e.App); err != nil {
			return err
		}
		return e.Next()
	})
	if algorithm != "" {
		app.OnBackupCreate().BindFunc(func(e *core.BackupEvent) error {
			ctx := e.Context
			e.Seal = func(w io.Writer) (io.WriteCloser, error) { return seal.NewWriter(ctx, w, algorithm, keys) }
			return e.Next()
		})
	}
	app.OnBackupRestore().BindFunc(func(e *core.BackupEvent) error {
		ctx := e.Context
		e.Unseal = func(r io.Reader) (io.Reader, error) { return seal.NewReader(ctx, r, keys) }
		return e.Next()
	})
	return nil
}

// Plaintext returns a path to the zip archive of a backup file. An encrypted
// one is decrypted into a private temporary file that done removes.
func Plaintext(ctx context.Context, path string) (zipPath string, done func(), err error) {
	f, err := os.Open(path)
	if err != nil {
		return "", nil, err
	}
	defer f.Close()
	head := make([]byte, 8)
	n, _ := io.ReadFull(f, head)
	if !seal.IsSealed(head[:n]) {
		return path, func() {}, nil
	}
	dir, err := os.MkdirTemp("", "nb-open-backup-")
	if err != nil {
		return "", nil, err
	}
	out := filepath.Join(dir, "backup.zip")
	if err := decrypt(ctx, path, out); err != nil {
		_ = os.RemoveAll(dir)
		return "", nil, err
	}
	return out, func() { _ = os.RemoveAll(dir) }, nil
}

// decrypt writes out only if the whole of in is authentic.
func decrypt(ctx context.Context, in, out string) (err error) {
	keys, err := loadKeys()
	if err != nil {
		return err
	}
	src, err := os.Open(in)
	if err != nil {
		return err
	}
	defer src.Close()
	plain, err := seal.NewReader(ctx, src, keys)
	if err != nil {
		return err
	}
	if _, err := os.Lstat(out); err == nil {
		return errors.New("the output file already exists")
	}
	temp, err := os.CreateTemp(filepath.Dir(out), ".nb-decrypt-*")
	if err != nil {
		return err
	}
	defer os.Remove(temp.Name())
	defer temp.Close()
	if _, err := io.Copy(temp, plain); err != nil {
		return err
	}
	if err := errors.Join(temp.Sync(), temp.Close()); err != nil {
		return err
	}
	// Link refuses to replace a file that appeared meanwhile. Some phone and
	// removable filesystems have no hard links, so rename there.
	if err := os.Link(temp.Name(), out); err == nil || errors.Is(err, os.ErrExist) {
		return err
	}
	return os.Rename(temp.Name(), out)
}

func command() *cobra.Command {
	root := &cobra.Command{Use: "encryption", Short: "Keys and files for opt-in encryption"}
	root.AddCommand(&cobra.Command{
		Use: "keygen <file>", Short: "Create a new key file; losing it loses the backups it protects", Args: cobra.ExactArgs(1),
		SilenceUsage: true,
		RunE:         func(_ *cobra.Command, args []string) error { return seal.WriteKeyFile(args[0]) },
	}, &cobra.Command{
		Use: "decrypt <backup> <output.zip>", Short: "Decrypt a backup with the keys in " + envKeys, Args: cobra.ExactArgs(2),
		SilenceUsage: true,
		RunE:         func(cmd *cobra.Command, args []string) error { return decrypt(cmd.Context(), args[0], args[1]) },
	}, &cobra.Command{
		Use: "info <file>", Short: "Show which algorithm and key a file was encrypted with", Args: cobra.ExactArgs(1),
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			f, err := os.Open(args[0])
			if err != nil {
				return err
			}
			defer f.Close()
			h, err := seal.ReadHeader(f)
			if err != nil {
				return err
			}
			cmd.Printf("algorithm: %s\nkey: %s\n", h.Algorithm, h.KeyID)
			return nil
		},
	})
	return root
}
