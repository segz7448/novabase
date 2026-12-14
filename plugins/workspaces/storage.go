package workspaces

import (
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/url"
	"strings"
	"time"
	"unicode"

	"github.com/pocketbase/dbx"
	"github.com/segz7448/novabase/core"
	"github.com/segz7448/novabase/tools/security"
)

const maxFiles = 100
const maxBytes = 25 << 20

type doc struct {
	ID       string          `db:"id" json:"id"`
	Key      string          `db:"key" json:"key"`
	Data     string          `db:"body" json:"-"`
	Body     json.RawMessage `db:"-" json:"body,omitempty"`
	Revision string          `db:"revision" json:"revision"`
	Updated  int64           `db:"updated" json:"updatedAt"`
}

func read(e *core.RequestEvent, fn func(core.App) error) error {
	noStore(e)
	return notFound(e, e.App.RunInTransaction(func(tx core.App) error {
		if _, err := level(tx, e, 1); err != nil {
			return err
		}
		return fn(tx)
	}))
}
func page(e *core.RequestEvent) (dbx.Params, error) {
	a := accountKey(e)
	after := e.Request.URL.Query().Get("after")
	if after != "" && !tokenID.MatchString(after) {
		return nil, e.BadRequestError("Invalid page cursor.", nil)
	}
	a["after"] = after
	return a, nil
}
func documents(e *core.RequestEvent) error {
	a, err := page(e)
	if err != nil {
		return err
	}
	out := []doc{}
	err = read(e, func(tx core.App) error {
		return tx.DB().NewQuery(`SELECT id,key,revision,updated FROM _nb_workspace_docs WHERE workspace={:w} AND id>{:after} ORDER BY id LIMIT 51`).Bind(a).All(&out)
	})
	if err != nil {
		return err
	}
	next := ""
	if len(out) > 50 {
		out = out[:50]
		next = out[49].ID
	}
	return e.JSON(200, map[string]any{"documents": out, "nextCursor": next})
}
func document(e *core.RequestEvent) error {
	a := accountKey(e)
	a["id"] = e.Request.PathValue("document")
	var d doc
	err := read(e, func(tx core.App) error {
		return tx.DB().NewQuery(`SELECT id,key,body,revision,updated FROM _nb_workspace_docs WHERE workspace={:w} AND id={:id}`).Bind(a).One(&d)
	})
	if err != nil {
		return err
	}
	d.Body = json.RawMessage(d.Data)
	return e.JSON(200, d)
}
func writeDoc(e *core.RequestEvent) error {
	var in struct {
		Key      string          `json:"key"`
		Body     json.RawMessage `json:"body"`
		Revision string          `json:"revision"`
	}
	update := e.Request.Method == "PATCH"
	if e.BindBody(&in) != nil || len(strings.TrimSpace(in.Key)) == 0 || len(in.Key) > 160 || len(in.Body) > 64<<10 || !json.Valid(in.Body) || update && !tokenID.MatchString(in.Revision) {
		return e.BadRequestError("Supply a document key, a JSON value up to 64 KiB, and its revision when editing.", nil)
	}
	id := e.Request.PathValue("document")
	if !update {
		id = security.RandomString(24)
	}
	next := security.RandomString(24)
	now := time.Now().UnixMilli()
	err := withWrite(e, 2, func(tx core.App, _ string) error {
		a := accountKey(e)
		a["id"], a["key"], a["body"], a["old"], a["rev"], a["now"] = id, strings.TrimSpace(in.Key), string(in.Body), in.Revision, next, now
		if !update {
			var n int
			if err := tx.DB().NewQuery(`SELECT count(*) FROM _nb_workspace_docs WHERE workspace={:w}`).Bind(a).Row(&n); err != nil {
				return err
			}
			if n >= maxDocs {
				return errCapacity
			}
		}
		var existing string
		err := tx.DB().NewQuery(`SELECT id FROM _nb_workspace_docs WHERE workspace={:w} AND key={:key} AND id!={:id}`).Bind(a).Row(&existing)
		if err == nil {
			return errConflict
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		q := `INSERT INTO _nb_workspace_docs VALUES ({:w},{:id},{:key},{:body},{:rev},{:now})`
		if update {
			q = `UPDATE _nb_workspace_docs SET key={:key},body={:body},revision={:rev},updated={:now} WHERE workspace={:w} AND id={:id} AND revision={:old}`
		}
		set, err := tx.DB().NewQuery(q).Bind(a).Execute()
		if err != nil {
			return err
		}
		n, err := set.RowsAffected()
		if err != nil {
			return err
		}
		if n != 1 {
			return errConflict
		}
		return nil
	})
	if err != nil {
		return err
	}
	status := 201
	if update {
		status = 200
	}
	return e.JSON(status, doc{ID: id, Key: strings.TrimSpace(in.Key), Revision: next, Updated: now, Body: in.Body})
}
func deleteDoc(e *core.RequestEvent) error {
	revision := strings.Trim(e.Request.Header.Get("If-Match"), `"`)
	if !tokenID.MatchString(revision) {
		return e.BadRequestError("Use the document revision in If-Match.", nil)
	}
	err := withWrite(e, 2, func(tx core.App, _ string) error {
		a := accountKey(e)
		a["id"], a["rev"] = e.Request.PathValue("document"), revision
		res, err := tx.DB().NewQuery(`DELETE FROM _nb_workspace_docs WHERE workspace={:w} AND id={:id} AND revision={:rev}`).Bind(a).Execute()
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return err
		}
		if n != 1 {
			return errConflict
		}
		return nil
	})
	if err != nil {
		return err
	}
	return e.NoContent(204)
}

type fileRow struct {
	ID      string `db:"id" json:"id"`
	Name    string `db:"name" json:"name"`
	Size    int    `db:"size" json:"size"`
	Created int64  `db:"created" json:"createdAt"`
	Data    []byte `db:"data" json:"-"`
}

func files(e *core.RequestEvent) error {
	a, err := page(e)
	if err != nil {
		return err
	}
	out := []fileRow{}
	err = read(e, func(tx core.App) error {
		return tx.DB().NewQuery(`SELECT id,name,length(data) AS size,created FROM _nb_workspace_files WHERE workspace={:w} AND id>{:after} ORDER BY id LIMIT 51`).Bind(a).All(&out)
	})
	if err != nil {
		return err
	}
	next := ""
	if len(out) > 50 {
		out = out[:50]
		next = out[49].ID
	}
	return e.JSON(200, map[string]any{"files": out, "nextCursor": next})
}
func upload(e *core.RequestEvent) error {
	name, err := url.QueryUnescape(e.Request.Header.Get("X-NovaBase-File-Name"))
	name = strings.TrimSpace(name)
	if err != nil || name == "" || len(name) > 160 || strings.ContainsAny(name, `/\`) || strings.ContainsFunc(name, unicode.IsControl) {
		return e.BadRequestError("Supply a URL-encoded file name in X-NovaBase-File-Name.", nil)
	}
	if e.Request.Header.Get("Content-Type") != "application/octet-stream" {
		return e.BadRequestError("Send a binary file as application/octet-stream.", nil)
	}
	raw, err := io.ReadAll(io.LimitReader(e.Request.Body, (1<<20)+1))
	if err != nil || len(raw) == 0 || len(raw) > 1<<20 {
		return e.BadRequestError("Upload a nonempty file no larger than 1 MiB.", nil)
	}
	out := fileRow{ID: security.RandomString(24), Name: name, Created: time.Now().UnixMilli(), Size: len(raw)}
	err = withWrite(e, 2, func(tx core.App, _ string) error {
		a := accountKey(e)
		a["id"], a["name"], a["bytes"], a["at"] = out.ID, out.Name, raw, out.Created
		var limit struct {
			N     int `db:"n"`
			Bytes int `db:"bytes"`
		}
		if err := tx.DB().NewQuery(`SELECT count(*) as n,COALESCE(sum(length(data)),0) AS bytes FROM _nb_workspace_files WHERE workspace={:w}`).Bind(a).One(&limit); err != nil {
			return err
		}
		if limit.N >= maxFiles || limit.Bytes+len(raw) > maxBytes {
			return errCapacity
		}
		_, err := tx.DB().NewQuery(`INSERT INTO _nb_workspace_files VALUES ({:w},{:id},{:name},{:bytes},{:at})`).Bind(a).Execute()
		return err
	})
	if err != nil {
		return err
	}
	return e.JSON(201, out)
}
func download(e *core.RequestEvent) error {
	a := accountKey(e)
	a["id"] = e.Request.PathValue("file")
	var f fileRow
	err := read(e, func(tx core.App) error {
		return tx.DB().NewQuery(`SELECT id,name,data FROM _nb_workspace_files WHERE workspace={:w} AND id={:id}`).Bind(a).One(&f)
	})
	if err != nil {
		return err
	}
	e.Response.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": f.Name}))
	e.Response.Header().Set("Content-Security-Policy", "sandbox; default-src 'none'")
	return e.Blob(200, "application/octet-stream", f.Data)
}
func deleteFile(e *core.RequestEvent) error {
	err := withWrite(e, 2, func(tx core.App, _ string) error {
		a := accountKey(e)
		a["id"] = e.Request.PathValue("file")
		res, err := tx.DB().NewQuery(`DELETE FROM _nb_workspace_files WHERE workspace={:w} AND id={:id}`).Bind(a).Execute()
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return err
		}
		if n != 1 {
			return sql.ErrNoRows
		}
		return nil
	})
	if err != nil {
		return err
	}
	return e.NoContent(204)
}
