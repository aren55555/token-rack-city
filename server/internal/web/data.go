// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Aren Patel

package web

import (
	"cmp"
	"net/url"
	"slices"
	"time"

	trcv1 "github.com/aren55555/token-rack-city/protocol/gen/go/trc/v1"
	"github.com/aren55555/token-rack-city/server/internal/pricing"
	"github.com/aren55555/token-rack-city/server/internal/store"
)

// metric is what a view ranks or plots.
type metric struct {
	Key, Label string
	types      []trcv1.TokenType
	cost       bool
}

var metrics = []metric{
	{Key: "output", Label: "Output", types: []trcv1.TokenType{trcv1.TokenType_OUTPUT}},
	{Key: "input", Label: "Input", types: []trcv1.TokenType{trcv1.TokenType_INPUT}},
	{Key: "cache_read", Label: "Cache read", types: []trcv1.TokenType{trcv1.TokenType_CACHE_READ}},
	{Key: "cache_write", Label: "Cache write", types: []trcv1.TokenType{trcv1.TokenType_CACHE_WRITE}},
	{Key: "reasoning", Label: "Reasoning", types: []trcv1.TokenType{trcv1.TokenType_REASONING}},
	// Reasoning is part of output, so it isn't added again.
	{Key: "tokens", Label: "All tokens", types: []trcv1.TokenType{trcv1.TokenType_INPUT, trcv1.TokenType_OUTPUT, trcv1.TokenType_CACHE_READ, trcv1.TokenType_CACHE_WRITE}},
	{Key: "cost", Label: "API cost", cost: true},
}

func metricByKey(k string) metric {
	for _, m := range metrics {
		if m.Key == k {
			return m
		}
	}
	return metrics[0]
}

// Token counts are shown in racks: 1 rack is a million tokens.
const rack = 1e6

// Unit describes the metric's values in a sentence, e.g. "racks of output
// tokens".
func (m metric) Unit() string {
	switch m.Key {
	case "cost":
		return "estimated API cost"
	case "tokens":
		return "racks of tokens"
	}
	return "racks of " + lower(m.Label) + " tokens"
}

// Heading labels a column or chart of the metric, with its unit.
func (m metric) Heading() string {
	if m.cost {
		return m.Label
	}
	return m.Label + " (racks)"
}

// Amount formats a value with its unit, e.g. "48.2 racks" or "$611".
func (m metric) Amount(v float64) string {
	if m.cost {
		return fmtCost(v)
	}
	if s := fmtRacks(v); s != "1" {
		return s + " racks"
	}
	return "1 rack"
}

func lower(s string) string {
	b := []byte(s)
	if len(b) > 0 && b[0] >= 'A' && b[0] <= 'Z' {
		b[0] += 'a' - 'A'
	}
	return string(b)
}

// period is a rolling time window, split into buckets for charts.
type period struct {
	Key, Label string
	d          time.Duration
	buckets    int
}

var periods = []period{
	{"24h", "24h", 24 * time.Hour, 24},
	{"7d", "7d", 7 * 24 * time.Hour, 28},
	{"30d", "30d", 30 * 24 * time.Hour, 30},
	{"90d", "90d", 90 * 24 * time.Hour, 45},
	{"1y", "1y", 364 * 24 * time.Hour, 52},
}

func periodByKey(k, def string) period {
	for _, p := range periods {
		if p.Key == k {
			return p
		}
	}
	return periodByKey(def, "7d")
}

// Long names the period in a sentence, e.g. "the last 7 days".
func (p period) Long() string {
	switch p.Key {
	case "24h":
		return "the last 24 hours"
	case "1y":
		return "the last year"
	}
	return "the last " + p.Key[:len(p.Key)-1] + " days"
}

// window is a period ending now.
type window struct {
	period
	from, to time.Time
	step     time.Duration
}

func newWindow(p period, now time.Time) window {
	to := now.Truncate(time.Hour).Add(time.Hour) // include the current hour
	return window{period: p, from: to.Add(-p.d), to: to, step: p.d / time.Duration(p.buckets)}
}

// bucket returns t's bucket, or -1 outside the window.
func (w window) bucket(t time.Time) int {
	if t.Before(w.from) || !t.Before(w.to) {
		return -1
	}
	return min(int(t.Sub(w.from)/w.step), w.buckets-1)
}

// valuer turns stored points into a metric's values, pricing them if the
// metric is cost.
type valuer struct {
	m        metric
	prices   *pricing.Catalog
	cache    map[string]priceEntry
	unpriced map[string]bool
}

type priceEntry struct {
	p  pricing.Price
	ok bool
}

func newValuer(m metric, prices *pricing.Catalog) *valuer {
	return &valuer{m: m, prices: prices, cache: map[string]priceEntry{}, unpriced: map[string]bool{}}
}

func (v *valuer) price(model string) (pricing.Price, bool) {
	e, seen := v.cache[model]
	if !seen {
		if v.prices != nil {
			e.p, e.ok = v.prices.Lookup(model)
		}
		v.cache[model] = e
	}
	return e.p, e.ok
}

func (v *valuer) value(p store.Point) float64 {
	if v.m.cost {
		pr, ok := v.price(p.Model)
		if !ok {
			if p.Type != trcv1.TokenType_REASONING {
				v.unpriced[pricing.Family(p.Model)] = true
			}
			return 0
		}
		return pr.Cost(p.Type, p.Count)
	}
	if slices.Contains(v.m.types, p.Type) {
		return float64(p.Count)
	}
	return 0
}

// Unpriced lists the model families a cost total leaves out.
func (v *valuer) Unpriced() []string {
	var out []string
	for f := range v.unpriced {
		out = append(out, f)
	}
	slices.Sort(out)
	return out
}

// tally sums values by a string key.
type tally map[string]float64

// ranked returns the keys with nonzero values, largest first.
func (t tally) ranked() []share {
	var total float64
	for _, v := range t {
		total += v
	}
	var out []share
	for k, v := range t {
		if v > 0 {
			out = append(out, share{Name: k, Value: v, Frac: v / total})
		}
	}
	slices.SortFunc(out, func(a, b share) int {
		if c := cmp.Compare(b.Value, a.Value); c != 0 {
			return c
		}
		return cmp.Compare(a.Name, b.Name)
	})
	return out
}

// share is a part of a whole.
type share struct {
	Name  string
	Value float64
	Frac  float64 // of the total
	Bar   float64 // width, as a fraction of the largest
}

// withBars sets each share's bar relative to the largest, keeping at most
// n shares and folding the rest into "Other".
func withBars(s []share, n int) []share {
	if len(s) > n {
		other := share{Name: "Other"}
		for _, x := range s[n-1:] {
			other.Value += x.Value
			other.Frac += x.Frac
		}
		s = append(s[:n-1:n-1], other)
	}
	var top float64
	for _, x := range s {
		top = max(top, x.Value)
	}
	for i := range s {
		if top > 0 {
			s[i].Bar = s[i].Value / top
		}
	}
	return s
}

// query builds a URL query from pairs, keeping the order of repeated keys.
func query(path string, kv ...string) string {
	q := url.Values{}
	for i := 0; i+1 < len(kv); i += 2 {
		if kv[i+1] != "" {
			q.Add(kv[i], kv[i+1])
		}
	}
	if len(q) == 0 {
		return path
	}
	return path + "?" + q.Encode()
}
