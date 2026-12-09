package hybrid

import "testing"

func TestFuse(t *testing.T) {
	ids, sc := Fuse([][]string{{"a", "b", "c"}, {"c", "b", "d"}}, []float64{1, 1}, 60)
	// b: 1/62+1/62, c: 1/63+1/61, a: 1/61, d: 1/63
	if ids[0] != "c" || ids[1] != "b" || ids[2] != "a" || ids[3] != "d" {
		t.Fatalf("order %v %v", ids, sc)
	}
	ids, _ = Fuse([][]string{{"a"}, {"b"}}, []float64{1, 3}, 60)
	if ids[0] != "b" {
		t.Fatalf("weights ignored: %v", ids)
	}
}
