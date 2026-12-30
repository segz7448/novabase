package offlinesync

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/segz7448/novabase/core"
	"github.com/segz7448/novabase/plugins/fieldcrypt"
)

type sliceSelector struct {
	field    string
	value    any
	expected any
	key      string
}

func (s *sliceSelector) encode(id string) string { return s.key + ":" + id }
func (s *sliceSelector) matches(values map[string]any) bool {
	v, present := values[s.field]
	return present && sameJSON(v, s.expected)
}

func (p *plugin) slice(e *core.RequestEvent) error {
	var in struct {
		Field  string `json:"field"`
		Equals any    `json:"equals"`
		Cursor string `json:"cursor,omitempty"`
	}
	if err := e.BindBody(&in); err != nil || in.Field == "" || in.Equals == nil || len(in.Cursor) > 330 {
		return e.BadRequestError("Supply a configured slice field and a scalar equals value.", nil)
	}
	c, err := e.App.FindCachedCollectionByNameOrId(p.collection)
	if err != nil || !p.eligible(c) {
		return e.NotFoundError("", nil)
	}
	if !p.writable(c, in.Field) {
		return e.BadRequestError("Field is not available as a slice selector.", nil)
	}
	protected, err := fieldcrypt.ProtectedFields(e.App, c.Name)
	if err != nil {
		return e.InternalServerError("Could not verify slice scope.", nil)
	}
	if protected[in.Field] {
		return e.BadRequestError("Field is not available as a slice selector.", nil)
	}
	sel := sliceSelector{field: in.Field, value: in.Equals, expected: in.Equals}
	bad := func() error { return e.BadRequestError("Use the field's text, number or boolean scalar value.", nil) }
	switch f := c.Fields.GetByName(in.Field).(type) {
	case *core.TextField:
		v, ok := in.Equals.(string)
		if !ok || len(v) > 1024 {
			return bad()
		}
	case *core.SelectField:
		v, ok := in.Equals.(string)
		if !ok || f.IsMultiple() || len(v) > 1024 {
			return bad()
		}
	case *core.BoolField:
		v, ok := in.Equals.(bool)
		if !ok {
			return bad()
		}
		if v {
			sel.value = 1
		} else {
			sel.value = 0
		}
	case *core.NumberField:
		if _, ok := in.Equals.(float64); !ok {
			return bad()
		}
	default:
		return bad()
	}
	// The cursor binds navigation, not permission. Every page still authorizes
	// with current rules. Keep filter values out of the returned cursor/URL.
	scope, err := json.Marshal([]any{c.Id, in.Field, in.Equals, e.Auth.Collection().Id, e.Auth.Id})
	if err != nil {
		return bad()
	}
	digest := sha256.Sum256(scope)
	sel.key = hex.EncodeToString(digest[:])
	after := ""
	if in.Cursor != "" {
		prefix, value, ok := strings.Cut(in.Cursor, ":")
		if !ok || prefix != sel.key || value == "" || len(value) > 255 {
			return e.BadRequestError("Cursor belongs to a different slice.", fmt.Errorf("invalid slice cursor"))
		}
		after = value
	}
	return p.listPage(e, after, &sel)
}
