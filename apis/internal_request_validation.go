package apis

import "github.com/segz7448/novabase/core"

const internalRequestValidatorKey = "__nbInternalRequestValidator__"

// InternalRequestValidator checks the public request contract for a structured
// request which is dispatched internally, instead of going through the router.
// app can be transactional; base still carries the original HTTP request.
type InternalRequestValidator func(app core.App, base *core.RequestEvent, req *core.InternalRequest, infoContext string) error

// SetInternalRequestValidator registers the optional structured request validator.
func SetInternalRequestValidator(app core.App, fn InternalRequestValidator) {
	app.Store().Set(internalRequestValidatorKey, fn)
}

// ValidateInternalRequest invokes the registered validator, if present. Call
// before applying mutations on routes which dispatch a collection request.
func ValidateInternalRequest(app core.App, base *core.RequestEvent, req *core.InternalRequest, infoContext string) error {
	if validator, ok := app.Store().Get(internalRequestValidatorKey).(InternalRequestValidator); ok && validator != nil {
		return validator(app, base, req, infoContext)
	}
	return nil
}
