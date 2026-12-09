// Package mcp exposes NovaBase to AI tools over the Model Context Protocol.
//
// Two transports share one tool set:
//
//   - stdio:  novabase mcp --key nbk_...        (for desktop MCP clients)
//   - HTTP:   POST /api/novabase/mcp with X-API-Key (JSON-RPC 2.0, one reply per request)
//
// Access is decided by the API key (create one with scopes in
// /api/novabase/keys):
//
//	mcp:read    list collections and read records
//	mcp:write   create, update and delete records, enqueue jobs, publish, call functions
//	collections optional allowlist, for example "posts,comments"
//
// Keys without the mcp:read scope cannot use MCP at all. Collections whose name
// starts with an underscore (internal tables, superusers) are never exposed.
// Hidden fields are never returned. The key is the permission: collection API
// rules are not consulted, so give a key only the collections it needs.
package mcp

import (
	"bufio"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"os"
	"strings"

	"github.com/fatih/color"
	"github.com/segz7448/novabase/core"
	"github.com/segz7448/novabase/plugins/apikeys"
	"github.com/spf13/cobra"
)

// protoOut is the real stdout, kept for the stdio protocol. When the process is
// started as "novabase mcp", everything else (SQL debug output, logs) goes to
// stderr so that stdout carries only JSON-RPC.
var protoOut = os.Stdout

func init() {
	for _, a := range os.Args[1:] {
		if a == "mcp" {
			os.Stdout = os.Stderr
			color.Output = os.Stderr
			log.SetOutput(os.Stderr)
			return
		}
		if !strings.HasPrefix(a, "-") {
			return
		}
	}
}

const protocolVersion = "2025-06-18"

type rpcReq struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

type rpcErr struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

type rpcResp struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  any             `json:"result,omitempty"`
	Error   *rpcErr         `json:"error,omitempty"`
}

// MustRegister registers the plugin and panics on error.
func MustRegister(app core.App, root *cobra.Command) {
	app.OnServe().BindFunc(func(e *core.ServeEvent) error {
		e.Router.POST("/api/novabase/mcp", func(re *core.RequestEvent) error {
			key := apikeys.FromRequest(re)
			if key == nil {
				return re.UnauthorizedError("MCP needs an API key (X-API-Key header).", nil)
			}
			body, err := io.ReadAll(io.LimitReader(re.Request.Body, 4<<20))
			if err != nil {
				return re.BadRequestError("", err)
			}
			resp := handle(re.App, key, body)
			if resp == nil {
				return re.NoContent(http.StatusAccepted)
			}
			return re.JSON(http.StatusOK, resp)
		})
		return e.Next()
	})

	var keyFlag string
	cmd := &cobra.Command{
		Use:   "mcp",
		Short: "Run the MCP server over stdio (needs an API key with the mcp:read scope)",
		RunE: func(cmd *cobra.Command, args []string) error {
			out := protoOut
			if keyFlag == "" {
				keyFlag = os.Getenv("NOVABASE_API_KEY")
			}
			if err := app.Bootstrap(); err != nil {
				return err
			}
			key, err := apikeys.Lookup(app, keyFlag)
			if err != nil {
				return errors.New("invalid or disabled API key (use --key or NOVABASE_API_KEY)")
			}
			sc := bufio.NewScanner(os.Stdin)
			sc.Buffer(make([]byte, 1<<20), 8<<20)
			enc := json.NewEncoder(out)
			for sc.Scan() {
				line := strings.TrimSpace(sc.Text())
				if line == "" {
					continue
				}
				if resp := handle(app, key, []byte(line)); resp != nil {
					_ = enc.Encode(resp)
				}
			}
			return sc.Err()
		},
	}
	cmd.Flags().StringVar(&keyFlag, "key", "", "API key (or set NOVABASE_API_KEY)")
	root.AddCommand(cmd)
}
