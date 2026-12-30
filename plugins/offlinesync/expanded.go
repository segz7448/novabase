package offlinesync

import (
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"regexp"
	"strings"
	"time"

	"github.com/pocketbase/dbx"
	"github.com/segz7448/novabase/apis"
	"github.com/segz7448/novabase/core"
	"github.com/segz7448/novabase/tools/search"
)

var clientID = regexp.MustCompile(`^[a-z0-9]{15}$`)

func (p *plugin) list(e *core.RequestEvent) error {
	return p.listPage(e, e.Request.URL.Query().Get("after"), nil)
}

func (p *plugin) listPage(e *core.RequestEvent, cursor string, selector *sliceSelector) error {
	const pageSize = 50
	if len(cursor) > 255 {
		return e.BadRequestError("Invalid cursor.", nil)
	}
	c, err := e.App.FindCachedCollectionByNameOrId(p.collection)
	if err != nil || !p.eligible(c) {
		return e.NotFoundError("", nil)
	}
	if err := apis.CheckRecordActionRateLimit(e, c, "list"); err != nil {
		return err
	}
	info, err := e.RequestInfo()
	if err != nil {
		return err
	}
	if !e.HasSuperuserAuth() && (c.ListRule == nil || c.ViewRule == nil) {
		return e.ForbiddenError("Offline listing is not permitted.", nil)
	}
	list := *info
	list.Method, list.Query, list.Body = "GET", map[string]string{}, nil
	out := struct {
		Items []snapshot `json:"items"`
		Next  string     `json:"nextCursor"`
	}{Items: []snapshot{}}
	err = e.App.RunInTransaction(func(tx core.App) error {
		q := tx.RecordQuery(c).WithContext(e.Request.Context()).AndWhere(dbx.NewExp("[["+c.Name+"]].[[id]] > {:cursor}", dbx.Params{"cursor": cursor})).OrderBy(c.Name + ".id ASC").Limit(pageSize + 1)
		if selector != nil {
			q.AndWhere(dbx.HashExp{c.Name + "." + selector.field: selector.value})
		}
		if !e.HasSuperuserAuth() {
			r := core.NewRecordFieldResolver(tx, c, &list, true)
			for _, rule := range []*string{c.ListRule, c.ViewRule} {
				if *rule == "" {
					continue
				}
				exp, err := search.FilterData(*rule).BuildExpr(r)
				if err != nil {
					return e.ForbiddenError("Could not evaluate offline access rules.", nil)
				}
				q.AndWhere(exp)
			}
			if err := r.UpdateQuery(q); err != nil {
				return err
			}
		}
		var records []*core.Record
		if err := q.All(&records); err != nil {
			return err
		}
		for i, r := range records {
			if i == pageSize {
				out.Next = records[i-1].Id
				if selector != nil {
					out.Next = selector.encode(out.Next)
				}
				break
			}
			s, err := p.pack(tx, e, r)
			if err != nil {
				return err
			}
			if selector == nil || selector.matches(s.Values) {
				out.Items = append(out.Items, s)
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	e.Response.Header().Set("Cache-Control", "no-store")
	return e.JSON(200, out)
}

func (p *plugin) create(e *core.RequestEvent) error {
	var in struct {
		ID     string         `json:"id"`
		Values map[string]any `json:"values"`
	}
	if err := e.BindBody(&in); err != nil || !clientID.MatchString(in.ID) || in.Values == nil || len(in.Values) > 32 {
		return e.BadRequestError("An offline record ID and field map are required.", nil)
	}
	c, err := e.App.FindCachedCollectionByNameOrId(p.collection)
	if err != nil || !p.eligible(c) {
		return e.NotFoundError("", nil)
	}
	for f := range in.Values {
		if !p.writable(c, f) {
			return e.BadRequestError("A field is not writable through offline sync.", nil)
		}
	}
	info, err := e.RequestInfo()
	if err != nil {
		return err
	}
	view := *info
	view.Method, view.Body = "GET", nil
	encoded, err := json.Marshal(in.Values)
	if err != nil {
		return e.BadRequestError("Invalid offline field values.", nil)
	}
	digest := sha256.Sum256(encoded)
	args := dbx.Params{"col": c.Id, "rec": in.ID, "actor": e.Auth.Collection().Id + ":" + e.Auth.Id,
		"digest": hex.EncodeToString(digest[:]), "now": time.Now().Unix(), "until": time.Now().Add(7 * 24 * time.Hour).Unix()}
	out := snapshot{ID: in.ID}
	err = e.App.RunInTransaction(func(tx core.App) error {
		if err := apis.CheckRecordActionRateLimit(e, c, "view"); err != nil {
			return err
		}
		// A replay by the same authenticated creator can acknowledge the original
		// effect but can never overwrite a row or bypass its current view rule.
		var replay int
		err := tx.DB().NewQuery(`SELECT 1 FROM _nb_sync_create_receipt WHERE collection_id={:col} AND record_id={:rec} AND actor={:actor} AND digest={:digest} AND expires_at>{:now}`).Bind(args).Row(&replay)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if replay == 0 {
			if _, err := tx.FindRecordById(c, in.ID); err == nil {
				return e.BadRequestError("Offline create could not be applied.", nil)
			} else if !errors.Is(err, sql.ErrNoRows) {
				return err
			}
			// Do not accept a different request for a recently used ID, including
			// one whose original row was deleted after the response was lost.
			var reserved int
			err := tx.DB().NewQuery(`SELECT 1 FROM _nb_sync_create_receipt WHERE collection_id={:col} AND record_id={:rec} AND expires_at>{:now}`).Bind(args).Row(&reserved)
			if err != nil && !errors.Is(err, sql.ErrNoRows) {
				return err
			}
			if reserved != 0 {
				return e.BadRequestError("Offline create could not be applied.", nil)
			}
			in.Values["id"] = in.ID
			if err := apis.ApplyOfflineCreate(tx, e, c, in.Values); err != nil {
				return err
			}
			if _, err := tx.DB().NewQuery(`INSERT OR REPLACE INTO _nb_sync_create_receipt VALUES ({:col},{:rec},{:actor},{:digest},{:until})`).Bind(args).Execute(); err != nil {
				return err
			}
			if _, err := tx.DB().NewQuery(`DELETE FROM _nb_sync_create_receipt WHERE rowid IN (SELECT rowid FROM _nb_sync_create_receipt WHERE expires_at<={:now} ORDER BY expires_at LIMIT 100)`).Bind(args).Execute(); err != nil {
				return err
			}
		}
		r, err := tx.FindRecordById(c, in.ID)
		if replay != 0 && errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		if ok, _ := tx.CanAccessRecord(r, &view, c.ViewRule); !ok {
			return nil
		}
		out, err = p.pack(tx, e, r)
		return err
	})
	if err != nil {
		return err
	}
	e.Response.Header().Set("Cache-Control", "no-store")
	return e.JSON(200, out)
}

func (p *plugin) remove(e *core.RequestEvent) error {
	rev := strings.Trim(e.Request.Header.Get("If-Match"), `"`)
	if len(rev) != 32 {
		return e.BadRequestError("Supply the base revision in If-Match.", nil)
	}
	var current snapshot
	conflict := false
	err := e.App.RunInTransaction(func(tx core.App) error {
		r, req, err := p.readable(tx, e, "view")
		if err != nil {
			return err
		}
		// Check delete rules before disclosing a stale version.
		del := *req
		del.Method, del.Body = "DELETE", nil
		if ok, _ := tx.CanAccessRecord(r, &del, r.Collection().DeleteRule); !ok {
			return e.NotFoundError("", nil)
		}
		current, err = p.pack(tx, e, r)
		if err != nil {
			return err
		}
		if current.Revision != rev {
			conflict = true
			return nil
		}
		return apis.ApplyOfflineDelete(tx, e, r.Collection(), r.Id)
	})
	if err != nil {
		return err
	}
	e.Response.Header().Set("Cache-Control", "no-store")
	if conflict {
		return e.JSON(409, current)
	}
	return e.NoContent(204)
}
