package cmd

import (
	"errors"
	"net/http"

	"github.com/segz7448/novabase/apis"
	"github.com/segz7448/novabase/core"
	"github.com/spf13/cobra"
)

// NewServeCommand creates and returns new command responsible for
// starting the default NovaBase web server.
func NewServeCommand(app core.App, showStartBanner bool) *cobra.Command {
	var allowedOrigins []string
	var httpAddr string
	var httpsAddr, certFile, keyFile string

	command := &cobra.Command{
		Use:          "serve [domain(s)]",
		Args:         cobra.ArbitraryArgs,
		Short:        "Starts the web server (default to 127.0.0.1:8090 if no domain is specified)",
		SilenceUsage: true,
		RunE: func(command *cobra.Command, args []string) error {
			// set default listener addresses if at least one domain is specified
			if len(args) > 0 {
				if httpAddr == "" && certFile == "" && keyFile == "" {
					httpAddr = "0.0.0.0:80"
				}
				if httpsAddr == "" {
					httpsAddr = "0.0.0.0:443"
				}
			} else {
				if httpAddr == "" && certFile == "" && keyFile == "" {
					httpAddr = "127.0.0.1:8090"
				}
			}

			for handler := RecoveryHandler(app); handler != nil; handler = RecoveryHandler(app) {
				err := serveRecovery(app, handler, httpAddr, httpsAddr, certFile, keyFile, args, command.OutOrStdout())
				if !errors.Is(err, errRecoveryRestart) {
					return err
				}
				controller := core.GetStartupRecovery(app)
				next, err := controller.Prepare(command.Context())
				if err != nil {
					return err
				}
				if next == nil {
					if err := app.Bootstrap(); err != nil {
						return err
					}
				}
				SetRecoveryHandler(app, next)
			}

			err := apis.Serve(app, apis.ServeConfig{
				HttpAddr:           httpAddr,
				HttpsAddr:          httpsAddr,
				ShowStartBanner:    showStartBanner,
				AllowedOrigins:     allowedOrigins,
				CertificateDomains: args,
				TLSCertFile:        certFile,
				TLSKeyFile:         keyFile,
			})

			if errors.Is(err, http.ErrServerClosed) {
				return nil
			}

			return err
		},
	}

	command.PersistentFlags().StringSliceVar(
		&allowedOrigins,
		"origins",
		[]string{"*"},
		"CORS allowed domain origins list",
	)

	command.PersistentFlags().StringVar(
		&httpAddr,
		"http",
		"",
		"TCP address to listen for the HTTP server\n(if domain args are specified - default to 0.0.0.0:80, otherwise - default to 127.0.0.1:8090)",
	)

	command.PersistentFlags().StringVar(
		&httpsAddr,
		"https",
		"",
		"TCP address to listen for the HTTPS server\n(if domain args are specified - default to 0.0.0.0:443, otherwise - default to empty string, aka. no TLS)\nThe incoming HTTP traffic also will be auto redirected to the HTTPS version",
	)

	command.PersistentFlags().StringVar(&certFile, "tls-cert-file", "", "PEM certificate chain for operator-managed HTTPS")
	command.PersistentFlags().StringVar(&keyFile, "tls-key-file", "", "PEM private key for operator-managed HTTPS")

	return command
}
