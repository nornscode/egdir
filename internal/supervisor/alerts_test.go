package supervisor

import "testing"

func TestFindAlert(t *testing.T) {
	lines := []string{"INFO started", "GET / 200", "Traceback (most recent call last):", "  File \"app.py\", line 3", "KeyError: 'x'", "INFO still up", ""}
	line, ctx, found := findAlert(lines)
	if !found || line != "Traceback (most recent call last):" || len(ctx) != 6 || ctx[0] != "INFO started" {
		t.Fatalf("%q %v %v", line, ctx, found)
	}
	if _, _, found := findAlert([]string{"INFO ok", "0 errors, 0 warnings", "error handling improved"}); found {
		t.Fatal("ordinary lines must not alert")
	}
	for _, l := range []string{"panic: runtime error: index out of range", "[error] connection lost", "Error: listen EADDRINUSE", "ERROR: relation does not exist", "** (RuntimeError) boom"} {
		if _, _, found := findAlert([]string{l}); !found {
			t.Errorf("%q should alert", l)
		}
	}
}
