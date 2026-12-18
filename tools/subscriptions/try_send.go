package subscriptions

// TrySend hands a catch-up-capable notification to a ready reader without
// blocking the caller. It returns false for a slow or disconnected reader.
func TrySend(client Client, message Message) (sent bool) {
	if c, ok := client.(*DefaultClient); ok {
		c.mu.RLock()
		defer c.mu.RUnlock()
		if c.isDiscarded {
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
