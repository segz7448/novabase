package update

import (
	"errors"
	"net/http"
	"testing"

	"github.com/segz7448/novabase/cmd"
	"github.com/spf13/cobra"
)

func TestLegacyRegistrationCannotEnableSelfUpdate(t *testing.T) {
	root := &cobra.Command{Use: "novabase", SilenceErrors: true}
	err := Register(nil, root, Config{
		BaseURL: "https://example.invalid", Project: "novabase", Repository: "novabase",
		HttpClient: noRequests{t},
	})
	if err != nil {
		t.Fatal(err)
	}
	root.SetArgs([]string{"update", "--backup=false"})
	if err := root.Execute(); !errors.Is(err, cmd.ErrSelfUpdateDisabled) {
		t.Fatalf("expected update to be disabled; got %v", err)
	}
}

type noRequests struct{ t *testing.T }

func (n noRequests) Do(*http.Request) (*http.Response, error) {
	n.t.Fatal("disabled update attempted a network request")
	return nil, nil
}
