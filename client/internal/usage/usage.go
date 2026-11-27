// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Aren Patel

// Package usage defines the tool-neutral token usage model that every source
// adapter produces and that trc reports to leaderboards.
package usage

import (
	"sort"
	"time"
)

// Tool identifiers.
const (
	ToolClaudeCode = "claude-code"
	ToolCodex      = "codex"
)

// Token types. Reasoning is a subset of Output (both Anthropic's thinking
// tokens and OpenAI's reasoning tokens are billed and reported as output), so
// it must never be added to Output when computing totals.
const (
	Input      = "input"       // uncached input
	Output     = "output"      // all output, including reasoning
	CacheRead  = "cache_read"  // input served from the prompt cache
	CacheWrite = "cache_write" // input written to the prompt cache
	Reasoning  = "reasoning"   // subset of Output
)

// TokenTypes lists the token types in display order.
var TokenTypes = []string{Input, Output, CacheRead, CacheWrite, Reasoning}

// Tokens is a set of counts for one model response, or a delta between two.
type Tokens struct {
	Input      int64 `json:"input,omitempty"`
	Output     int64 `json:"output,omitempty"`
	CacheRead  int64 `json:"cache_read,omitempty"`
	CacheWrite int64 `json:"cache_write,omitempty"`
	Reasoning  int64 `json:"reasoning,omitempty"`
}

// IsZero reports whether all counts are zero.
func (t Tokens) IsZero() bool { return t == Tokens{} }

// Sub returns t - u per field, clamping each field at zero.
func (t Tokens) Sub(u Tokens) Tokens {
	sub := func(a, b int64) int64 { return max(a-b, 0) }
	return Tokens{
		Input:      sub(t.Input, u.Input),
		Output:     sub(t.Output, u.Output),
		CacheRead:  sub(t.CacheRead, u.CacheRead),
		CacheWrite: sub(t.CacheWrite, u.CacheWrite),
		Reasoning:  sub(t.Reasoning, u.Reasoning),
	}
}

// Max returns the per-field maximum of t and u.
func (t Tokens) Max(u Tokens) Tokens {
	return Tokens{
		Input:      max(t.Input, u.Input),
		Output:     max(t.Output, u.Output),
		CacheRead:  max(t.CacheRead, u.CacheRead),
		CacheWrite: max(t.CacheWrite, u.CacheWrite),
		Reasoning:  max(t.Reasoning, u.Reasoning),
	}
}

// Get returns the count for a token type.
func (t Tokens) Get(tokenType string) int64 {
	switch tokenType {
	case Input:
		return t.Input
	case Output:
		return t.Output
	case CacheRead:
		return t.CacheRead
	case CacheWrite:
		return t.CacheWrite
	case Reasoning:
		return t.Reasoning
	}
	return 0
}

// Delta is newly observed usage, ready to be added to Totals.
type Delta struct {
	Tool   string
	Model  string // raw model ID as reported by the tool
	Time   time.Time
	Tokens Tokens
}

// Key identifies one counter: a tool, model and token type in one UTC hour.
type Key struct {
	Tool  string
	Model string
	Type  string
	Hour  int64 // Unix seconds at the start of the UTC hour
}

// HourOf returns the start of t's UTC hour in Unix seconds.
func HourOf(t time.Time) int64 { return t.UTC().Truncate(time.Hour).Unix() }

// Totals holds running totals per Key. Counters only ever grow.
type Totals map[Key]int64

// Add adds a delta to the totals.
func (tt Totals) Add(d Delta) {
	h := HourOf(d.Time)
	for _, typ := range TokenTypes {
		if n := d.Tokens.Get(typ); n > 0 {
			tt[Key{Tool: d.Tool, Model: d.Model, Type: typ, Hour: h}] += n
		}
	}
}

// Series identifies a tool/model pair.
type Series struct{ Tool, Model string }

// Sum returns per-series token counts for hours starting at or after since.
// A zero since includes everything.
func (tt Totals) Sum(since time.Time) map[Series]Tokens {
	from := int64(0)
	if !since.IsZero() {
		from = HourOf(since)
	}
	out := map[Series]Tokens{}
	for k, n := range tt {
		if k.Hour < from {
			continue
		}
		s := Series{k.Tool, k.Model}
		t := out[s]
		switch k.Type {
		case Input:
			t.Input += n
		case Output:
			t.Output += n
		case CacheRead:
			t.CacheRead += n
		case CacheWrite:
			t.CacheWrite += n
		case Reasoning:
			t.Reasoning += n
		}
		out[s] = t
	}
	return out
}

// SortedSeries returns the series in m ordered by tool, then model.
func SortedSeries[V any](m map[Series]V) []Series {
	s := make([]Series, 0, len(m))
	for k := range m {
		s = append(s, k)
	}
	sort.Slice(s, func(i, j int) bool {
		if s[i].Tool != s[j].Tool {
			return s[i].Tool < s[j].Tool
		}
		return s[i].Model < s[j].Model
	})
	return s
}
