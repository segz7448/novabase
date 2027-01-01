package causal

import (
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"reflect"
	"testing"
)

func assign(t *testing.T, f Field, who uint8, value string) Field {
	t.Helper()
	out, err := f.Assign(who, json.RawMessage([]byte(value)))
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func merged(t *testing.T, a, b Field) Field {
	t.Helper()
	out, err := Join(a, b)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func same(t *testing.T, a, b Field) {
	t.Helper()
	if !reflect.DeepEqual(a, b) {
		t.Fatalf("field replicas disagree: %#v / %#v", a, b)
	}
}

func TestConcurrentEditsAndStaleReplay(t *testing.T) {
	base := assign(t, Field{}, 0, `"initial"`)
	a := assign(t, base, 0, `"phone"`)
	b := assign(t, base, 1, `"server"`)
	ab := merged(t, a, b)
	if ab.Live[0] == nil || ab.Live[1] == nil {
		t.Fatal("concurrent edit lost")
	}
	same(t, ab, merged(t, b, a))
	resolved, err := ab.Assign(1, nil)
	if err != nil {
		t.Fatal(err)
	}
	same(t, resolved, merged(t, resolved, a))
	same(t, resolved, merged(t, b, resolved))
	if resolved.Live[1].Value != nil || resolved.Live[0] != nil {
		t.Fatal("resolution was not retained")
	}
	if _, err := Join(a, assign(t, base, 0, `"fork"`)); err == nil {
		t.Fatal("replica fork accepted")
	}
}

func TestPartitionReorderDuplicateAndConverge(t *testing.T) {
	rng := rand.New(rand.NewPCG(88, 57))
	for range 50 {
		var nodes [2]Field
		var history []Field
		for range 150 {
			i := uint8(rng.IntN(2))
			if len(history) == 0 || rng.IntN(4) > 0 {
				values := []string{`0`, `null`, `"alternate"`, `42`}
				nodes[i] = assign(t, nodes[i], i, values[rng.IntN(len(values))])
				history = append(history, nodes[i])
			} else {
				nodes[i] = merged(t, nodes[i], history[rng.IntN(len(history))])
			}
		}
		both := merged(t, nodes[0], nodes[1])
		same(t, both, merged(t, nodes[1], nodes[0]))
		rng.Shuffle(len(history), func(i, j int) { history[i], history[j] = history[j], history[i] })
		var replay Field
		for _, h := range history {
			replay = merged(t, merged(t, replay, h), h)
		}
		same(t, both, replay)
	}
}

func TestEightSlotsKeepAllConcurrentEdits(t *testing.T) {
	const pairWire = `{"seen":[1,0],"live":[{"replica":0,"counter":1,"value":"base"},null]}`
	base := assign(t, Field{}, 0, `"base"`)
	b, err := json.Marshal(base)
	if err != nil || string(b) != pairWire {
		t.Fatalf("v1 encoding changed: %s | %v", b, err)
	}
	var joined Field
	var history []Field
	for i := uint8(0); i < MaxReplicas; i++ {
		history = append(history, assign(t, base, i, fmt.Sprintf(`"edit-%d"`, i)))
		joined = merged(t, joined, history[i])
	}
	for i, e := range joined.Live {
		if e == nil || string(e.Value) != fmt.Sprintf(`"edit-%d"`, i) {
			t.Fatalf("lost slot %d", i)
		}
	}
	if joined.Within(2) || !joined.Within(MaxReplicas) {
		t.Fatal("wrong slot membership")
	}
	b, err = json.Marshal(joined)
	if err != nil {
		t.Fatal(err)
	}
	var decoded Field
	if err := json.Unmarshal(b, &decoded); err != nil {
		t.Fatal(err)
	}
	same(t, joined, decoded)
	resolved := assign(t, joined, 7, `"resolved"`)
	for i := len(history) - 1; i >= 0; i-- {
		same(t, resolved, merged(t, resolved, history[i]))
	}
}
