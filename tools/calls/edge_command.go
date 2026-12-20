package calls

import (
	"os/signal"
	"syscall"

	"github.com/spf13/cobra"
)

func RegisterEdgeCommand(root *cobra.Command) {
	var c EdgeNodeConfig
	cmd := &cobra.Command{
		Use: "calls-relay", Short: "Forward NovaBase WebRTC and TURN to an authenticated Calls control node", Args: cobra.NoArgs,
		Annotations: map[string]string{"novabase.skip-bootstrap": "true"},
		RunE: func(cmd *cobra.Command, _ []string) error {
			ctx, stop := signal.NotifyContext(cmd.Context(), syscall.SIGINT, syscall.SIGTERM)
			defer stop()
			return RunEdgeNode(ctx, c)
		},
	}
	f := cmd.Flags()
	f.StringVar(&c.BindIP, "bind", "", "Specific numeric listener IP address")
	f.StringVar(&c.AdvertiseIP, "advertise", "", "Observed public address in the same family as --bind")
	f.StringVar(&c.ControlName, "control-identity", "", "Required DNS SAN of the admitted Calls control certificate")
	f.StringVar(&c.Region, "region", "", "Region label in signed heartbeat")
	f.StringVar(&c.CAFile, "ca", "", "Dedicated private Calls relay trust root (PEM)")
	f.StringVar(&c.CertFile, "cert", "", "Ed25519 relay-role certificate chain (PEM)")
	f.StringVar(&c.KeyFile, "key", "", "Ed25519 relay-role private key (PEM)")
	f.IntVar(&c.ControlPort, "control-port", 5443, "Mutually authenticated QUIC control and datagrams")
	f.IntVar(&c.MediaPort, "media-port", 50000, "Public WebRTC UDP port")
	f.IntVar(&c.TURNPort, "turn-port", 3478, "Public TURN UDP/TCP port, or 0 to disable")
	f.BoolVar(&c.localDevelopment, "local-development", false, "Permit a loopback-only test relay (never use on a public node)")
	f.IntVar(&c.TURNtlsPort, "turns-port", 0, "Public TURN TLS/TCP port, or 0 to disable")
	root.AddCommand(cmd)
}
