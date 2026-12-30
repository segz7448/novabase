package core

const schemaGuardsKey = "__nbSchemaGuards__"

// SchemaGuard runs around record table schema changes, inside the same
// transaction. It lets plugins that install SQLite objects referencing record
// columns (eg. triggers) remove them before the change and recreate them after.
type SchemaGuard struct {
	// Before is called with the old collection before its table is altered.
	Before func(txApp App, old *Collection) error
	// After is called with the new collection once its table is up to date.
	After func(txApp App, collection *Collection) error
}

// AddSchemaGuard registers g. Configure it during startup.
func AddSchemaGuard(app App, g SchemaGuard) {
	guards, _ := app.Store().Get(schemaGuardsKey).([]SchemaGuard)
	app.Store().Set(schemaGuardsKey, append(guards, g))
}

func runSchemaGuards(app App, before bool, c *Collection) error {
	guards, _ := app.Store().Get(schemaGuardsKey).([]SchemaGuard)
	for _, g := range guards {
		fn := g.After
		if before {
			fn = g.Before
		}
		if fn == nil {
			continue
		}
		if err := fn(app, c); err != nil {
			return err
		}
	}
	return nil
}
