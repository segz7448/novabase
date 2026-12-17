package functions

import (
	"context"

	"github.com/segz7448/novabase/core"
)

// InvokeCheckedWithContext is the context-aware form of InvokeChecked.
func InvokeCheckedWithContext(ctx context.Context, app core.App, name string, body any) (any, error) {
	return invoke(ctx, app, name, body, true)
}
