package turbo

import (
	"net/url"
	"strings"

	"github.com/segz7448/novabase/core"
)

// A cached response is replayed without running the rules, hooks or handler
// again, so it is only safe when the answer depends on nothing outside the
// cache key: the URL, the signed in record or API key, and stored data.

// sharableRule reports whether a rule reads only the record, other collections
// and the signed in record. Request headers, context and time macros are not
// part of the key.
func sharableRule(rule *string) bool {
	if rule == nil {
		return true // locked to superusers, who skip rules
	}
	rest := strings.ReplaceAll(*rule, "@request.auth.", "")
	rest = strings.ReplaceAll(rest, "@collection.", "")
	return !strings.Contains(rest, "@")
}

// sharable reports whether this request's answer may be cached and replayed,
// and returns the collection and action ("list" or "view") it reads.
func sharable(e *core.RequestEvent) (*core.Collection, string, bool) {
	// only the built-in handlers: an app route at a literal records path can
	// decide by anything
	action := ""
	switch {
	case strings.HasSuffix(e.Request.Pattern, "/api/collections/{collection}/records"):
		action = "list"
	case strings.HasSuffix(e.Request.Pattern, "/api/collections/{collection}/records/{id}"):
		action = "view"
	default:
		return nil, "", false
	}

	// app hooks can allow, reject or rewrite by anything in the request
	app := e.App
	if app.OnRecordsListRequest().Length() > 0 || app.OnRecordViewRequest().Length() > 0 || app.OnRecordEnrich().Length() > 0 {
		return nil, "", false
	}

	// @request.* filters and @random sorting, however they are encoded
	query, err := url.QueryUnescape(e.Request.URL.RawQuery)
	if err != nil || strings.Contains(query, "@") {
		return nil, "", false
	}

	collection, err := app.FindCachedCollectionByNameOrId(e.Request.PathValue("collection"))
	if err != nil {
		return nil, "", false
	}

	if e.HasSuperuserAuth() {
		return collection, action, true
	}

	// expanded relations apply the rules of other collections
	if e.Request.URL.Query().Has("expand") {
		return nil, "", false
	}

	rule := collection.ListRule
	if action == "view" {
		rule = collection.ViewRule
	}

	// the manage rule decides which auth fields a response shows
	ok := sharableRule(rule) && (!collection.IsAuth() || sharableRule(collection.ManageRule))

	return collection, action, ok
}
