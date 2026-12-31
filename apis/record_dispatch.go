package apis

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"

	"github.com/segz7448/novabase/core"
	"github.com/segz7448/novabase/tools/router"
)

// DispatchScopedRecordAPI lets a protocol adapter use the very same collection
// rules, form validation, hooks and response redaction as the normal record API.
// The caller is responsible for authenticating the parent event and applying any
// protocol-specific scopes before dispatch. This does not route arbitrary URLs.
func DispatchScopedRecordAPI(parent *core.RequestEvent, method, collection, id string, query url.Values, data map[string]any) (json.RawMessage, error) {
	if parent.Auth == nil || parent.Auth.IsSuperuser() {
		return nil, router.NewForbiddenError("A non-superuser record identity is required.", nil)
	}
	var handle func(*core.RequestEvent) error
	switch method {
	case http.MethodGet:
		if id == "" {
			handle = recordsList
		} else {
			handle = recordView
		}
	case http.MethodPost:
		handle = recordCreate(false, nil)
	case http.MethodPatch:
		handle = recordUpdate(false, nil)
	case http.MethodDelete:
		handle = recordDelete(true, nil)
	default:
		return nil, fmt.Errorf("unsupported record method")
	}
	var raw []byte
	if method == http.MethodPost || method == http.MethodPatch {
		var err error
		raw, err = json.Marshal(data)
		if err != nil || data == nil {
			return nil, router.NewBadRequestError("Record data must be an object.", nil)
		}
	}
	p := "/api/collections/" + url.PathEscape(collection) + "/records"
	if id != "" {
		p += "/" + url.PathEscape(id)
	}
	if len(query) != 0 {
		p += "?" + query.Encode()
	}
	req, err := http.NewRequestWithContext(parent.Request.Context(), method, p, bytes.NewReader(raw))
	if err != nil {
		return nil, err
	}
	if req.ContentLength > 0 {
		req.Body = &router.RereadableReadCloser{ReadCloser: req.Body}
		defer req.Body.Close()
	}
	req.Pattern = method + " /api/collections/{collection}/records"
	if id != "" {
		req.Pattern += "/{id}"
	}
	req.Header = parent.Request.Header.Clone()
	req.Header.Set("Content-Type", "application/json")
	req.Header.Del("Content-Encoding")
	req.Header.Del("Content-Length")
	req.Header.Del(headerIfMatch)
	req.SetPathValue("collection", collection)
	req.SetPathValue("id", id)
	req.RemoteAddr, req.TLS, req.Host = parent.Request.RemoteAddr, parent.Request.TLS, parent.Request.Host
	response := &scopedRecordResponse{header: make(http.Header)}
	event := &core.RequestEvent{App: parent.App, Auth: parent.Auth, Event: router.Event{Request: req, Response: response}}
	if err := handle(event); err != nil {
		return nil, err
	}
	if response.Len() == 0 {
		return json.RawMessage(`{"deleted":true}`), nil
	}
	return json.RawMessage(response.Bytes()), nil
}

type scopedRecordResponse struct {
	bytes.Buffer
	header http.Header
}

func (w *scopedRecordResponse) Header() http.Header { return w.header }
func (w *scopedRecordResponse) WriteHeader(int)     {}
