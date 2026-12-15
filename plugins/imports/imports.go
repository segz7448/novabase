// Package imports loads CSV or JSON data into a collection with column
// mapping, per-row error reporting, a dry-run mode that validates inside a
// rolled-back transaction, and skip or abort failure modes. Superuser-only:
// imports write arbitrary records.
package imports

import (
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/segz7448/novabase/apis"
	"github.com/segz7448/novabase/core"
)

// Base is the URL prefix of the import route.
const Base = "/api/novabase/import"

const maxRows = 50000
const maxErrors = 100

var errInput = errors.New("invalid import")

// RowError pinpoints one failed row.
type RowError struct {
	Row     int    `json:"row"`
	Message string `json:"message"`
}

// Result summarizes one import run.
type Result struct {
	DryRun   bool       `json:"dryRun"`
	Total    int        `json:"total"`
	Imported int        `json:"imported"`
	Failed   int        `json:"failed"`
	Errors   []RowError `json:"errors"`
}

// Register binds the route.
func Register(app core.App) {
	app.OnServe().BindFunc(func(e *core.ServeEvent) error {
		e.Router.POST(Base+"/{collection}", importHTTP).Bind(apis.RequireSuperuserAuth(), apis.BodyLimit(64<<20))
		return e.Next()
	})
}

type importOptions struct {
	Format  string            `json:"format"`            // csv | json (default: sniff)
	DryRun  bool              `json:"dryRun"`            // validate inside a rolled-back transaction
	OnError string            `json:"onError"`           // abort (default) | skip
	Mapping map[string]string `json:"mapping,omitempty"` // source column -> field name; absent columns auto-map by name
	Data    string            `json:"data,omitempty"`    // inline payload; multipart file wins when both exist
}

func importHTTP(e *core.RequestEvent) error {
	e.Response.Header().Set("Cache-Control", "no-store")
	name := e.Request.PathValue("collection")
	col, err := e.App.FindCachedCollectionByNameOrId(name)
	if err != nil || col.Name == core.CollectionNameSuperusers {
		return e.NotFoundError("Collection not found.", nil)
	}

	var opt importOptions
	var payload []byte
	ct := e.Request.Header.Get("Content-Type")
	if strings.HasPrefix(ct, "multipart/form-data") {
		if err := e.Request.ParseMultipartForm(64 << 20); err != nil {
			return e.BadRequestError("Could not read the upload.", nil)
		}
		if raw := e.Request.FormValue("options"); raw != "" {
			if json.Unmarshal([]byte(raw), &opt) != nil {
				return e.BadRequestError("Invalid options.", nil)
			}
		}
		file, _, err := e.Request.FormFile("file")
		if err != nil {
			return e.BadRequestError("Attach the CSV or JSON file as 'file'.", nil)
		}
		defer file.Close()
		payload, err = io.ReadAll(io.LimitReader(file, 64<<20))
		if err != nil {
			return e.BadRequestError("Could not read the file.", nil)
		}
	} else {
		var body struct {
			importOptions
			Data string `json:"data"`
		}
		if err := e.BindBody(&body); err != nil {
			return e.BadRequestError("Invalid import request.", nil)
		}
		opt = body.importOptions
		payload = []byte(body.Data)
	}
	if len(payload) == 0 || len(payload) > 64<<20 {
		return e.BadRequestError("Empty or oversized import data.", nil)
	}
	if opt.OnError != "" && opt.OnError != "abort" && opt.OnError != "skip" {
		return e.BadRequestError("onError must be abort or skip.", nil)
	}

	rows, err := parseRows(opt.Format, payload)
	if err != nil {
		return e.BadRequestError(err.Error(), nil)
	}
	if len(rows) > maxRows {
		return e.BadRequestError(fmt.Sprintf("At most %d rows per import.", maxRows), nil)
	}
	if len(rows) == 0 {
		return e.BadRequestError("No data rows found.", nil)
	}

	result, err := Run(e.App, col, rows, opt)
	if err != nil {
		return e.InternalServerError("Import failed.", nil)
	}
	return e.JSON(200, result)
}

// parseRows normalizes CSV and JSON inputs into string maps. CSV takes the
// header row as column names; JSON takes a top-level array of objects whose
// scalar values are stringified.
func parseRows(format string, payload []byte) ([]map[string]string, error) {
	if format == "" {
		format = "csv"
		trimmed := strings.TrimSpace(string(payload))
		if strings.HasPrefix(trimmed, "[") {
			format = "json"
		}
	}
	switch format {
	case "csv":
		r := csv.NewReader(strings.NewReader(string(payload)))
		r.TrimLeadingSpace = true
		head, err := r.Read()
		if err != nil || len(head) == 0 {
			return nil, errors.New("the CSV file needs a header row")
		}
		for i, h := range head {
			head[i] = strings.TrimSpace(h)
		}
		var rows []map[string]string
		for {
			rec, err := r.Read()
			if errors.Is(err, io.EOF) {
				break
			}
			if err != nil {
				return nil, errors.New("CSV parse error: " + err.Error())
			}
			row := map[string]string{}
			for i, v := range rec {
				if i < len(head) {
					row[head[i]] = v
				}
			}
			rows = append(rows, row)
		}
		return rows, nil
	case "json":
		var arr []map[string]any
		if err := json.Unmarshal(payload, &arr); err != nil {
			return nil, errors.New("JSON imports need a top-level array of objects")
		}
		rows := make([]map[string]string, 0, len(arr))
		for _, obj := range arr {
			row := map[string]string{}
			for k, v := range obj {
				switch t := v.(type) {
				case string:
					row[k] = t
				case nil:
				default:
					raw, _ := json.Marshal(t)
					row[k] = string(raw)
				}
			}
			rows = append(rows, row)
		}
		return rows, nil
	}
	return nil, errors.New("format must be csv or json")
}

// Run imports the rows. Dry runs and abort-on-error run inside a transaction
// that never commits on failure, so a failed import leaves no partial data.
func Run(app core.App, col *core.Collection, rows []map[string]string, opt importOptions) (Result, error) {
	res := Result{DryRun: opt.DryRun, Total: len(rows), Errors: []RowError{}}
	// resolve the field mapping once
	fields := map[string]bool{}
	for _, f := range col.Fields {
		fields[f.GetName()] = true
	}
	// union of columns across all rows (JSON rows may be sparse)
	columns := map[string]bool{}
	for _, row := range rows {
		for source := range row {
			columns[source] = true
		}
	}
	mapping := map[string]string{}
	for source := range columns {
		target := source
		if mapped, ok := opt.Mapping[source]; ok {
			target = mapped
		}
		if target == "" {
			continue // explicitly unmapped
		}
		if fields[target] {
			mapping[source] = target
		}
	}

	rollback := errors.New("rollback")
	aborted := false
	err := app.RunInTransaction(func(tx core.App) error {
		for i, row := range rows {
			rec := core.NewRecord(col)
			for source, target := range mapping {
				if v := strings.TrimSpace(row[source]); v != "" {
					rec.Set(target, v)
				}
			}
			if err := tx.Save(rec); err != nil {
				res.Failed++
				if len(res.Errors) < maxErrors {
					res.Errors = append(res.Errors, RowError{Row: i + 1, Message: trimErr(err)})
				}
				if opt.OnError != "skip" {
					aborted = true
					return rollback // abort: the whole import rolls back
				}
				continue
			}
			res.Imported++
		}
		if opt.DryRun {
			return rollback
		}
		return nil
	})
	if err != nil && !errors.Is(err, rollback) {
		return res, err
	}
	if aborted || opt.DryRun {
		// nothing was committed: on abort the transaction rolled back, and a
		// dry run never commits; report the would-be numbers accordingly
		if aborted {
			res.Imported = 0
		}
	}
	return res, nil
}

// trimErr flattens PocketBase validation errors to a readable line.
func trimErr(err error) string {
	msg := err.Error()
	if len(msg) > 300 {
		msg = msg[:300]
	}
	return msg
}
