// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Aren Patel

package web

import (
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	trcv1 "github.com/aren55555/token-rack-city/protocol/gen/go/trc/v1"
	"github.com/aren55555/token-rack-city/server/internal/store"
)

func TestFmtRacks(t *testing.T) {
	for tokens, want := range map[float64]string{
		0:              "0",
		900:            "0.0009",
		2_100:          "0.0021",
		420_000:        "0.42",
		999_000:        "1",
		1_500_000:      "1.5",
		48_240_000:     "48.2",
		1_284_000_000:  "1,284",
		12_900_000_000: "12.9K",
		-420_000:       "-0.42",
	} {
		if got := fmtRacks(tokens); got != want {
			t.Errorf("fmtRacks(%v) = %q, want %q", tokens, got, want)
		}
	}
	if got := metricByKey("output").Amount(1_500_000); got != "1.5 racks" {
		t.Errorf("Amount = %q", got)
	}
	if got := metricByKey("input").Amount(1_000_000); got != "1 rack" {
		t.Errorf("Amount of a rack = %q", got)
	}
	if got := metricByKey("cost").Amount(12.5); got != "$12.50" {
		t.Errorf("cost Amount = %q", got)
	}
}

func TestBadges(t *testing.T) {
	h := &Handler{}
	utc := time.UTC
	s := newStandings(h, utc)
	day := time.Date(2026, 12, 1, 0, 0, 0, 0, utc)
	add := func(member string, typ trcv1.TokenType, hour int, n int64) {
		s.add(store.Point{Member: member, Tool: "claude-code", Model: "unpriced-model", Type: typ, Time: day.Add(time.Duration(hour) * time.Hour), Count: n})
	}
	// ada: the most tokens. bob: the most at night, and nearly all his
	// input from the cache.
	add("ada", trcv1.TokenType_OUTPUT, 14, 5_000_000)
	add("ada", trcv1.TokenType_INPUT, 14, 3_000_000)
	add("bob", trcv1.TokenType_OUTPUT, 2, 1_000_000)
	add("bob", trcv1.TokenType_CACHE_READ, 15, 1_900_000)
	add("bob", trcv1.TokenType_INPUT, 15, 100_000)
	// cy: all cache, but under a rack of input.
	add("cy", trcv1.TokenType_CACHE_READ, 15, 500_000)

	now := day.Add(48 * time.Hour)
	got := s.badges(map[string]time.Time{"ada": now.Add(-30 * 24 * time.Hour), "cy": now.Add(-time.Hour)}, now)
	names := func(id string) []string {
		var out []string
		for _, b := range got[id] {
			out = append(out, b.Name)
		}
		slices.Sort(out)
		return out
	}
	for id, want := range map[string][]string{
		"ada": {"Mayor"},
		"bob": {"Cache Money", "Night Shift"},
		"cy":  {"New in Town"},
	} {
		if g := names(id); !slices.Equal(g, want) {
			t.Errorf("%s: %v, want %v", id, g, want)
		}
	}
	// Nobody has a known price, so nobody is the Big Spender.
	for _, bs := range got {
		for _, b := range bs {
			if b.Name == "Big Spender" {
				t.Error("Big Spender awarded for zero cost")
			}
		}
	}
}

func TestLogoFiles(t *testing.T) {
	h, _ := handler(t)
	for _, name := range []string{"mark.svg", "wordmark.svg", "favicon.svg"} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest("GET", "/static/"+name, nil))
		if rec.Code != 200 || !strings.HasPrefix(rec.Header().Get("Content-Type"), "image/svg+xml") {
			t.Errorf("%s: %d %s", name, rec.Code, rec.Header().Get("Content-Type"))
		}
		if csp := rec.Header().Get("Content-Security-Policy"); !strings.Contains(csp, "style-src 'unsafe-inline'") || strings.Contains(csp, "script") {
			t.Errorf("%s: policy %q", name, csp)
		}
		if strings.Contains(rec.Body.String(), "<script") {
			t.Errorf("%s has a script", name)
		}
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("GET", "/static/style.css", nil))
	if csp := rec.Header().Get("Content-Security-Policy"); strings.Contains(csp, "unsafe-inline") {
		t.Errorf("style.css: policy %q", csp)
	}
}
