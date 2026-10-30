package supervisor

import "testing"

func TestNonBlankIgnoresEscapes(t *testing.T) {
	lines := []string{"\x1b[38;5;174m\x1b[0m   ", "", "\x1b[1mhello\x1b[0m", "   x"}
	if n := nonBlank(lines); n != 2 {
		t.Fatalf("nonBlank = %d, want 2", n)
	}
}
