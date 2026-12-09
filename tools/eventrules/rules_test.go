package eventrules

import "testing"

func TestMatch(t *testing.T) {
	ev := `{"event":"update","collection":"orders","record":{"status":"paid","amount":250,"title":"urgent: refund","owner":"ann","tags":["a","b"],"items":[{"sku":"x1","qty":2},{"sku":"y2","qty":9}],"note":null}}`
	cases := []struct {
		p    string
		want bool
	}{
		{`{"record":{"status":["paid","shipped"]}}`, true},
		{`{"record":{"status":["open"]}}`, false},
		{`{"event":["create"]}`, false},
		{`{"record":{"amount":[{"numeric":[">",100,"<=",250]}]}}`, true},
		{`{"record":{"amount":[{"numeric":[">",250]}]}}`, false},
		{`{"record":{"title":[{"prefix":"urgent"}]}}`, true},
		{`{"record":{"title":[{"suffix":"refund"}]}}`, true},
		{`{"record":{"title":[{"wildcard":"urg*re*nd"}]}}`, true},
		{`{"record":{"title":[{"equals-ignore-case":"URGENT: REFUND"}]}}`, true},
		{`{"record":{"owner":[{"anything-but":["bot"]}]}}`, true},
		{`{"record":{"owner":[{"anything-but":["ann"]}]}}`, false},
		{`{"record":{"note":[{"exists":false}]}}`, true},
		{`{"record":{"missing":[{"exists":false}]}}`, true},
		{`{"record":{"missing":["x"]}}`, false},
		{`{"record":{"status":[{"exists":true}]}}`, true},
		{`{"record":{"tags":["b"]}}`, true},
		{`{"record":{"tags":["z"]}}`, false},
		{`{"record":{"items":{"sku":["y2"],"qty":[{"numeric":[">",5]}]}}}`, true},
		{`{"record":{"items":{"sku":["x1"],"qty":[{"numeric":[">",5]}]}}}`, false},
		{`{"$or":[{"event":["create"]},{"record":{"owner":["ann"]}}]}`, true},
		{`{"$or":[{"event":["create"]},{"record":{"owner":["bob"]}}]}`, false},
		{`{"record":{"nested":{"deep":[{"exists":false}]}}}`, true},
	}
	for _, c := range cases {
		if got := MatchJSON([]byte(c.p), []byte(ev)); got != c.want {
			t.Errorf("%s: got %v want %v", c.p, got, c.want)
		}
	}
}

func TestValidate(t *testing.T) {
	bad := []string{`[]`, `{"a":"x"}`, `{"a":[]}`, `{"a":[{"nope":1}]}`, `{"a":[{"numeric":["~",1]}]}`, `{"a":[{"prefix":1}]}`, `{"$or":[]}`, `{"a":[{"prefix":"x","suffix":"y"}]}`, `not json`}
	for _, b := range bad {
		if Validate([]byte(b)) == nil {
			t.Errorf("expected error for %s", b)
		}
	}
	if err := Validate([]byte(`{"record":{"a":[{"numeric":[">",1]}]},"$or":[{"event":["x"]}]}`)); err != nil {
		t.Errorf("valid pattern rejected: %v", err)
	}
}
