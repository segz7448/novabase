package core

import (
	"errors"
	"net"
	"sync"
	"time"

	"github.com/segz7448/novabase/tools/mailer"
)

const asyncMailStoreKey = "@novaAuthMailQueue"

type MailAsyncConfig struct {
	QueueSize int `form:"queueSize" json:"queueSize"`
	// Retries is the number of retries after the first attempt. nil defaults to two.
	Retries *int `form:"retries" json:"retries"`
}

func (c MailAsyncConfig) Validate() error {
	if c.QueueSize < 0 || c.QueueSize > 512 {
		return errors.New("queueSize must be 0 to 512")
	}
	if c.Retries != nil && (*c.Retries < 0 || *c.Retries > 4) {
		return errors.New("retries must be 0 to 4")
	}
	return nil
}
func (s *Settings) mailAsyncLimits() (size, retries int) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	size = s.MailAsync.QueueSize
	if size <= 0 || size > 512 {
		size = 64
	}
	retries = 2
	if s.MailAsync.Retries != nil && *s.MailAsync.Retries >= 0 && *s.MailAsync.Retries <= 4 {
		retries = *s.MailAsync.Retries
	}
	return
}

type AuthMailKind uint8

const (
	AuthAlertMail AuthMailKind = iota
	VerificationMail
	PasswordResetMail
)

func (k AuthMailKind) String() string {
	switch k {
	case AuthAlertMail:
		return "auth_alert"
	case VerificationMail:
		return "verification"
	case PasswordResetMail:
		return "password_reset"
	default:
		return "other"
	}
}

type authMailTask struct {
	kind    AuthMailKind
	retries int
	queued  time.Time
	send    func(App) error
}
type authMailQueue struct {
	mu      sync.Mutex
	tasks   []authMailTask
	running bool
	stopped bool
	stop    chan struct{}
	done    chan struct{}
}

// QueueAuthMail enqueues work without waiting on DNS, SMTP, or the mail hooks.
// Transactional callers enqueue only once the outer transaction commits.
func QueueAuthMail(app App, kind AuthMailKind, send func(App) error) {
	QueueAuthMailAfterCommit(app, kind, func(App) bool { return true }, send)
}

// QueueAuthMailAfterCommit runs admit on the root app before enqueueing.
func QueueAuthMailAfterCommit(app App, kind AuthMailKind, admit func(App) bool, send func(App) error) {
	if tx := app.TxInfo(); tx != nil {
		tx.OnComplete(func(err error) error {
			if err == nil {
				QueueAuthMailAfterCommit(tx.parent, kind, admit, send)
			}
			return nil
		})
		return
	}
	if !admit(app) {
		return
	}
	size, retries := app.Settings().mailAsyncLimits()
	q := app.Store().GetOrSet(asyncMailStoreKey, func() any { return &authMailQueue{stop: make(chan struct{})} }).(*authMailQueue)
	q.mu.Lock()
	if q.stopped {
		q.mu.Unlock()
		return
	}
	if len(q.tasks) >= size {
		q.mu.Unlock()
		app.Logger().Warn("auth_mail_dropped", "kind", kind.String(), "reason", "queue_full")
		return
	}
	q.tasks = append(q.tasks, authMailTask{kind, retries, time.Now(), send})
	start := !q.running
	if start {
		q.running = true
		q.done = make(chan struct{})
	}
	q.mu.Unlock()
	if start {
		go q.run(app)
	}
}

func (q *authMailQueue) run(app App) {
	for {
		q.mu.Lock()
		if len(q.tasks) == 0 {
			q.tasks = nil
			q.running = false
			close(q.done)
			q.mu.Unlock()
			return
		}
		task := q.tasks[0]
		q.tasks[0] = authMailTask{}
		q.tasks = q.tasks[1:]
		q.mu.Unlock()
		for attempt := 0; attempt <= task.retries; attempt++ {
			if time.Since(task.queued) > 2*time.Minute {
				app.Logger().Warn("auth_mail_dropped", "kind", task.kind.String(), "reason", "queue_expired")
				break
			}
			reason, retry := safeAuthMailCall(app, task.send)
			if reason == "" {
				break
			}
			retry = retry && attempt < task.retries
			app.Logger().Warn("auth_mail_failed", "kind", task.kind.String(), "reason", reason, "attempt", attempt+1, "retry", retry)
			if !retry {
				break
			}
			timer := time.NewTimer((200 * time.Millisecond) << attempt)
			select {
			case <-timer.C:
			case <-q.stop:
				timer.Stop()
				attempt = task.retries
			}
		}
	}
}

func safeAuthMailCall(app App, send func(App) error) (reason string, retry bool) {
	defer func() {
		if recover() != nil {
			reason = "mailer_panic"
			retry = false
		}
	}()
	err := send(app)
	if err == nil {
		return "", false
	}
	var delivery *mailer.DeliveryError
	var dns *net.DNSError
	if errors.As(err, &delivery) {
		switch delivery.Kind {
		case "dns", "connect", "greeting", "tls", "tls_certificate", "auth", "sender", "recipient", "data", "data_unknown", "message", "message_too_large":
			return delivery.Kind, delivery.Temporary
		}
	}
	if errors.As(err, &dns) {
		return "dns", !dns.IsNotFound
	}
	return "mail_error", false
}

// stopAuthMail drains no new work and waits only for the current attempt. A
// normal SMTP attempt has a 15-second deadline, but a user hook can hang.
func stopAuthMail(app App) {
	value, ok := app.Store().GetOk(asyncMailStoreKey)
	if !ok {
		return
	}
	q := value.(*authMailQueue)
	q.mu.Lock()
	if !q.stopped {
		q.stopped = true
		clear(q.tasks)
		q.tasks = nil
		close(q.stop)
	}
	running, done := q.running, q.done
	q.mu.Unlock()
	if running {
		select {
		case <-done:
		case <-time.After(16 * time.Second):
			app.Logger().Warn("auth_mail_shutdown_timeout")
		}
	}
}
