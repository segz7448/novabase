package calls

import (
	"strings"
	"testing"
)

func TestCallsIceRestartAllowsNewCredentialsButNotMediaOrIdentityChanges(t *testing.T) {
	const original = "v=0\r\no=- 14 1 IN IP4 0.0.0.0\r\ns=-\r\nt=0 0\r\nm=audio 9 UDP/TLS/RTP/SAVPF 111\r\nc=IN IP4 0.0.0.0\r\na=mid:0\r\na=sendonly\r\na=rtcp-mux\r\na=rtpmap:111 opus/48000/2\r\na=ice-ufrag:old\r\na=ice-pwd:originalSecret\r\na=fingerprint:sha-256 01:02\r\na=extmap:2 urn:example:extension\r\n"
	fresh := strings.NewReplacer("ice-ufrag:old", "ice-ufrag:new", "ice-pwd:originalSecret", "ice-pwd:freshSecret", "14 1 IN", "14 2 IN").Replace(original)
	if !freshRestart(original, fresh) || !freshRestart(original, strings.ReplaceAll(fresh, "a=extmap:2 urn:example:extension\r\n", "")) {
		t.Fatal("expected restart with new credentials and equivalent negotiated media")
	}
	for _, bad := range []string{original, strings.ReplaceAll(fresh, "freshSecret", "originalSecret"), strings.ReplaceAll(fresh, "01:02", "03:04"), strings.ReplaceAll(fresh, "audio 9", "video 9"), strings.ReplaceAll(fresh, "urn:example:extension", "urn:example:new-ext"), strings.ReplaceAll(fresh, "sendonly", "sendrecv")} {
		if freshRestart(original, bad) {
			t.Fatal("restart accepted structural or identity change")
		}
	}
}
