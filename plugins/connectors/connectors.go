// Package connectors adds superuser-managed server-side provider connectors.
package connectors

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"sync/atomic"
	"time"

	"github.com/segz7448/novabase/apis"
	"github.com/segz7448/novabase/core"
	"github.com/segz7448/novabase/plugins/audit"
)

const route = "/api/novabase/connectors"
const storeKey = "@nbConnectors"

var errProvider = errors.New("provider did not accept the request; check its dashboard, credentials and settings")

type service struct {
	vault       vault
	client      *http.Client
	initialized atomic.Bool
	drive       driveState
}

// Register binds the connector store and admin routes. Missing key is supported
// for installations not using connectors; an invalid explicit key fails startup.
func Register(app core.App) error {
	v, err := loadVault()
	if err != nil {
		return err
	}
	client := core.OutboundHTTPClient(app, 12*time.Second)
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	p := &service{vault: v, client: client}
	app.Store().Set(storeKey, p)
	p.bindMailer(app)
	app.OnBackupCreate().BindFunc(p.backupHook)
	app.OnBootstrap().BindFunc(func(e *core.BootstrapEvent) error {
		if err := e.Next(); err != nil {
			return err
		}
		if p.vault.aead != nil {
			if err := initStore(e.App); err != nil {
				return err
			}
			if err := initPayments(e.App); err != nil {
				return err
			}
			p.initialized.Store(true)
			return nil
		}
		// An instance without a connector key or database has no connector
		// tables and does no connector work on its normal request paths.
		// Check existing stores even without the key so active mail does not
		// silently fall back if an operator accidentally loses the key.
		var tables int
		err := e.App.ConcurrentDB().NewQuery(`SELECT count(*) FROM sqlite_schema WHERE type='table' AND name='_nb_connector_config'`).Row(&tables)
		if err == nil && tables != 0 {
			if err := initPayments(e.App); err != nil {
				return err
			}
			p.initialized.Store(true)
		}
		return err
	})
	app.OnServe().BindFunc(func(e *core.ServeEvent) error {
		p.bindRoutes(e)
		return e.Next()
	})
	return nil
}

type configStatus struct {
	ID      string `db:"id" json:"id"`
	Updated string `db:"updated" json:"updated"`
}

func (p *service) bindRoutes(e *core.ServeEvent) {
	g := e.Router.Group(route).Bind(apis.RequireSuperuserAuth(), apis.SkipSuccessActivityLog(), apis.BodyLimit(12<<10))
	g.GET("", func(e *core.RequestEvent) error {
		items := []configStatus{}
		if !p.initialized.Load() {
			return e.JSON(http.StatusOK, map[string]any{"encryptionReady": false, "configured": items, "activeMail": ""})
		}
		if err := e.App.ConcurrentDB().NewQuery(`SELECT id, updated FROM _nb_connector_config ORDER BY id`).All(&items); err != nil {
			return e.InternalServerError("Could not read connector status.", nil)
		}
		active, err := activeMailer(e.App)
		if err != nil {
			return connectorError(e, err)
		}
		return e.JSON(http.StatusOK, map[string]any{"encryptionReady": p.vault.aead != nil, "configured": items, "activeMail": active})
	})
	p.bindEmail(g)
	// The newer connectors all need the connector tables, which only exist once
	// a server key has been configured.
	ready := e.Router.Group(route).Bind(apis.RequireSuperuserAuth(), apis.SkipSuccessActivityLog(), apis.BodyLimit(12<<10))
	ready.BindFunc(func(e *core.RequestEvent) error {
		if !p.initialized.Load() {
			return connectorError(e, errKey)
		}
		return e.Next()
	})
	p.bindTelegram(ready)
	p.bindTwilio(ready)
	p.bindDrive(ready)
	p.bindPayments(ready, e)
	p.bindSenderWorkflow(ready)
}

func remove(id string) func(*core.RequestEvent) error {
	return func(e *core.RequestEvent) error {
		if err := disconnect(e.App, id); err != nil {
			return connectorError(e, err)
		}
		audit.Write(e.App, "delete", "_connector:"+id, id, e.Auth.Id, "superuser", e.RealIP(), nil)
		return e.NoContent(http.StatusNoContent)
	}
}

func connectorError(e *core.RequestEvent, err error) error {
	switch {
	case errors.Is(err, errKey), errors.Is(err, errDecrypt):
		return e.JSON(http.StatusServiceUnavailable, map[string]any{"status": 503, "message": err.Error()})
	case errors.Is(err, errNotConfigured):
		return e.NotFoundError("Connector is not configured.", nil)
	case errors.Is(err, errProvider):
		return e.JSON(http.StatusBadGateway, map[string]any{"status": 502, "message": errProvider.Error()})
	default:
		return e.InternalServerError("Connector operation failed.", nil)
	}
}

// postJSON uses fixed provider endpoints supplied by code. Do not forward
// Go's request errors: URLs may contain credentials.
func (p *service) postJSON(ctx context.Context, endpoint string, body any, headers http.Header, out any) error {
	payload, err := json.Marshal(body)
	if err != nil {
		return errProvider
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(payload))
	if err != nil {
		return errProvider
	}
	if headers != nil {
		req.Header = headers.Clone()
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	res, err := p.client.Do(req)
	if err != nil {
		return errProvider
	}
	defer res.Body.Close()
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		return errProvider
	}
	if out != nil && json.NewDecoder(io.LimitReader(res.Body, 256<<10)).Decode(out) != nil {
		return errProvider
	}
	return nil
}
