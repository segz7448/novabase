package functions

import "testing"

func TestSealOpen(t *testing.T) {
	k := make([]byte, 32)
	enc, err := seal(k, "A", "hunter2")
	if err != nil {
		t.Fatal(err)
	}
	if got, err := open(k, "A", enc); err != nil || got != "hunter2" {
		t.Fatalf("roundtrip: %q %v", got, err)
	}
	if _, err := open(k, "B", enc); err == nil {
		t.Error("ciphertext accepted under another name")
	}
	k2 := make([]byte, 32)
	k2[0] = 1
	if _, err := open(k2, "A", enc); err == nil {
		t.Error("wrong key accepted")
	}
}
