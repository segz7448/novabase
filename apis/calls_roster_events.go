package apis

import (
	"encoding/json"
	"fmt"
	"net/http"
	"time"

	"github.com/segz7448/novabase/core"
)

func callRosterEvents(e *core.RequestEvent, c *callsController, room, owner string) error {
	id := e.Request.PathValue("session")
	media := c.media.Selected()
	feed, unwatch, err := media.WatchRoster(room, owner, id)
	if err != nil {
		return callError(e, err)
	}
	defer unwatch()
	e.Response.Header().Set("Content-Type", "text/event-stream")
	e.Response.Header().Set("X-Accel-Buffering", "no")
	rc := http.NewResponseController(e.Response)
	write := func(s string) error {
		_ = rc.SetWriteDeadline(time.Now().Add(3 * time.Second))
		if _, err := fmt.Fprint(e.Response, s); err != nil {
			return err
		}
		return rc.Flush()
	}
	send := func() bool {
		rows, err := media.Roster(room, owner, id)
		if err != nil {
			_ = write("data: session-gone\n\n")
			return false
		}
		b, err := json.Marshal(rows)
		if err != nil {
			return false
		}
		return write("data: "+string(b)+"\n\n") == nil
	}
	if !send() {
		return nil
	}
	// Keep under proxy/auth lifetime. The lease is renewed by a short event
	// heartbeat, not hundreds of separate HTTPS roster polling requests.
	ping := time.NewTicker(15 * time.Second)
	defer ping.Stop()
	window := time.NewTimer(55 * time.Second)
	defer window.Stop()
	for {
		select {
		case <-c.ctx.Done():
			return nil
		case <-e.Request.Context().Done():
			return nil
		case <-window.C:
			return nil
		case <-feed:
			if !send() {
				return nil
			}
		case <-ping.C:
			if !send() {
				return nil
			}
		}
	}
}
