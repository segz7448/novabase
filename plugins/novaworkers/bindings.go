package novaworkers

import (
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"

	"github.com/dop251/goja"
	"github.com/pocketbase/dbx"
	"github.com/segz7448/novabase/plugins/queues"
)

const (
	maxJSONValue    = 16 << 10
	maxObject       = 64 << 10
	maxDataKeys     = 1024 // per worker, per kind, across aliases
	maxSQLiteBytes  = 4 << 20
	maxStorageBytes = 16 << 20 // persisted base64 bytes
	maxPending      = 1000     // per pull queue
)

func (i *invocation) binding(b Binding) *goja.Object {
	o := i.rt.NewObject()
	query := func(sql string, p dbx.Params) *dbx.Query {
		return i.app.DB().NewQuery(sql).WithContext(i.ctx).Bind(p)
	}
	operation := func(write bool) {
		i.ops++
		i.budget(0)
		if write && !i.writable {
			i.fail(errors.New("safe HTTP methods cannot change bindings"))
		}
	}
	if b.Kind == "queue" {
		_ = o.Set("enqueue", func(call goja.FunctionCall) goja.Value {
			operation(true)
			payload, err := i.serialize(call.Argument(0), maxJSONValue)
			if err != nil {
				i.fail(err)
			}
			i.budget(len(payload))
			q, err := approvedQueue(i.app, b.QueueID)
			if err != nil {
				i.fail(err)
			}
			var pending int
			if err := query(`SELECT COUNT(*) FROM _nb_jobs WHERE queue={:queue} AND status IN ('pending','running')`, dbx.Params{"queue": q.GetString("name")}).Row(&pending); err != nil {
				i.fail(err)
			}
			if pending >= maxPending {
				i.fail(quota)
			}
			job, err := queues.EnqueueConfigured(i.app, q, json.RawMessage(payload), queues.Options{})
			if err != nil {
				i.fail(err)
			}
			return i.rt.ToValue(job.Id)
		})
		return o
	}
	params := func(call goja.FunctionCall) dbx.Params {
		v, ok := call.Argument(0).(goja.String)
		if !ok {
			i.fail(errors.New("a resource key must be a string"))
		}
		key := v.String()
		if !keyRE.MatchString(key) {
			i.fail(errors.New("invalid resource key"))
		}
		return dbx.Params{"worker": i.worker, "kind": b.Kind, "binding": b.Name, "key": key}
	}
	read := func(p dbx.Params) (string, bool) {
		var data string
		err := query(`SELECT data FROM _nb_worker_data WHERE worker={:worker} AND kind={:kind} AND binding={:binding} AND key={:key}`, p).Row(&data)
		if errors.Is(err, sql.ErrNoRows) {
			return "", false
		}
		if err != nil {
			i.fail(err)
		}
		return data, true
	}
	_ = o.Set("get", func(call goja.FunctionCall) goja.Value {
		operation(false)
		data, ok := read(params(call))
		if !ok {
			return goja.Undefined()
		}
		i.budget(len(data))
		if b.Kind == "storage" {
			return i.rt.ToValue(data)
		}
		v, err := i.jsonValue(data)
		if err != nil {
			i.fail(err)
		}
		return v
	})
	_ = o.Set("delete", func(call goja.FunctionCall) goja.Value {
		operation(true)
		result, err := query(`DELETE FROM _nb_worker_data WHERE worker={:worker} AND kind={:kind} AND binding={:binding} AND key={:key}`, params(call)).Execute()
		if err != nil {
			i.fail(err)
		}
		n, err := result.RowsAffected()
		if err != nil {
			i.fail(err)
		}
		return i.rt.ToValue(n == 1)
	})
	_ = o.Set("put", func(call goja.FunctionCall) goja.Value {
		operation(true)
		p := params(call)
		var data string
		maxTotal := maxSQLiteBytes
		if b.Kind == "storage" {
			maxTotal = maxStorageBytes
			v, ok := call.Argument(1).(goja.String)
			if !ok {
				i.fail(errors.New("storage accepts base64 strings"))
			}
			data = v.String()
			if len(data) > base64.StdEncoding.EncodedLen(maxObject) {
				i.fail(quota)
			}
			raw, err := base64.StdEncoding.Strict().DecodeString(data)
			if err != nil || len(raw) > maxObject || base64.StdEncoding.EncodeToString(raw) != data {
				i.fail(errors.New("invalid canonical base64 object"))
			}
		} else {
			var err error
			data, err = i.serialize(call.Argument(1), maxJSONValue)
			if err != nil {
				i.fail(err)
			}
		}
		i.budget(len(data))
		existing, found := read(p)
		var stats struct {
			Keys  int `db:"n"`
			Bytes int `db:"size"`
		}
		if err := query(`SELECT COUNT(*) n,COALESCE(SUM(length(CAST(data AS BLOB))),0) size FROM _nb_worker_data WHERE worker={:worker} AND kind={:kind}`, p).One(&stats); err != nil {
			i.fail(err)
		}
		if !found && stats.Keys >= maxDataKeys || stats.Bytes-len(existing)+len(data) > maxTotal {
			i.fail(quota)
		}
		p["data"] = data
		_, err := query(`INSERT INTO _nb_worker_data(worker,kind,binding,key,data) VALUES({:worker},{:kind},{:binding},{:key},{:data}) ON CONFLICT(worker,kind,binding,key) DO UPDATE SET data=excluded.data`, p).Execute()
		if err != nil {
			i.fail(err)
		}
		return goja.Undefined()
	})
	return o
}
