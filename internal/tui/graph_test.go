package tui

import "testing"

func TestSparkAndChart(t *testing.T) {
	s := spark([]float64{0, 1, 2, 4}, 6, 0)
	if len([]rune(s)) != 6 || []rune(s)[2] != '▁' || []rune(s)[5] != '█' {
		t.Fatalf("spark %q", s)
	}
	rows := chart([]float64{0, 4, 2}, 3, 2, 0)
	if len(rows) != 2 || []rune(rows[1])[1] != '█' || []rune(rows[0])[1] != '█' || []rune(rows[0])[2] != ' ' || []rune(rows[1])[2] != '█' {
		t.Fatalf("chart %q", rows)
	}
	if spark(nil, 4, 0) != "    " {
		t.Fatal("empty spark pads")
	}
}
