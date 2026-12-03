// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Aren Patel

package web

import (
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Charts are SVG drawn by the templates from the geometry computed here.
// Colors come from CSS classes, so dark and light mode each get their own
// validated palette, and the pages work without JavaScript: hovering a
// mark shows its <title>.

// fmtCompact formats a count like 1,284, 12.9K or 4.2M.
func fmtCompact(v float64) string {
	a := math.Abs(v)
	switch {
	case a < 10_000:
		return fmtInt(int64(math.Round(v)))
	case a < 1e6:
		return trim(v/1e3) + "K"
	case a < 1e9:
		return trim(v/1e6) + "M"
	case a < 1e12:
		return trim(v/1e9) + "B"
	}
	return trim(v/1e12) + "T"
}

func trim(v float64) string {
	if math.Abs(v) >= 100 {
		return strconv.FormatFloat(math.Round(v), 'f', 0, 64)
	}
	return strings.TrimSuffix(strconv.FormatFloat(v, 'f', 1, 64), ".0")
}

// fmtInt formats n with thousands separators.
func fmtInt(n int64) string {
	s := strconv.FormatInt(n, 10)
	neg := strings.HasPrefix(s, "-")
	s = strings.TrimPrefix(s, "-")
	var b strings.Builder
	for i, r := range s {
		if i > 0 && (len(s)-i)%3 == 0 {
			b.WriteByte(',')
		}
		b.WriteRune(r)
	}
	if neg {
		return "-" + b.String()
	}
	return b.String()
}

// fmtCost formats dollars: $0.42, $12.34, $1,284, $12.9K.
func fmtCost(v float64) string {
	switch {
	case v < 100:
		return "$" + strconv.FormatFloat(v, 'f', 2, 64)
	case v < 10_000:
		return "$" + fmtInt(int64(math.Round(v)))
	}
	return "$" + fmtCompact(v)
}

// fmtValue formats a value without its unit: token counts in racks.
func fmtValue(m metric, v float64) string {
	if m.cost {
		return fmtCost(v)
	}
	return fmtRacks(v)
}

// fmtRacks formats a token count in racks (millions): 0.0021, 0.42, 48.2,
// 1,284 or 12.9K.
func fmtRacks(tokens float64) string {
	r := tokens / rack
	a := math.Abs(r)
	switch {
	case a == 0:
		return "0"
	case a < 1:
		// Two significant digits.
		s := strconv.FormatFloat(r, 'f', int(math.Ceil(-math.Log10(a)))+1, 64)
		s = strings.TrimRight(s, "0")
		return strings.TrimSuffix(s, ".")
	case a < 100:
		return trim(r)
	}
	return fmtCompact(r)
}

// niceTicks returns about n round tick values from 0 to at least max.
func niceTicks(maxV float64, n int) []float64 {
	if maxV <= 0 {
		return []float64{0, 1}
	}
	raw := maxV / float64(n)
	mag := math.Pow(10, math.Floor(math.Log10(raw)))
	step := mag
	for _, m := range []float64{1, 2, 2.5, 5, 10} {
		if m*mag >= raw {
			step = m * mag
			break
		}
	}
	var out []float64
	for v := 0.0; ; v += step {
		out = append(out, v)
		if v >= maxV {
			return out
		}
	}
}

// Plot area shared by column and line charts. Charts are drawn at the
// width of the panel they sit in, so text keeps its size; on narrower
// screens they shrink.
const (
	wideChart   = 1080
	narrowChart = 500
	chartH      = 220
	padLeft     = 52
	padRight    = 12
	padTop      = 12
	padBottom   = 24
	plotBottom  = chartH - padBottom
)

type gridLine struct {
	Y     float64
	Label string
}

type axisLabel struct {
	X      float64
	Label  string
	Anchor string // start, middle or end
}

// column is one bar of a column chart, drawn as a path with a rounded top.
type column struct {
	Path  string
	Title string
}

type columnChart struct {
	W, H, Left, Right, Bottom float64
	Grid                      []gridLine
	Columns                   []column
	XLabels                   []axisLabel
	Empty                     bool
}

// roundedColumn draws a column from the baseline up to y with a 4px
// rounded top and a square base.
func roundedColumn(x, y, w, base float64) string {
	r := min(4, w/2, base-y)
	if base-y < 0.5 {
		return ""
	}
	return fmt.Sprintf("M%.1f %.1fV%.1fQ%.1f %.1f %.1f %.1fH%.1fQ%.1f %.1f %.1f %.1fV%.1fZ",
		x, base, y+r, x, y, x+r, y, x+w-r, x+w, y, x+w, y+r, base)
}

// newColumnChart lays out values as columns. titles and labels index like
// values; empty labels are skipped.
func newColumnChart(m metric, values []float64, titles, labels []string, width float64) columnChart {
	plotRight := width - padRight
	c := columnChart{W: width, H: chartH, Left: padLeft, Right: plotRight, Bottom: plotBottom}
	top := slices.Max(append([]float64{0}, values...))
	c.Empty = top == 0
	ticks := niceTicks(top, 4)
	scale := ticks[len(ticks)-1]
	y := func(v float64) float64 { return plotBottom - v/scale*(plotBottom-padTop) }
	for _, t := range ticks {
		c.Grid = append(c.Grid, gridLine{Y: y(t), Label: fmtValue(m, t)})
	}
	slot := float64(plotRight-padLeft) / float64(len(values))
	w := min(24, slot-2) // 2px surface gap between touching columns
	for i, v := range values {
		x := padLeft + float64(i)*slot + (slot-w)/2
		if p := roundedColumn(x, y(v), w, plotBottom); p != "" {
			c.Columns = append(c.Columns, column{Path: p, Title: titles[i]})
		}
		if labels[i] != "" {
			c.XLabels = append(c.XLabels, axisLabel{X: x + w/2, Label: labels[i], Anchor: "middle"})
		}
	}
	return c
}

// series is one line of a line chart.
type series struct {
	Name   string
	Class  string // s0 … s7
	Points string
	EndX   float64
	EndY   float64
	Total  string
	Dots   []dot
}

type dot struct {
	X, Y  float64
	Title string
}

type lineChart struct {
	W, H, Left, Right, Bottom float64
	Grid                      []gridLine
	Series                    []series
	XLabels                   []axisLabel
}

func newLineChart(m metric, names []string, values [][]float64, titles []string, labels []string, width float64) lineChart {
	c := lineChart{W: width, H: chartH, Left: padLeft, Right: width - padRight - 8, Bottom: plotBottom}
	var top float64
	for _, vs := range values {
		top = max(top, slices.Max(append([]float64{0}, vs...)))
	}
	ticks := niceTicks(top, 4)
	scale := ticks[len(ticks)-1]
	y := func(v float64) float64 { return plotBottom - v/scale*(plotBottom-padTop) }
	for _, t := range ticks {
		c.Grid = append(c.Grid, gridLine{Y: y(t), Label: fmtValue(m, t)})
	}
	n := 0
	if len(values) > 0 {
		n = len(values[0])
	}
	x := func(i int) float64 {
		if n < 2 {
			return padLeft
		}
		return padLeft + float64(i)*(c.Right-padLeft)/float64(n-1)
	}
	for si, vs := range values {
		s := series{Name: names[si], Class: fmt.Sprintf("s%d", si%8)}
		var pts []string
		var total float64
		for i, v := range vs {
			pts = append(pts, fmt.Sprintf("%.1f,%.1f", x(i), y(v)))
			s.Dots = append(s.Dots, dot{X: x(i), Y: y(v), Title: names[si] + " · " + titles[i] + ": " + fmtValue(m, v)})
			total += v
		}
		s.Points = strings.Join(pts, " ")
		if n > 0 {
			s.EndX, s.EndY = x(n-1), y(vs[n-1])
		}
		s.Total = m.Amount(total)
		c.Series = append(c.Series, s)
	}
	for i, l := range labels {
		if l != "" {
			anchor := "middle"
			switch i {
			case 0:
				anchor = "start"
			case n - 1:
				anchor = "end"
			}
			c.XLabels = append(c.XLabels, axisLabel{X: x(i), Label: l, Anchor: anchor})
		}
	}
	return c
}

// sparkline is a small line of a series, scaled to its own maximum.
type sparkline struct {
	Points     string
	Area       string
	EndX, EndY float64
}

func newSparkline(values []float64) sparkline {
	const w, h, pad = 120.0, 28.0, 3.0
	top := slices.Max(append([]float64{0}, values...))
	var pts []string
	var s sparkline
	for i, v := range values {
		x := pad + float64(i)*(w-2*pad)/float64(max(1, len(values)-1))
		y := h - pad
		if top > 0 {
			y = h - pad - v/top*(h-2*pad)
		}
		pts = append(pts, fmt.Sprintf("%.1f,%.1f", x, y))
		s.EndX, s.EndY = x, y
	}
	s.Points = strings.Join(pts, " ")
	if len(pts) > 0 {
		s.Area = fmt.Sprintf("M%.1f,%.1f L%s L%.1f,%.1f Z", pad, h-pad, s.Points, s.EndX, h-pad)
	}
	return s
}

// heatmap is a year of days, one column per week.
type heatmap struct {
	W, H   float64
	Cells  []cell
	Months []axisLabel
	Days   []gridLine
}

type cell struct {
	X, Y  float64
	Level int // 0 for nothing, 1-4 by quartile of the nonzero days
	Title string
}

const heatCell, heatGap = 11.0, 2.0

// newHeatmap lays out a value per day ending with today (in loc), weeks
// starting on Monday.
func newHeatmap(m metric, days map[string]float64, today time.Time) heatmap {
	end := time.Date(today.Year(), today.Month(), today.Day(), 0, 0, 0, 0, time.UTC)
	weekday := (int(end.Weekday()) + 6) % 7 // Monday = 0
	start := end.AddDate(0, 0, -weekday-52*7)
	var nonzero []float64
	for _, v := range days {
		if v > 0 {
			nonzero = append(nonzero, v)
		}
	}
	slices.Sort(nonzero)
	q := func(f float64) float64 {
		if len(nonzero) == 0 {
			return 0
		}
		return nonzero[min(len(nonzero)-1, int(f*float64(len(nonzero))))]
	}
	cuts := []float64{q(0.25), q(0.5), q(0.75)}
	const left, top = 28.0, 16.0
	h := heatmap{W: left + 53*(heatCell+heatGap), H: top + 7*(heatCell+heatGap)}
	lastMonth := time.Month(0)
	for d, i := start, 0; !d.After(end); d, i = d.AddDate(0, 0, 1), i+1 {
		week, wd := i/7, i%7
		x := left + float64(week)*(heatCell+heatGap)
		v := days[d.Format(time.DateOnly)]
		lvl := 0
		if v > 0 {
			lvl = 1
			for _, c := range cuts {
				if v > c {
					lvl++
				}
			}
		}
		h.Cells = append(h.Cells, cell{X: x, Y: top + float64(wd)*(heatCell+heatGap), Level: lvl,
			Title: d.Format("Mon 2 Jan 2006") + ": " + fmtValue(m, v) + " " + m.Unit()})
		if wd == 0 && d.Month() != lastMonth && d.Day() <= 7 {
			h.Months = append(h.Months, axisLabel{X: x, Label: d.Format("Jan")})
			lastMonth = d.Month()
		}
	}
	for i, name := range []string{"Mon", "", "Wed", "", "Fri", "", ""} {
		if name != "" {
			h.Days = append(h.Days, gridLine{Y: top + float64(i)*(heatCell+heatGap) + heatCell - 2, Label: name})
		}
	}
	return h
}
