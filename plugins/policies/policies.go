// Package policies provides managed application roles and rule templates for
// ordinary collection APIs. It does not create SQLite engine principals.
package policies

import (
	"database/sql"
	"errors"
	"net/http"
	"regexp"
	"strconv"

	"github.com/pocketbase/dbx"
	"github.com/segz7448/novabase/apis"
	"github.com/segz7448/novabase/core"
)

const (
	RolesCollection       = "_nb_roles"
	AssignmentsCollection = "_nb_role_assignments"
)

var safeID = regexp.MustCompile(`^[a-zA-Z0-9_\-]{1,100}$`)

func MustRegister(app core.App) {
	app.OnBootstrap().BindFunc(func(e *core.BootstrapEvent) error {
		if err := e.Next(); err != nil {
			return err
		}
		return ensure(e.App)
	})
	app.OnRecordValidate(AssignmentsCollection).BindFunc(func(e *core.RecordEvent) error {
		id := e.Record.GetString("auth_collection")
		col, err := e.App.FindCollectionByNameOrId(id)
		if err != nil || col.Id != id || !col.IsAuth() || col.Name == core.CollectionNameSuperusers {
			return errors.New("auth_collection must be the ID of an application auth collection")
		}
		if _, err := e.App.FindRecordById(col, e.Record.GetString("member")); err != nil {
			return errors.New("member is not a record in the selected auth collection")
		}
		return e.Next()
	})
	app.OnRecordDelete().BindFunc(func(e *core.RecordEvent) error {
		col := e.Record.Collection()
		if !col.IsAuth() || col.Name == core.CollectionNameSuperusers {
			return e.Next()
		}
		a := e.App
		return a.RunInTransaction(func(tx core.App) error {
			if err := deleteAssignments(tx, dbx.HashExp{"auth_collection": col.Id, "member": e.Record.Id}); err != nil {
				return err
			}
			e.App = tx
			defer func() { e.App = a }()
			return e.Next()
		})
	})
	app.OnCollectionDelete().BindFunc(func(e *core.CollectionEvent) error {
		if !e.Collection.IsAuth() || e.Collection.Name == core.CollectionNameSuperusers {
			return e.Next()
		}
		a := e.App
		return a.RunInTransaction(func(tx core.App) error {
			if err := deleteAssignments(tx, dbx.HashExp{"auth_collection": e.Collection.Id}); err != nil {
				return err
			}
			e.App = tx
			defer func() { e.App = a }()
			return e.Next()
		})
	})
	app.OnServe().BindFunc(func(e *core.ServeEvent) error {
		r := e.Router.Group("/api/novabase/policy-templates").Bind(apis.RequireSuperuserAuth())
		r.GET("", listTemplates)
		r.POST("/preview", preview)
		return e.Next()
	})
}

func ensure(app core.App) error {
	roles, err := app.FindCollectionByNameOrId(RolesCollection)
	if errors.Is(err, sql.ErrNoRows) {
		roles = core.NewBaseCollection(RolesCollection)
		roles.System = true
		roles.Fields.Add(&core.TextField{Name: "name", Required: true, Pattern: `^[a-z][a-z0-9_\-]{0,63}$`, Presentable: true},
			&core.TextField{Name: "description", Max: 400})
		roles.AddIndex("idx_nb_role_name", true, "name", "")
		err = app.Save(roles)
	}
	if err != nil {
		return err
	}
	if _, err = app.FindCollectionByNameOrId(AssignmentsCollection); err == nil || !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	c := core.NewBaseCollection(AssignmentsCollection)
	c.System = true
	c.Fields.Add(&core.RelationField{Name: "role", Required: true, CollectionId: roles.Id, CascadeDelete: true},
		&core.TextField{Name: "auth_collection", Required: true, Pattern: safeID.String()},
		&core.TextField{Name: "member", Required: true, Max: 150})
	c.AddIndex("idx_nb_role_member", true, "auth_collection,member,role", "")
	return app.Save(c)
}

func deleteAssignments(app core.App, exp dbx.Expression) error {
	if _, err := app.FindCollectionByNameOrId(AssignmentsCollection); errors.Is(err, sql.ErrNoRows) {
		return nil
	} else if err != nil {
		return err
	}
	_, err := app.DB().Delete(AssignmentsCollection, exp).Execute()
	return err
}

type Template struct {
	ID          string `json:"id"`
	Description string `json:"description"`
}

var templates = []Template{
	{"admin-only", "Only superusers can access collection records."},
	{"authenticated-read", "Signed-in accounts can read; only superusers can write."},
	{"public-read", "Anyone can read; only superusers can write."},
	{"owner", "Owners can manage their own records without transferring ownership."},
	{"role-read", "Only members of a selected role can read; only superusers can write."},
}

type Rules struct {
	List   *string `json:"listRule"`
	View   *string `json:"viewRule"`
	Create *string `json:"createRule"`
	Update *string `json:"updateRule"`
	Delete *string `json:"deleteRule"`
}

func listTemplates(e *core.RequestEvent) error { return e.JSON(http.StatusOK, templates) }

func preview(e *core.RequestEvent) error {
	var in struct {
		Template   string `json:"template"`
		Collection string `json:"collection"`
		OwnerField string `json:"ownerField"`
		RoleID     string `json:"roleId"`
	}
	if err := e.BindBody(&in); err != nil {
		return e.BadRequestError("Invalid policy preview input.", nil)
	}
	col, err := e.App.FindCollectionByNameOrId(in.Collection)
	if err != nil || col.System || !col.IsBase() {
		return e.BadRequestError("Select a non-system base collection.", nil)
	}
	var rules Rules
	const signedIn = `@request.auth.id != ""`
	switch in.Template {
	case "admin-only":
	case "authenticated-read":
		rule := signedIn
		rules.List, rules.View = &rule, &rule
	case "public-read":
		rule := ""
		rules.List, rules.View = &rule, &rule
	case "owner":
		field, ok := col.Fields.GetByName(in.OwnerField).(*core.RelationField)
		if !ok || !safeID.MatchString(in.OwnerField) || field.IsMultiple() {
			return e.BadRequestError("Select a single-owner relation field.", nil)
		}
		auth, err := e.App.FindCollectionByNameOrId(field.CollectionId)
		if err != nil || !auth.IsAuth() || auth.Name == core.CollectionNameSuperusers || !safeID.MatchString(auth.Id) {
			return e.BadRequestError("The owner relation must point to an application auth collection.", nil)
		}
		base := signedIn + ` && @request.auth.collectionId = ` + strconv.Quote(auth.Id)
		own := base + ` && ` + field.Name + ` = @request.auth.id`
		create := base + ` && @request.body.` + field.Name + ` = @request.auth.id`
		update := own + ` && @request.body.` + field.Name + `:changed = false`
		rules = Rules{&own, &own, &create, &update, &own}
	case "role-read":
		role, err := e.App.FindRecordById(RolesCollection, in.RoleID)
		if err != nil || !safeID.MatchString(role.Id) {
			return e.BadRequestError("Select an existing managed role.", nil)
		}
		prefix := "@collection." + AssignmentsCollection + "."
		rule := signedIn + ` && ` + prefix + `auth_collection ?= @request.auth.collectionId && ` + prefix + `member ?= @request.auth.id && ` + prefix + `role ?= ` + strconv.Quote(role.Id)
		rules.List, rules.View = &rule, &rule
	default:
		return e.BadRequestError("Unknown policy template.", nil)
	}
	return e.JSON(http.StatusOK, rules)
}
