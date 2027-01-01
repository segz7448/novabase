package recovery

import (
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/segz7448/novabase/core"
	"github.com/spf13/cobra"
)

func RegisterOwner(app core.App, root *cobra.Command, version string) {
	s := &ownerService{app: app, version: version}
	// The bundled app has eagerly parsed --dir before it registers its commands.
	s.root, s.rootError = rescueRoot(app)
	core.SetStartupRecovery(app, s)
	core.SetMigrationRescue(app, func() error {
		if s.initialFresh {
			return nil
		}
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
		defer cancel()
		_, err := s.snapshot(ctx, "before-migration", inspection{})
		if err != nil {
			return errors.New("Could not verify a rescue snapshot before migration; migration was not started.")
		}
		return nil
	})
	app.OnBackupCreate().BindFunc(func(e *core.BackupEvent) error {
		e.Exclude = append(e.Exclude, recoveryKeyDir, rescueDirName)
		return e.Next()
	})
	app.OnBackupRestore().BindFunc(func(e *core.BackupEvent) error {
		// Leave locally managed keys alone; portable backups never include keys.
		e.Exclude = append(e.Exclude, recoveryKeyDir, rescueDirName)
		ctx, cancel := context.WithTimeout(e.Context, 10*time.Minute)
		defer cancel()
		if _, err := s.snapshot(ctx, "before-backup-restore", inspection{}); err != nil {
			return errors.New("Could not verify a rescue snapshot before restore; the deployment was not changed.")
		}
		return e.Next()
	})
	app.OnServe().BindFunc(func(e *core.ServeEvent) error {
		if err := s.noteStartup(e.App); err != nil {
			return err
		}
		e.Router.GET(healthRecoveryPath, func(re *core.RequestEvent) error {
			re.Response.Header().Set("Cache-Control", "no-store")
			return re.JSON(200, map[string]string{"state": "healthy"})
		})
		if err := e.Next(); err != nil {
			return err
		}
		logCheck, stopLogCheck := context.WithCancel(context.Background())
		logChecked := make(chan struct{})
		e.App.OnTerminate().BindFunc(func(te *core.TerminateEvent) error {
			stopLogCheck()
			<-logChecked
			return te.Next()
		})
		go func() {
			defer close(logChecked)
			s.watchLogDB(logCheck, e.App, os.Stderr)
		}()
		return nil
	})
	health := s.command("health", "Check the local deployment without starting it", cobra.NoArgs, func(c *cobra.Command, _ []string) error {
		r, err := s.inspect(c.Context())
		if err != nil {
			return err
		}
		s.printStatus(c.OutOrStdout(), r)
		if r.fault != "" || r.fresh {
			return errors.New("The NovaBase deployment is not healthy.")
		}
		return nil
	})
	recovery := s.command("recovery", "Manage owner recovery and rescue snapshots", cobra.NoArgs, func(c *cobra.Command, _ []string) error {
		r, err := s.inspect(c.Context())
		if err != nil {
			return err
		}
		s.printStatus(c.OutOrStdout(), r)
		return nil
	})
	recovery.AddCommand(s.command("setup OUTPUT_DIRECTORY", "Provision the first owner recovery code and signed file from the local deployment", cobra.ExactArgs(1), func(c *cobra.Command, a []string) error {
		path, err := s.createKit(c.Context(), a[0], false, ownerProof{})
		if err != nil {
			return err
		}
		printKit(c.OutOrStdout(), path)
		return nil
	}))
	recovery.AddCommand(s.proofCommand("rotate OUTPUT_DIRECTORY", "Replace the recovery kit using existing owner proof", cobra.ExactArgs(1), func(c *cobra.Command, a []string, p ownerProof) error {
		path, err := s.createKit(c.Context(), a[0], true, p)
		if err != nil {
			return err
		}
		printKit(c.OutOrStdout(), path)
		return nil
	}))
	recovery.AddCommand(s.proofCommand("test", "Check an owner recovery code or signed recovery file", cobra.NoArgs, func(c *cobra.Command, _ []string, p ownerProof) error {
		if err := s.proveKit(c.Context(), p, nil); err != nil {
			return err
		}
		fmt.Fprintln(c.OutOrStdout(), "Owner recovery proof tested successfully. No settings or records were changed.")
		return nil
	}))
	recovery.AddCommand(s.proofCommand("trust-agt PUBLIC_KEY_FILE", "Pin an AGT Ed25519 public key using existing owner proof", cobra.ExactArgs(1), func(c *cobra.Command, a []string, p ownerProof) error {
		raw, err := readLimitedFile(a[0], 1024)
		if err != nil {
			return err
		}
		key, err := base64.RawURLEncoding.DecodeString(strings.TrimSpace(string(raw)))
		if err != nil || len(key) != ed25519.PublicKeySize {
			return errors.New("expected a base64url-encoded Ed25519 public key")
		}
		if err = s.proveKit(c.Context(), p, key); err != nil {
			return err
		}
		fmt.Fprintln(c.OutOrStdout(), "AGT recovery signer pinned. Only approvals for the displayed plan, expiring within five minutes, will be accepted.")
		return nil
	}))
	recovery.AddCommand(s.command("challenge", "Print the non-secret identifiers for AGT to sign a specific repair", cobra.NoArgs, func(c *cobra.Command, _ []string) error {
		r, err := s.inspect(c.Context())
		if err != nil {
			return err
		}
		if !r.repairable || !r.recoveryConfigured {
			return errors.New("no guided repair is available")
		}
		return json.NewEncoder(c.OutOrStdout()).Encode(map[string]string{"kit": r.state.kit, "plan": r.plan, "kind": "agt-owner-approval"})
	}))
	var confirm string
	repair := s.proofCommand("repair", "Apply a reviewed repair plan after checking owner proof", cobra.NoArgs, func(c *cobra.Command, _ []string, p ownerProof) error {
		result, err := s.repair(c.Context(), p, confirm)
		if err != nil {
			return err
		}
		printRepair(c.OutOrStdout(), result)
		return nil
	})
	repair.Flags().StringVar(&confirm, "confirm-plan", "", "The exact plan identifier from the recovery status command")
	recovery.AddCommand(repair)
	recovery.AddCommand(s.proofCommand("restore-snapshot SNAPSHOT_ID", "Copy a verified rescue database into an empty deployment folder", cobra.ExactArgs(1), func(c *cobra.Command, a []string, p ownerProof) error {
		if err := s.restoreSnapshot(c.Context(), a[0], p); err != nil {
			return err
		}
		fmt.Fprintln(c.OutOrStdout(), "Rescue databases restored without overwriting existing files. Restore your storage objects and keys separately, then run health.")
		return nil
	}))
	recovery.AddCommand(s.proofCommand("snapshot", "Create a private rescue snapshot before operator changes", cobra.NoArgs, func(c *cobra.Command, _ []string, p ownerProof) error {
		r, err := s.inspect(c.Context())
		if err != nil || r.fresh {
			return errors.New("no existing NovaBase deployment to snapshot")
		}
		if _, err = p.verify(r.state, "", time.Now()); err != nil {
			return err
		}
		path, err := s.snapshot(c.Context(), "owner-requested", r)
		if err != nil {
			return errors.New("The rescue snapshot could not be verified.")
		}
		fmt.Fprintf(c.OutOrStdout(), "Verified rescue snapshot: %s\n", path)
		return nil
	}))

	root.AddCommand(health, recovery)
}

func (s *ownerService) command(use, short string, args cobra.PositionalArgs, handler func(*cobra.Command, []string) error) *cobra.Command {
	return &cobra.Command{Use: use, Short: short, Args: args, Annotations: offline, SilenceUsage: true, RunE: func(c *cobra.Command, a []string) error {
		if s.rootError != nil {
			return s.rootError
		}
		ctx, cancel := context.WithTimeout(c.Context(), 10*time.Minute)
		defer cancel()
		c.SetContext(ctx)
		return handler(c, a)
	}}
}

func (s *ownerService) proofCommand(use, short string, args cobra.PositionalArgs, handler func(*cobra.Command, []string, ownerProof) error) *cobra.Command {
	var codeFile, signedFile string
	c := s.command(use, short, args, func(c *cobra.Command, a []string) error {
		if (codeFile == "") == (signedFile == "") {
			return errors.New("supply exactly one of --code-file or --signed-file")
		}
		var p ownerProof
		if codeFile != "" {
			var b []byte
			var err error
			if codeFile == "-" {
				b, err = io.ReadAll(io.LimitReader(c.InOrStdin(), proofMax+1))
				if len(b) > proofMax {
					err = errProof
				}
			} else {
				b, err = readLimitedFile(codeFile, proofMax)
			}
			if err != nil {
				return errProof
			}
			defer clear(b)
			p.Code = strings.TrimSpace(string(b))
		} else {
			var err error
			p.Signed, err = readLimitedFile(signedFile, proofMax)
			if err != nil {
				return errProof
			}
			defer clear(p.Signed)
		}
		return handler(c, a, p)
	})
	c.Flags().StringVar(&codeFile, "code-file", "", "Read the owner recovery code from a private file, or - for private stdin")
	c.Flags().StringVar(&signedFile, "signed-file", "", "Read a signed recovery file or AGT approval from a private file")
	return c
}

func (s *ownerService) noteStartup(app core.App) error {
	if s.rootError != nil {
		return s.rootError
	}
	if _, err := app.DB().NewQuery(stateDDL).Execute(); err != nil {
		return err
	}
	_, err := app.DB().NewQuery(`INSERT INTO _nb_owner_recovery(id,binary_version,audit_key_was_set) VALUES(1,{:version},{:keyed}) ON CONFLICT(id) DO UPDATE SET binary_version=excluded.binary_version,audit_key_was_set=max(audit_key_was_set,excluded.audit_key_was_set) WHERE binary_version!=excluded.binary_version OR (audit_key_was_set=0 AND excluded.audit_key_was_set=1)`).Bind(map[string]any{"version": s.binaryStamp, "keyed": os.Getenv("NB_AUDIT_KEY") != ""}).Execute()
	return err
}

// InitialOwnerSetup is called after the first local administrator is saved.
// A private directory is created outside the deployment and normal backups.
func (s *ownerService) InitialOwnerSetup(ctx context.Context, out io.Writer) error {
	if s.rootError != nil {
		return s.rootError
	}
	r, err := s.inspect(ctx)
	if err != nil || r.recoveryConfigured || r.admins != 1 {
		return err
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	path := filepath.Join(home, "novabase-owner-kit-"+randomID())
	location, err := s.createKit(ctx, path, false, ownerProof{})
	if err != nil {
		return err
	}
	printKit(out, location)
	return nil
}

func printKit(w io.Writer, p string) {
	fmt.Fprintf(w, "Owner recovery kit written to %s. Move the code and signed recovery file to private storage separate from the deployment. Either file can authorize recovery; do not share or log them. Run recovery test to check your copy.\n", p)
}

func (s *ownerService) printStatus(w io.Writer, r inspection) {
	switch {
	case r.fault != "":
		fmt.Fprintf(w, "Recovery needed. %s\n", r.fault)
	case r.fresh:
		fmt.Fprintln(w, "Recovery needed. There is no NovaBase database at this location. For a new deployment, start NovaBase and create the first superuser.")
	default:
		fmt.Fprintln(w, "Healthy. Startup checks passed.")
	}
	fmt.Fprintf(w, "Database: data.db\nNovaBase version: %s\nCollections: %d | Records: %d | Superusers: %d\nStorage: %s\n", s.version, r.collections, r.records, r.admins, r.storage)
	if r.recoveryConfigured {
		tested := r.state.tested
		if tested == "" {
			tested = "not yet tested"
		}
		fmt.Fprintf(w, "Recovery code and signed file: configured. Last proof test: %s. Rotate with recovery rotate.\n", tested)
	} else {
		fmt.Fprintln(w, "Recovery kit: not configured. Use recovery setup while the deployment is healthy.")
	}
	if snapshotReady(s.root, r.state.snapshot) {
		fmt.Fprintf(w, "Rescue snapshot: %s\n", filepath.Join(s.root, r.state.snapshot))
	} else {
		fmt.Fprintf(w, "Rescue snapshot directory: %s\n", s.root)
	}
	if r.state.retired > 0 {
		fmt.Fprintf(w, "Previous audit chain: %d unreadable values quarantined; %d historical entries preserved in the rescue snapshot.\n", r.state.quarantined, r.state.retired)
	}
	if r.state.reset {
		fmt.Fprintln(w, "Previous repair reset settings. Review mail, object storage, backups, trusted proxies, and superuser IP restrictions before exposing the service.")
	}
	if r.fault == "" {
		return
	}
	if r.repairable && r.recoveryConfigured {
		for _, line := range repairActions(r) {
			fmt.Fprintln(w, line)
		}
		fmt.Fprintf(w, "Next: present owner proof at /_/recovery or use recovery repair --confirm-plan %s with a private proof file.\n", r.plan)
	} else {
		fmt.Fprintln(w, "Next: restore the original keys or a verified backup. Existing data is not exposed or changed by this check.")
	}
}

func printRepair(w io.Writer, result repairResult) {
	fmt.Fprintf(w, "Repair completed. Rescue snapshot: %s\n", result.Snapshot)
	if result.SettingsReset {
		fmt.Fprintln(w, "Settings reset and resealed. Review mail, object storage, backups, trusted proxies, and superuser IP restrictions.")
	} else if result.SettingsResealed {
		fmt.Fprintln(w, "Readable settings were preserved and resealed.")
	}
	if result.Retired > 0 {
		fmt.Fprintf(w, "Audit: %d unreadable values quarantined; %d historical entries retained in the snapshot; a linked new chain began.\n", result.Quarantined, result.Retired)
	}
	fmt.Fprintln(w, "Collections, application records, and superusers were not changed. Restart NovaBase, then run health to confirm normal startup.")
}
