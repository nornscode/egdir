package tui

import (
	"math"
	"strings"
)

// Small time-series graphs for the terminal: a one-row sparkline and a
// multi-row block chart, both from a slice of samples oldest first.

var bars = []rune("▁▂▃▄▅▆▇█")

// spark renders the last width samples as one row of eighth-blocks, scaled
// to the series' maximum (or to top when it is larger than the maximum).
func spark(values []float64, width int, top float64) string {
	if width <= 0 {
		return ""
	}
	if len(values) > width {
		values = values[len(values)-width:]
	}
	maxv := top
	for _, v := range values {
		maxv = math.Max(maxv, v)
	}
	var b strings.Builder
	for i := 0; i < width-len(values); i++ {
		b.WriteRune(' ')
	}
	for _, v := range values {
		if maxv <= 0 {
			b.WriteRune(bars[0])
			continue
		}
		idx := int(math.Round(v / maxv * float64(len(bars)-1)))
		b.WriteRune(bars[max(0, min(len(bars)-1, idx))])
	}
	return b.String()
}

// bar is a horizontal gauge of frac (0..1) in width cells.
func bar(frac float64, width int) string {
	if width <= 0 {
		return ""
	}
	n := int(math.Round(math.Max(0, math.Min(1, frac)) * float64(width)))
	return strings.Repeat("▓", n) + strings.Repeat("░", width-n)
}

// chart renders the last width samples as height rows of block characters,
// like a column chart, scaled to the series' maximum (or to top). The
// first returned row is the top of the chart.
func chart(values []float64, width, height int, top float64) []string {
	if width <= 0 || height <= 0 {
		return nil
	}
	if len(values) > width {
		values = values[len(values)-width:]
	}
	maxv := top
	for _, v := range values {
		maxv = math.Max(maxv, v)
	}
	rows := make([]string, height)
	for r := 0; r < height; r++ {
		var b strings.Builder
		for i := 0; i < width-len(values); i++ {
			b.WriteRune(' ')
		}
		for _, v := range values {
			// Height of this column in eighths of a row, measured from the bottom.
			total := 0.0
			if maxv > 0 {
				total = v / maxv * float64(height) * 8
			}
			rowBottom := float64(height-1-r) * 8
			fill := total - rowBottom
			switch {
			case fill >= 8:
				b.WriteRune(bars[len(bars)-1])
			case fill <= 0:
				b.WriteRune(' ')
			default:
				b.WriteRune(bars[max(0, min(len(bars)-1, int(fill)-1))])
			}
		}
		rows[r] = b.String()
	}
	return rows
}
