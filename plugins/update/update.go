// Package update preserves the legacy plugin API without enabling self-updates.
// Deprecated: use a manually verified NovaBase release until a signed channel is available.
package update

import (
	"context"
	"net/http"

	"github.com/segz7448/novabase/cmd"
	"github.com/segz7448/novabase/core"
	"github.com/spf13/cobra"
)

// HttpClient is the legacy updater HTTP client interface.
type HttpClient interface {
	Do(req *http.Request) (*http.Response, error)
}

// Config is retained for source compatibility; all fields are ignored.
type Config struct {
	BaseURL           string
	Project           string
	Repository        string
	Channel           string
	ArchiveExecutable string
	Context           context.Context
	HttpClient        HttpClient
}

// MustRegister registers the disabled update command.
func MustRegister(app core.App, rootCmd *cobra.Command, config Config) {
	if err := Register(app, rootCmd, config); err != nil {
		panic(err)
	}
}

// Register registers the disabled update command. No configuration can enable it.
func Register(_ core.App, rootCmd *cobra.Command, _ Config) error {
	rootCmd.AddCommand(cmd.NewDisabledUpdateCommand())
	return nil
}
