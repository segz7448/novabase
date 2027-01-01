// Package backupcrypt lets the owner encrypt backups. It does nothing unless
// asked: with no environment variable set, backups stay plain zip files.
//
//	NOVABASE_BACKUP_ENCRYPTION  aes-256-gcm, xchacha20-poly1305 or aegis-256
//	NOVABASE_BACKUP_KEY_FILE    key files, comma separated; the first protects
//	                            new backups and all of them open old ones
//	NOVABASE_BACKUP_KMS_KEY     external keys (see tools/kms); when set, the
//	                            first protects new backups instead of a key file
//	NOVABASE_BACKUP_RECIPIENT   post-quantum hybrid public keys; new backups are
//	                            sealed so that only the private key opens them
//	NOVABASE_BACKUP_SIGN_KEY    private key that signs new backups
//	NOVABASE_BACKUP_VERIFY_KEY  public keys a restore requires a signature from
package backupcrypt

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/segz7448/novabase/core"
	"github.com/segz7448/novabase/tools/kms"
	"github.com/segz7448/novabase/tools/seal"
	"github.com/segz7448/novabase/tools/signed"
	"github.com/spf13/cobra"
)

const (
	envAlgorithm = "NOVABASE_BACKUP_ENCRYPTION"
	envKeys      = "NOVABASE_BACKUP_KEY_FILE"
	envKMS       = "NOVABASE_BACKUP_KMS_KEY"
	envRecipient = "NOVABASE_BACKUP_RECIPIENT"
	envSignKey   = "NOVABASE_BACKUP_SIGN_KEY"
	envVerifyKey = "NOVABASE_BACKUP_VERIFY_KEY"
)

func keyFiles() []string { return seal.SplitPaths(os.Getenv(envKeys)) }

// loadKeys returns the wrapper that seals and opens backups.
func loadKeys() (seal.Wrapper, error) {
	recipients := seal.SplitPaths(os.Getenv(envRecipient))
	if len(recipients) > 0 {
		if os.Getenv(envKMS) != "" {
			return nil, fmt.Errorf("choose either %s or %s", envRecipient, envKMS)
		}
		return seal.LoadRing(keyFiles(), recipients)
	}
	keys, err := kms.FromEnv(envKeys, envKMS)
	if err == nil && keys == nil {
		err = fmt.Errorf("set %s to a key file (`novabase encryption keygen <file>` makes one), %s to a recipient public key, or %s to an external key", envKeys, envRecipient, envKMS)
	}
	return keys, err
}

// signingKeys reads the key that signs new backups, if any, and the keys that
// restores trust, if any.
func signingKeys() (signer *signed.Key, trusted []*signed.Key, err error) {
	if path := strings.TrimSpace(os.Getenv(envSignKey)); path != "" {
		if signer, err = signed.ReadKey(path); err != nil {
			return nil, nil, err
		}
		if _, err = signed.NewWriter(io.Discard, signer); err != nil {
			return nil, nil, err
		}
	}
	for _, path := range seal.SplitPaths(os.Getenv(envVerifyKey)) {
		key, err := signed.ReadKey(path)
		if err != nil {
			return nil, nil, err
		}
		trusted = append(trusted, key)
	}
	return signer, trusted, nil
}

// openBackup undoes the signature and the encryption of a backup file. With
// trusted keys configured, an unsigned file is refused.
func openBackup(ctx context.Context, r io.Reader, keys seal.Wrapper, trusted []*signed.Key) (io.Reader, error) {
	src, ok := r.(signed.Source)
	if !ok {
		return nil, errors.New("the backup cannot be read twice")
	}
	head := make([]byte, 8)
	n, err := src.ReadAt(head, 0)
	if err != nil && !errors.Is(err, io.EOF) {
		return nil, err
	}
	var content io.Reader
	switch {
	case signed.IsSigned(head[:n]):
		if content, err = signed.Open(src, trusted); err != nil {
			return nil, err
		}
	case len(trusted) > 0:
		return nil, errors.New("this backup is not signed and " + envVerifyKey + " requires a signature")
	default:
		content = io.NewSectionReader(src, 0, 1<<62)
	}
	br := bufio.NewReader(content)
	start, _ := br.Peek(8)
	if !seal.IsSealed(start) {
		return br, nil
	}
	if keys == nil {
		return nil, errors.New("this backup is encrypted and no backup key is configured")
	}
	return seal.NewReader(ctx, br, keys)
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
	canOpen := len(keyFiles()) > 0 || os.Getenv(envKMS) != "" || os.Getenv(envRecipient) != ""
	signing := os.Getenv(envSignKey) != "" || os.Getenv(envVerifyKey) != ""
	if algorithm == "" && !canOpen && !signing {
		return nil
	}
	if algorithm != "" {
		if err := seal.Available(algorithm); err != nil {
			return err
		}
	} else if os.Getenv(envRecipient) != "" {
		return errors.New("set " + envAlgorithm + " to encrypt to a recipient")
	}
	var keys seal.Wrapper
	if algorithm != "" || canOpen {
		var err error
		if keys, err = loadKeys(); err != nil {
			return err
		}
	}
	signer, trusted, err := signingKeys()
	if err != nil {
		return err
	}

	// a key kept with the data would travel inside the backups it protects
	checkPlace := func(a core.App) error {
		private := keyFiles()
		if path := strings.TrimSpace(os.Getenv(envSignKey)); path != "" {
			private = append(private, path)
		}
		for _, path := range private {
			if seal.Within(path, a.DataDir()) {
				return errors.New("keep backup key files outside the data directory")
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
		// a server that cannot reach its key must say so now, not at backup time
		app.OnServe().BindFunc(func(e *core.ServeEvent) error {
			if err := kms.Probe(context.Background(), keys); err != nil {
				return err
			}
			return e.Next()
		})
	}
	if algorithm != "" || signer != nil {
		app.OnBackupCreate().BindFunc(func(e *core.BackupEvent) error {
			ctx := e.Context
			e.Seal = func(w io.Writer) (io.WriteCloser, error) { return protect(ctx, w, algorithm, keys, signer) }
			return e.Next()
		})
	}
	app.OnBackupRestore().BindFunc(func(e *core.BackupEvent) error {
		ctx := e.Context
		e.Unseal = func(r io.Reader) (io.Reader, error) { return openBackup(ctx, r, keys, trusted) }
		return e.Next()
	})
	return nil
}

type chain struct {
	io.Writer
	closers []io.Closer // innermost first
}

func (c chain) Close() error {
	for _, closer := range c.closers {
		if err := closer.Close(); err != nil {
			return err
		}
	}
	return nil
}

// protect encrypts and then signs what is written: the signature covers the
// bytes that are stored.
func protect(ctx context.Context, w io.Writer, algorithm seal.Algorithm, keys seal.Wrapper, signer *signed.Key) (io.WriteCloser, error) {
	out := chain{Writer: w}
	if signer != nil {
		s, err := signed.NewWriter(out.Writer, signer)
		if err != nil {
			return nil, err
		}
		out.Writer, out.closers = s, []io.Closer{s}
	}
	if algorithm != "" {
		s, err := seal.NewWriter(ctx, out.Writer, algorithm, keys)
		if err != nil {
			return nil, err
		}
		out.Writer, out.closers = s, append([]io.Closer{s}, out.closers...)
	}
	return out, nil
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
	if !seal.IsSealed(head[:n]) && !signed.IsSigned(head[:n]) && os.Getenv(envVerifyKey) == "" {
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
	_, trusted, err := signingKeys()
	if err != nil {
		return err
	}
	var keys seal.Wrapper
	if len(keyFiles()) > 0 || os.Getenv(envKMS) != "" || os.Getenv(envRecipient) != "" {
		if keys, err = loadKeys(); err != nil {
			return err
		}
	}
	src, err := os.Open(in)
	if err != nil {
		return err
	}
	defer src.Close()
	plain, err := openBackup(ctx, src, keys, trusted)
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
		Use: "keygen-recipient <file>", Short: "Create a post-quantum hybrid key pair: <file> opens, <file>.pub only seals", Args: cobra.ExactArgs(1),
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			algorithm, _ := cmd.Flags().GetString("algorithm")
			return seal.GenerateHybridKey(args[0], algorithm)
		},
	}, &cobra.Command{
		Use: "keygen-signing <file>", Short: "Create a post-quantum signing key pair: <file> signs, <file>.pub verifies", Args: cobra.ExactArgs(1),
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			algorithm, _ := cmd.Flags().GetString("algorithm")
			return signed.Generate(args[0], algorithm)
		},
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
			var src io.Reader = f
			head := make([]byte, 8)
			if n, _ := f.ReadAt(head, 0); signed.IsSigned(head[:n]) {
				cmd.Println("signed: yes (not checked here; decrypt with " + envVerifyKey + " to check)")
				if src, err = signed.Open(f, nil); err != nil {
					return err
				}
				br := bufio.NewReader(src)
				start, _ := br.Peek(8)
				if !seal.IsSealed(start) {
					cmd.Println("encrypted: no")
					return nil
				}
				src = br
			}
			h, err := seal.ReadHeader(src)
			if err != nil {
				return err
			}
			cmd.Printf("algorithm: %s\nkey: %s\n", h.Algorithm, h.KeyID)
			return nil
		},
	})
	for _, c := range root.Commands() {
		switch c.Name() {
		case "keygen-recipient":
			c.Flags().String("algorithm", "mlkem768-x25519", strings.Join(seal.HybridAlgorithms(), ", "))
		case "keygen-signing":
			c.Flags().String("algorithm", "ml-dsa-65", strings.Join(signed.Algorithms(), ", "))
		}
	}
	return root
}
