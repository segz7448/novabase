package novatunnel

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/segz7448/novabase/core"
	"github.com/spf13/cobra"
	"golang.org/x/net/netutil"
)

// RegisterCommands exposes standalone relay and connector subcommands in the
// same binary as NovaBase. Neither command opens the app database.
func RegisterCommands(root *cobra.Command) {
	var addr, config, cert, key string
	var host, origin, ca string
	var slots int
	skip := map[string]string{core.SkipBootstrapAnnotation: "true"}
	tunnel := &cobra.Command{Use: "tunnel", Short: "Publish a local HTTP app on an owned HTTPS origin", Annotations: skip}
	credential := &cobra.Command{Use: "credential", Short: "Generate a connector token and relay digest (keep the token private)", Args: cobra.NoArgs, Annotations: skip,
		RunE: func(cmd *cobra.Command, _ []string) error {
			token, digest, err := NewCredential()
			if err != nil {
				return err
			}
			_, err = fmt.Fprintf(cmd.OutOrStdout(), "Connector token: %s\nRelay tokenSha256: %s\n", token, digest)
			return err
		}}
	serve := &cobra.Command{Use: "serve", Short: "Run the dedicated HTTPS relay", Args: cobra.NoArgs, Annotations: skip,
		RunE: func(cmd *cobra.Command, _ []string) error {
			ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM)
			defer stop()
			return runRelay(ctx, addr, config, cert, key)
		}}
	serve.Flags().StringVar(&addr, "listen", "127.0.0.1:8443", "dedicated TLS listener")
	serve.Flags().StringVar(&config, "config", "", "JSON array of host and tokenSha256 mappings")
	serve.Flags().StringVar(&cert, "cert", "", "TLS certificate chain PEM for all tunnel hosts")
	serve.Flags().StringVar(&key, "key", "", "TLS private key PEM")
	connect := &cobra.Command{Use: "connect", Short: "Maintain outbound connections for one local HTTP app", Args: cobra.NoArgs, Annotations: skip,
		RunE: func(cmd *cobra.Command, _ []string) error {
			var roots *x509.CertPool
			if ca != "" {
				pem, err := os.ReadFile(ca)
				if err != nil {
					return err
				}
				roots = x509.NewCertPool()
				if !roots.AppendCertsFromPEM(pem) {
					return errors.New("could not read TLS trust roots")
				}
			}
			ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM)
			defer stop()
			c := Connector{RelayURL: host, Target: origin, Token: strings.TrimSpace(os.Getenv("NOVABASE_TUNNEL_TOKEN")), Slots: slots, RootCAs: roots,
				OnError: func(err error) { log.Print(err) }}
			return c.Run(ctx)
		}}
	connect.Flags().StringVar(&host, "relay", "", "dedicated HTTPS tunnel origin")
	connect.Flags().StringVar(&origin, "target", "", "numeric loopback IP:port of your HTTP app")
	connect.Flags().StringVar(&ca, "ca", "", "optional private CA PEM instead of system roots")
	connect.Flags().IntVar(&slots, "slots", 4, "concurrent tunnel connections (1 to 32)")
	tunnel.AddCommand(credential, serve, connect)
	root.AddCommand(tunnel)
}

func runRelay(ctx context.Context, addr, config, cert, key string) error {
	if config == "" || cert == "" || key == "" {
		return errors.New("--config, --cert, and --key are required")
	}
	f, err := os.Open(config)
	if err != nil {
		return err
	}
	defer f.Close()
	capRead := &io.LimitedReader{R: f, N: (64 << 10) + 1}
	dec := json.NewDecoder(capRead)
	dec.DisallowUnknownFields()
	var routes []Route
	if err := dec.Decode(&routes); err != nil {
		return fmt.Errorf("tunnel routes: %w", err)
	}
	if err := dec.Decode(new(any)); err != io.EOF || capRead.N <= 0 {
		return errors.New("invalid or oversized tunnel configuration")
	}
	relay, err := NewRelay(routes)
	if err != nil {
		return err
	}
	defer relay.Close()
	pair, err := tls.LoadX509KeyPair(cert, key)
	if err != nil {
		return err
	}
	for _, route := range routes {
		if err := pair.Leaf.VerifyHostname(route.Host); err != nil {
			return fmt.Errorf("certificate does not cover tunnel origin %s", route.Host)
		}
	}
	listener, err := net.Listen("tcp", addr)
	if err != nil {
		return err
	}
	defer listener.Close()
	server := &http.Server{Handler: relay, TLSConfig: &tls.Config{Certificates: []tls.Certificate{pair}, MinVersion: tls.VersionTLS12},
		ReadHeaderTimeout: 8 * time.Second, ReadTimeout: 75 * time.Second, WriteTimeout: sessionTime,
		IdleTimeout: 45 * time.Second, MaxHeaderBytes: 32 << 10, BaseContext: func(net.Listener) context.Context { return ctx }}
	stop := context.AfterFunc(ctx, func() { relay.Close(); _ = server.Close() })
	defer stop()
	log.Printf("NovaTunnel relay listening on %s (%d configured hosts)", listener.Addr(), len(routes))
	if err := server.ServeTLS(netutil.LimitListener(listener, 512), "", ""); !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}
