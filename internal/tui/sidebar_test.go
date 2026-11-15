package tui

import (
	"strings"
	"testing"
)

// By state, the waiting agent comes first, the working thread is a card
// with its windows in the context card, and settled is folded behind
// its count until it is opened.
func TestSidebarByState(t *testing.T) {
	m := mixedModel()
	press(m, "L")
	var keys []string
	for _, r := range m.rows {
		k := rowKey(r)
		if r.detail != "" {
			k = "detail:" + r.detail
		}
		keys = append(keys, k)
	}
	want := "group:needs you agent:a4 group:working thread:box/th1 detail:main group:settled"
	if strings.Join(keys, " ") != want {
		t.Fatalf("rows\n got %s\nwant %s", strings.Join(keys, " "), want)
	}
	for i, r := range m.rows {
		if r.thread != nil {
			m.cursor = i
		}
	}
	out := strings.Join(view(m), "\n")
	if !strings.Contains(out, "fix-login · box") || !strings.Contains(out, "fix-login-sh") {
		t.Fatalf("no context card for the selected thread:\n%s", out)
	}
	m.cursor = len(m.rows) - 1
	press(m, "enter")
	if n := len(m.rows); m.rows[n-1].agent == nil && m.rows[n-1].wsID == "" {
		t.Fatalf("settled did not open: %+v", m.rows[n-1])
	}
	press(m, "L")
	if m.rows[0].group != "" {
		t.Fatal("L goes back to the list by place")
	}
}
