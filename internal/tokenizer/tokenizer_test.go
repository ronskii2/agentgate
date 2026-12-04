package tokenizer

import "testing"

func TestCountKnownValues(t *testing.T) {
	if err := Init(); err != nil {
		t.Fatalf("offline vocabulary must load without network: %v", err)
	}
	// Reference values for o200k_base.
	for s, want := range map[string]int{
		"hello world": 2,
		"":            0,
	} {
		if got := Count(s); got != want {
			t.Errorf("Count(%q) = %d, want %d", s, got, want)
		}
	}
	if n := Count("The quick brown fox jumps over the lazy dog."); n < 8 || n > 12 {
		t.Errorf("unexpected count %d", n)
	}
}

func TestHeader(t *testing.T) {
	if got := Header(42); got != `42; tokenizer="o200k_base"` {
		t.Fatalf("header %q", got)
	}
}
