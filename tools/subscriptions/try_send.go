package subscriptions

import "time"

// TrySend hands a catch-up-capable notification to a ready reader without
// blocking the caller. It returns false for a slow or disconnected reader.
func TrySend(client Client, message Message) (sent bool) {
	if c, ok := client.(*DefaultClient); ok {
		c.sendMu.RLock()
		defer c.sendMu.RUnlock()
		if c.IsDiscarded() {
			return false
		}
		select {
		case c.channel <- message:
			return true
		default:
			return false
		}
	}

	if client.IsDiscarded() {
		return false
	}
	// Discard can close the channel between the check and the send.
	defer func() {
		if recover() != nil {
			sent = false
		}
	}()
	select {
	case client.Channel() <- message:
		return true
	default:
		return false
	}
}

// SendTimeout is like [Client.Send] but gives up after the specified wait.
// It returns false if the message wasn't handed to the client.
func SendTimeout(client Client, message Message, wait time.Duration) (sent bool) {
	timer := time.NewTimer(wait)
	defer timer.Stop()

	if c, ok := client.(*DefaultClient); ok {
		c.sendMu.RLock()
		defer c.sendMu.RUnlock()
		if c.IsDiscarded() {
			return false
		}
		select {
		case c.channel <- message:
			return true
		case <-c.done:
			return false
		case <-timer.C:
			return false
		}
	}

	// Discard can close the channel of other implementations mid-send.
	defer func() {
		if recover() != nil {
			sent = false
		}
	}()
	select {
	case client.Channel() <- message:
		return true
	case <-timer.C:
		return false
	}
}
