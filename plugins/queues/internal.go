package queues

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/pocketbase/dbx"
	"github.com/segz7448/novabase/core"
	"github.com/segz7448/novabase/plugins/requesttrace"
	"github.com/segz7448/novabase/tools/types"
)

const internalPrefix = "__nb_internal."

// InternalQueue is a code-registered handler backed by the normal persistent
// jobs table, leases, backoff and terminal states, rather than a public URL.
// A server embedding this plugin should register handlers before starting.
type InternalQueue struct {
	Name    string
	Timeout time.Duration
	Handler func(context.Context, *core.Record) (any, error)
}

func RegisterInternal(app core.App, conf InternalQueue) error {
	v, ok := instances.Load(app)
	if !ok {
		return errors.New("queues plugin is not registered")
	}
	if !strings.HasPrefix(conf.Name, internalPrefix) || !nameRe.MatchString(conf.Name) || conf.Timeout <= 0 || conf.Timeout > time.Minute || conf.Handler == nil {
		return errors.New("invalid internal queue")
	}
	p := v.(*plugin)
	if _, exists := p.internal[conf.Name]; exists {
		return errors.New("internal queue already registered")
	}
	p.internal[conf.Name] = conf
	return nil
}

// EnqueueInternal records the job in the caller's primary transaction. It does
// not contact any external service or need access to the root app instance.
func EnqueueInternal(tx core.App, name string, payload any, options Options) (*core.Record, error) {
	if _, ok := tx.NonconcurrentDB().(*dbx.Tx); !ok || !strings.HasPrefix(name, internalPrefix) {
		return nil, errors.New("internal job requires a primary transaction and an internal queue name")
	}
	return enqueue(tx, name, payload, options, nil)
}

func (p *plugin) pumpInternal() {
	for name, conf := range p.internal {
		p.mu.Lock()
		if p.running[name] > 0 {
			p.mu.Unlock()
			continue
		}
		p.running[name]++
		p.mu.Unlock()
		job, err := p.claim(name, conf.Timeout+5*time.Second)
		if err != nil || job == nil {
			p.mu.Lock()
			p.running[name]--
			p.mu.Unlock()
			continue
		}
		go func() {
			defer func() { p.mu.Lock(); p.running[name]--; p.mu.Unlock() }()
			ctx, cancel := context.WithTimeout(context.Background(), conf.Timeout)
			defer cancel()
			ctx = requesttrace.Attach(ctx, p.app, jobToken(job))
			ctx, done := requesttrace.Start(ctx, "queue", job.GetInt("attempts"))
			var result any
			var err error
			func() {
				defer func() {
					if recover() != nil {
						err = errors.New("internal queue handler failed")
					}
				}()
				result, err = conf.Handler(ctx, job)
			}()
			p.finish(job, result, err)
			if err != nil {
				done(500)
			} else {
				done(200)
			}
		}()
	}
}

func (p *plugin) finishInternal(job *core.Record, result any, jobErr error) error {
	now := types.NowDateTime()
	args := dbx.Params{"id": job.Id, "lease": job.GetString("locked_until"), "attempt": job.GetInt("attempts"), "status": "done", "error": "", "run": job.GetString("run_at"), "now": now.String(), "result": "null"}
	if jobErr == nil {
		raw, err := json.Marshal(result)
		if err != nil {
			return err
		}
		args["result"] = string(raw)
	} else {
		args["error"] = jobErr.Error()
		args["status"] = "dead"
		if job.GetInt("attempts") < job.GetInt("max_attempts") {
			args["status"] = "pending"
			d := time.Second << uint(min(max(job.GetInt("attempts")-1, 0), 11))
			args["run"] = now.Add(d).String()
		}
	}
	_, err := p.app.DB().NewQuery(`UPDATE _nb_jobs SET status={:status}, last_error={:error}, run_at={:run}, result={:result}, locked_until='', updated={:now}
  WHERE id={:id} AND status='running' AND locked_until={:lease} AND attempts={:attempt}`).Bind(args).Execute()
	return err
}
