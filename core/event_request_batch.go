package core

import (
	"encoding/json/v2"
	"errors"
	"net/http"

	validation "github.com/pocketbase/ozzo-validation/v4"
	"github.com/segz7448/novabase/tools/hook"
)

type BatchRequestEvent struct {
	hook.Event
	*RequestEvent

	Batch []*InternalRequest
}

type InternalRequest struct {
	// note: for uploading files the value must be either *filesystem.File or []*filesystem.File
	Body map[string]any `form:"body" json:"body"`

	Headers map[string]string `form:"headers" json:"headers"`

	Method string `form:"method" json:"method"`

	URL string `form:"url" json:"url"`

	// When runs the request only if the listed earlier requests of the same
	// batch ended as stated, otherwise it is skipped.
	When *BatchCondition `form:"when" json:"when,omitempty"`

	// OnError is "abort" (default, the whole batch rolls back) or "continue"
	// (only this request rolls back and the batch goes on).
	OnError string `form:"onError" json:"onError,omitempty"`
}

// Batch request OnError values.
const (
	BatchOnErrorAbort    = "abort"
	BatchOnErrorContinue = "continue"
)

// BatchCondition refers to earlier requests of a batch by their zero based
// index. All listed requests must match. A skipped request is neither ok nor failed.
type BatchCondition struct {
	OK     []int `json:"ok,omitempty"`
	Failed []int `json:"failed,omitempty"`
}

// UnmarshalJSON rejects unknown keys so that a mistyped condition can never
// turn into an unconditional request.
func (c *BatchCondition) UnmarshalJSON(data []byte) error {
	type plain BatchCondition
	var v plain
	if err := json.Unmarshal(data, &v, json.RejectUnknownMembers(true)); err != nil {
		return err
	}
	if len(v.OK) == 0 && len(v.Failed) == 0 {
		return errors.New(`batch "when" needs at least one "ok" or "failed" index`)
	}
	*c = BatchCondition(v)
	return nil
}

func (br InternalRequest) Validate() error {
	return validation.ValidateStruct(&br,
		validation.Field(&br.Method, validation.Required, validation.In(http.MethodGet, http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete)),
		validation.Field(&br.URL, validation.Required, validation.Length(0, 2000)),
		validation.Field(&br.OnError, validation.In(BatchOnErrorAbort, BatchOnErrorContinue)),
	)
}
