package apis

import (
	"context"
	"net/http"
)

type internalRoutePolicyKey struct{}
type noSharedCacheKey struct{}

// InternalRoutePolicy validates a synthetic HTTP operation before it's dispatched
// internally (batch, offline sync and OAuth record creation). The actual method
// and path, inherited Host, and effective headers are available on the request.
// It can return a new request containing verified authentication context.
type InternalRoutePolicy func(*http.Request) (*http.Request, error)

// WithInternalRoutePolicy installs the server's route guard on internal HTTP operations.
func WithInternalRoutePolicy(r *http.Request, check InternalRoutePolicy) *http.Request {
	return r.WithContext(context.WithValue(r.Context(), internalRoutePolicyKey{}, check))
}

func applyInternalRoutePolicy(parent, child *http.Request) (*http.Request, error) {
	if check, _ := parent.Context().Value(internalRoutePolicyKey{}).(InternalRoutePolicy); check != nil {
		return check(child.WithContext(parent.Context()))
	}
	return child, nil
}

// WithoutSharedResponseCache marks responses that must not use shared storage.
func WithoutSharedResponseCache(r *http.Request) *http.Request {
	return r.WithContext(context.WithValue(r.Context(), noSharedCacheKey{}, true))
}

// IsSharedResponseCacheDisabled reports an explicit route-policy cache prohibition.
func IsSharedResponseCacheDisabled(r *http.Request) bool {
	disabled, _ := r.Context().Value(noSharedCacheKey{}).(bool)
	return disabled
}
