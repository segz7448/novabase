package instancesync

import (
	"encoding/json"
	"strconv"

	"github.com/segz7448/novabase/core"
	"github.com/spf13/cobra"
)

// RegisterCommands provides a local-only scope fingerprint; it never seeds a
// peer, opens a network connection, or changes its synchronization cursor.
func RegisterCommands(app core.App, root *cobra.Command) {
	parent := &cobra.Command{Use: "instance-sync", Short: "Inspect Turbo Engine X100 instance replication"}
	parent.AddCommand(&cobra.Command{Use: "fingerprint CONFIG", Short: "Compute a logical fingerprint for selected data", Args: cobra.ExactArgs(1), RunE: func(cmd *cobra.Command, args []string) error {
		cfg, err := LoadConfig(args[0])
		if err != nil {
			return err
		}
		p, err := describe(app, cfg)
		if err != nil {
			return err
		}
		proof, err := p.Fingerprint(cmd.Context(), app)
		if err != nil {
			return err
		}
		return json.NewEncoder(cmd.OutOrStdout()).Encode(proof)
	}})
	parent.AddCommand(&cobra.Command{Use: "recovery-snapshot OUTPUT", Short: "Create a detached recovery data.db copy without changing either live peer", Args: cobra.ExactArgs(1), Annotations: map[string]string{core.SkipBootstrapAnnotation: "true"}, RunE: func(cmd *cobra.Command, args []string) error {
		return RecoverySnapshot(cmd.Context(), app, args[0])
	}})
	parent.AddCommand(&cobra.Command{Use: "join-copy NODE NEW_DIR", Short: "Write a data directory for a member added to an elected group", Args: cobra.ExactArgs(2), Annotations: map[string]string{core.SkipBootstrapAnnotation: "true"}, RunE: func(cmd *cobra.Command, args []string) error {
		return JoinCopy(cmd.Context(), app, args[0], args[1])
	}})
	parent.AddCommand(&cobra.Command{Use: "catch-up CONFIG", Short: "Bring a later member up to date from a voter before first serving it", Args: cobra.ExactArgs(1), RunE: func(cmd *cobra.Command, args []string) error {
		return CatchUp(cmd.Context(), app, args[0], nil)
	}})
	parent.AddCommand(&cobra.Command{Use: "voter-copy DONOR_CONFIG LOST_SLOT NEW_DIR", Short: "Prepare a private replacement copy of a fenced voter", Args: cobra.ExactArgs(3), RunE: func(cmd *cobra.Command, args []string) error {
		slot, err := strconv.ParseUint(args[1], 10, 8)
		if err != nil {
			return err
		}
		seed, err := VoterCopy(cmd.Context(), app, args[0], uint8(slot), args[2])
		if err != nil {
			return err
		}
		return json.NewEncoder(cmd.OutOrStdout()).Encode(seed)
	}})
	root.AddCommand(parent)
}
