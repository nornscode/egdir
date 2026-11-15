package tui

import (
	"strings"
	"testing"
)

// By state the list is threads only: a card for the working thread, no
// windows, and settled folded behind its count until it is opened.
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
	want := "group:working thread:box/th1 detail:main group:settled"
	if strings.Join(keys, " ") != want {
		t.Fatalf("rows\n got %s\nwant %s", strings.Join(keys, " "), want)
	}
	m.cursor = len(m.rows) - 1
	press(m, "enter")
	if n := len(m.rows); m.rows[n-1].wsID != "ws1" {
		t.Fatalf("settled did not open: %+v", m.rows[n-1])
	}
	press(m, "L")
	if m.rows[0].group != "" {
		t.Fatal("L goes back to the list by place")
	}
}
