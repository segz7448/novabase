// Package policytest exercises NovaBase's real CRUD router against synthetic records.
package policytest

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http/httptest"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/segz7448/novabase/apis"
	"github.com/segz7448/novabase/core"
	"github.com/segz7448/novabase/plugins/policies"
	"github.com/segz7448/novabase/tools/security"
	"github.com/spf13/cobra"
)

const sizeLimit = 512 << 10

var identity = regexp.MustCompile(`^[A-Za-z0-9_-]{1,85}$`)
var safeField = regexp.MustCompile(`^[A-Za-z0-9_]{1,85}$`)
var slots = make(chan struct{}, 2)
var errBusy = errors.New("policy test capacity is busy")

type fixture struct {
	Collection string         `json:"collection"`
	ID         string         `json:"id"`
	Values     map[string]any `json:"values"`
}
type subject struct {
	Name       string         `json:"name"`
	Collection string         `json:"collection"`
	ID         string         `json:"id"`
	Values     map[string]any `json:"values"`
}
type example struct {
	Name       string                     `json:"name"`
	As         string                     `json:"as"`
	Method     string                     `json:"method"`
	Collection string                     `json:"collection"`
	ID         string                     `json:"id"`
	Body       map[string]any             `json:"body"`
	Status     int                        `json:"status"`
	IDs        *[]string                  `json:"ids"`
	Fields     map[string]json.RawMessage `json:"fields"`
	Absent     []string                   `json:"absent"`
}
type matrix struct {
	Subjects []subject       `json:"subjects"`
	Fixtures []fixture       `json:"fixtures"`
	Cases    []example       `json:"cases"`
	Schema   json.RawMessage `json:"schema"`
}
type result struct {
	Name     string   `json:"name"`
	Passed   bool     `json:"passed"`
	Expected int      `json:"expected"`
	Actual   int      `json:"actual"`
	Notes    []string `json:"notes,omitempty"`
}
type report struct {
	Passed  int      `json:"passed"`
	Failed  int      `json:"failed"`
	Results []result `json:"results"`
}

func parse(r io.Reader) (matrix, error) {
	var m matrix
	d := json.NewDecoder(io.LimitReader(r, sizeLimit+1))
	d.DisallowUnknownFields()
	d.UseNumber()
	if err := d.Decode(&m); err != nil {
		return m, fmt.Errorf("invalid matrix JSON: %w", err)
	}
	var extra any
	if d.Decode(&extra) != io.EOF {
		return m, errors.New("pass exactly one JSON matrix")
	}
	if d.InputOffset() > sizeLimit {
		return m, errors.New("policy matrix exceeds the file limit")
	}
	return m, validate(m)
}
func allowedCollection(name string) bool {
	return identity.MatchString(name) && name != core.CollectionNameSuperusers && (!strings.HasPrefix(name, "_") || name == "_pb_users_auth_" || name == "_nb_roles" || name == "_nb_role_assignments")
}
func validate(m matrix) error {
	if len(m.Subjects) > 12 || len(m.Fixtures) > 100 || len(m.Cases) == 0 || len(m.Cases) > 150 {
		return errors.New("matrix needs 1-150 cases, up to 12 users and 100 seed records")
	}
	actors := map[string]bool{"guest": true}
	for _, s := range m.Subjects {
		if !identity.MatchString(s.Name) || actors[s.Name] || !allowedCollection(s.Collection) || !identity.MatchString(s.ID) || !mapFields(s.Values) {
			return errors.New("invalid or duplicate subject")
		}
		actors[s.Name] = true
	}
	for _, f := range m.Fixtures {
		if !allowedCollection(f.Collection) || !identity.MatchString(f.ID) || !mapFields(f.Values) {
			return errors.New("invalid fixture")
		}
	}
	names := map[string]bool{}
	for _, c := range m.Cases {
		if strings.TrimSpace(c.Name) == "" || len(c.Name) > 150 || names[c.Name] || !actors[c.As] || !allowedCollection(c.Collection) || strings.HasPrefix(c.Collection, "_nb_") || c.Status < 200 || c.Status >= 500 || !mapFields(c.Body) {
			return errors.New("invalid or duplicate policy case")
		}
		names[c.Name] = true
		if (c.ID != "" && !identity.MatchString(c.ID)) || (c.ID == "" && c.Method != "GET" && c.Method != "POST") || (c.ID != "" && c.Method == "POST") {
			return errors.New("method and record ID do not match")
		}
		if !slices.Contains([]string{"GET", "POST", "PATCH", "DELETE"}, c.Method) {
			return errors.New("only collection CRUD can be tested")
		}
		if c.IDs != nil && (c.Method != "GET" || c.ID != "") {
			return errors.New("ids assertion requires a collection list")
		}
		if len(c.Fields) > 24 || len(c.Absent) > 24 {
			return errors.New("too many field assertions")
		}
		for key := range c.Fields {
			if !safeField.MatchString(key) {
				return errors.New("invalid field assertion")
			}
		}
		for _, key := range c.Absent {
			if !safeField.MatchString(key) {
				return errors.New("invalid absence assertion")
			}
		}
	}
	return nil
}
func mapFields(fields map[string]any) bool {
	if len(fields) > 50 {
		return false
	}
	for key := range fields {
		if !safeField.MatchString(key) {
			return false
		}
	}
	return true
}

func schemaFor(app core.App) (json.RawMessage, error) {
	cols, err := app.FindAllCollections()
	if err != nil {
		return nil, err
	}
	out := make([]*core.Collection, 0, len(cols))
	for _, c := range cols {
		if allowedCollection(c.Name) || c.Name == "users" {
			out = append(out, c)
		}
	}
	return json.Marshal(out)
}

func loadSchema(app core.App, raw []byte) error {
	var schema []map[string]any
	if err := json.Unmarshal(raw, &schema); err != nil || len(schema) == 0 || len(schema) > 100 {
		return errors.New("provide a NovaBase schema export with up to 100 usable collections")
	}
	use := make([]map[string]any, 0, len(schema))
	for _, c := range schema {
		name, ok := c["name"].(string)
		if !ok || !allowedCollection(name) {
			continue
		}
		// Prevent real endpoint/credential use. Fixture users never use OAuth/email.
		delete(c, "authToken")
		delete(c, "fileToken")
		delete(c, "emailChangeToken")
		delete(c, "passwordResetToken")
		delete(c, "verificationToken")
		delete(c, "oauth2")
		if name == "users" || name == "_nb_roles" || name == "_nb_role_assignments" {
			delete(c, "system")
		}
		use = append(use, c)
	}
	if len(use) == 0 {
		return errors.New("schema contains no usable collections")
	}
	return app.ImportCollections(use, false)
}

func Run(ctx context.Context, m matrix) (report, error) {
	result := report{Results: []result{}}
	select {
	case slots <- struct{}{}:
		defer func() { <-slots }()
	default:
		return result, errBusy
	}
	tmp, err := os.MkdirTemp("", "novabase-policytest-")
	if err != nil {
		return result, err
	}
	defer os.RemoveAll(tmp)
	app := core.NewBaseApp(core.BaseAppConfig{DataDir: tmp})
	policies.MustRegister(app)
	if err := app.Bootstrap(); err != nil {
		return result, err
	}
	defer app.ClearBootstrap()
	if err := loadSchema(app, m.Schema); err != nil {
		return result, fmt.Errorf("could not import isolated schema: %w", err)
	}
	tokens := map[string]string{}
	for _, s := range m.Subjects {
		if err := ctx.Err(); err != nil {
			return result, err
		}
		collection, err := app.FindCachedCollectionByNameOrId(s.Collection)
		if err != nil || !collection.IsAuth() || collection.Name == core.CollectionNameSuperusers {
			return result, fmt.Errorf("subject %s must use an application auth collection", s.Name)
		}
		record := core.NewRecord(collection)
		record.Load(s.Values)
		record.Id = s.ID
		record.SetPassword(security.RandomString(60))
		if record.Email() == "" {
			record.SetEmail(s.ID + "@example.test")
		}
		if err := app.Save(record); err != nil {
			return result, fmt.Errorf("could not save synthetic subject %s: %w", s.Name, err)
		}
		token, err := record.NewAuthToken()
		if err != nil {
			return result, err
		}
		tokens[s.Name] = token
	}
	for _, f := range m.Fixtures {
		if err := ctx.Err(); err != nil {
			return result, err
		}
		c, err := app.FindCachedCollectionByNameOrId(f.Collection)
		if err != nil || !c.IsBase() {
			return result, fmt.Errorf("fixture %s must use a base collection", f.ID)
		}
		record := core.NewRecord(c)
		record.Load(f.Values)
		record.Id = f.ID
		if err := app.Save(record); err != nil {
			return result, fmt.Errorf("could not save synthetic fixture %s: %w", f.ID, err)
		}
	}
	r, err := apis.NewRouter(app)
	if err != nil {
		return result, err
	}
	mux, err := r.BuildMux()
	if err != nil {
		return result, err
	}
	for _, test := range m.Cases {
		if err := ctx.Err(); err != nil {
			return result, err
		}
		path := "/api/collections/" + url.PathEscape(test.Collection) + "/records"
		if test.ID != "" {
			path += "/" + url.PathEscape(test.ID)
		} else if test.Method == "GET" {
			path += "?perPage=150&sort=id"
		}
		var body io.Reader
		if test.Body != nil {
			raw, err := json.Marshal(test.Body)
			if err != nil {
				return result, err
			}
			body = bytes.NewReader(raw)
		}
		req := httptest.NewRequestWithContext(ctx, test.Method, path, body)
		req.Header.Set("Content-Type", "application/json")
		if token := tokens[test.As]; token != "" {
			req.Header.Set("Authorization", token)
		}
		recorder := httptest.NewRecorder()
		mux.ServeHTTP(recorder, req)
		out := resultFor(test, recorder.Code, recorder.Body.Bytes())
		if out.Passed {
			result.Passed++
		} else {
			result.Failed++
		}
		result.Results = append(result.Results, out)
	}
	return result, nil
}

func resultFor(test example, actual int, body []byte) result {
	out := result{Name: test.Name, Expected: test.Status, Actual: actual}
	if actual != test.Status {
		out.Notes = append(out.Notes, "HTTP status did not match.")
	}
	if test.IDs != nil || len(test.Fields) > 0 || len(test.Absent) > 0 {
		var response map[string]json.RawMessage
		if json.Unmarshal(body, &response) != nil || response == nil {
			out.Notes = append(out.Notes, "Expected a JSON object response.")
		} else {
			if test.IDs != nil {
				var items []struct {
					ID string `json:"id"`
				}
				var total int
				if json.Unmarshal(response["items"], &items) != nil || items == nil || json.Unmarshal(response["totalItems"], &total) != nil || total != len(items) {
					out.Notes = append(out.Notes, "Expected a complete unpaginated collection fixture.")
				} else {
					ids := []string{}
					for _, i := range items {
						ids = append(ids, i.ID)
					}
					given := slices.Clone(*test.IDs)
					slices.Sort(ids)
					slices.Sort(given)
					if !slices.Equal(ids, given) {
						out.Notes = append(out.Notes, "Visible record IDs did not match.")
					}
				}
			}
			for _, field := range test.Absent {
				if _, exists := response[field]; exists {
					out.Notes = append(out.Notes, "Unexpected field: "+field)
				}
			}
			for field, wanted := range test.Fields {
				got, exists := response[field]
				if !exists || !sameJSON(wanted, got) {
					out.Notes = append(out.Notes, "Unexpected value for field: "+field)
				}
			}
		}
	}
	out.Passed = len(out.Notes) == 0
	return out
}
func sameJSON(one, two []byte) bool {
	var a, b any
	if json.Unmarshal(one, &a) != nil || json.Unmarshal(two, &b) != nil {
		return false
	}
	x, _ := json.Marshal(a)
	y, _ := json.Marshal(b)
	return bytes.Equal(x, y)
}

func Register(app core.App, root *cobra.Command) {
	app.OnServe().BindFunc(func(e *core.ServeEvent) error {
		e.Router.POST("/api/novabase/policy-tests/run", httpRun).Bind(apis.RequireSuperuserAuth(), apis.BodyLimit(sizeLimit))
		return e.Next()
	})
	cmd := &cobra.Command{Use: "policy-test MATRIX", Short: "Check data rules against synthetic fixtures using the real CRUD API", Args: cobra.ExactArgs(1), Annotations: map[string]string{core.SkipBootstrapAnnotation: "true"}, RunE: func(c *cobra.Command, args []string) error {
		f, err := os.Open(args[0])
		if err != nil {
			return err
		}
		defer f.Close()
		m, err := parse(f)
		if err != nil {
			return err
		}
		if len(m.Schema) == 0 {
			return errors.New("CLI matrices must include a schema export")
		}
		ctx, cancel := context.WithTimeout(c.Context(), 30*time.Second)
		defer cancel()
		r, err := Run(ctx, m)
		if err != nil {
			return err
		}
		enc := json.NewEncoder(c.OutOrStdout())
		enc.SetIndent("", "  ")
		if err = enc.Encode(r); err != nil {
			return err
		}
		if r.Failed > 0 {
			return fmt.Errorf("%d policy cases failed", r.Failed)
		}
		return nil
	}}
	root.AddCommand(cmd)
}
func httpRun(e *core.RequestEvent) error {
	e.Response.Header().Set("Cache-Control", "no-store")
	m, err := parse(e.Request.Body)
	if err != nil {
		return e.BadRequestError("Invalid policy test matrix: "+err.Error(), nil)
	}
	if len(m.Schema) == 0 {
		m.Schema, err = schemaFor(e.App)
		if err != nil {
			return err
		}
	}
	ctx, cancel := context.WithTimeout(e.Request.Context(), 30*time.Second)
	defer cancel()
	r, err := Run(ctx, m)
	if errors.Is(err, errBusy) {
		return e.Error(429, "Two tests are already running; try again later.", nil)
	}
	if err != nil {
		return e.BadRequestError("Could not run policy tests: "+err.Error(), nil)
	}
	return e.JSON(200, r)
}
