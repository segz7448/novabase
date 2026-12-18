package apis

import (
	"errors"
	"net/http"
	"net/url"

	"github.com/segz7448/novabase/core"
)

// ApplyOfflineCreate uses the canonical create authorization, rate limits,
// validation, and hooks. It must be called inside the plugin's transaction.
// Callers must constrain the target collection and allowed fields beforehand.
func ApplyOfflineCreate(tx core.App, event *core.RequestEvent, c *core.Collection, fields map[string]any) error {
	if tx.TxInfo() == nil || c == nil || c.System || c.IsView() || c.IsAuth() || event.Auth == nil {
		return errors.New("invalid offline create context")
	}
	r, err := processInternalRequest(tx, event, &core.InternalRequest{
		Method: http.MethodPost, URL: "/api/collections/" + url.PathEscape(c.Name) + "/records", Body: fields,
	}, core.RequestInfoContextDefault, nil)
	if err == nil && r.Status != http.StatusOK {
		return errors.New("offline create did not complete")
	}
	return err
}

// ApplyOfflineDelete delegates to canonical delete authorization, validation,
// limits and hooks after the caller checks visibility and the base revision.
func ApplyOfflineDelete(tx core.App, event *core.RequestEvent, c *core.Collection, id string) error {
	if tx.TxInfo() == nil || c == nil || c.System || c.IsView() || c.IsAuth() || event.Auth == nil {
		return errors.New("invalid offline delete context")
	}
	r, err := processInternalRequest(tx, event, &core.InternalRequest{
		Method: http.MethodDelete, URL: "/api/collections/" + url.PathEscape(c.Name) + "/records/" + url.PathEscape(id),
	}, core.RequestInfoContextDefault, nil)
	if err == nil && r.Status != http.StatusNoContent {
		return errors.New("offline delete did not complete")
	}
	return err
}

// ApplyOfflineUpdate runs the canonical update handler inside the caller's transaction.
func ApplyOfflineUpdate(tx core.App, event *core.RequestEvent, c *core.Collection, id string, fields map[string]any) error {
	if tx.TxInfo() == nil || c == nil || c.System || c.IsView() || c.IsAuth() || event.Auth == nil {
		return errors.New("invalid offline update context")
	}
	r, err := processInternalRequest(tx, event, &core.InternalRequest{
		Method: http.MethodPatch, URL: "/api/collections/" + url.PathEscape(c.Name) + "/records/" + url.PathEscape(id), Body: fields,
	}, core.RequestInfoContextDefault, nil)
	if err == nil && r.Status != http.StatusOK {
		return errors.New("offline update did not complete")
	}
	return err
}
