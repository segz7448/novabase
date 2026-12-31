package subscriptions_test

import (
	"sync"
	"testing"
	"time"

	"github.com/segz7448/novabase/tools/subscriptions"
)

func TestDiscardWithBlockedSenders(t *testing.T) {
	t.Parallel()

	for range 50 {
		c := subscriptions.NewDefaultClient()
		msg := subscriptions.Message{Name: "m"}

		var wg sync.WaitGroup
		wg.Go(func() { c.Send(msg) })
		wg.Go(func() { subscriptions.SendTimeout(c, msg, time.Minute) })
		wg.Go(func() { subscriptions.TrySend(c, msg) })
		wg.Go(c.Discard)
		wg.Wait()

		if _, ok := <-c.Channel(); ok {
			t.Fatal("expected closed channel")
		}
	}
}
