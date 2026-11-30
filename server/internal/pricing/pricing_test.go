// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Aren Patel

package pricing

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	trcv1 "github.com/aren55555/token-rack-city/protocol/gen/go/trc/v1"
)

// catalog is a trimmed LiteLLM catalog, with the shapes it really has:
// nested objects, a sample entry and models without prices.
func catalog() string {
	var b strings.Builder
	b.WriteString(`{
  "sample_spec": {"input_cost_per_token": 0, "output_cost_per_video_clip": {"5s": {"720p": 0.0}}},
  "claude-opus-4-7": {"input_cost_per_token": 5e-06, "output_cost_per_token": 2.5e-05,
    "cache_read_input_token_cost": 5e-07, "cache_creation_input_token_cost": 6.25e-06,
    "search_context_cost_per_query": {"search_context_size_low": 0.01}, "litellm_provider": "anthropic"},
  "openai/gpt-5.1-codex": {"input_cost_per_token": 1.25e-06, "output_cost_per_token": 1e-05, "cache_read_input_token_cost": 1.25e-07},
  "some-embedding": {"input_cost_per_token": "free"},
  "no-price": {"mode": "chat"}`)
	for i := range 10 {
		fmt.Fprintf(&b, `,
  "filler-%d": {"input_cost_per_token": 1e-06, "output_cost_per_token": 2e-06}`, i)
	}
	b.WriteString("\n}")
	return b.String()
}

func TestRefreshAndLookup(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { io.WriteString(w, catalog()) }))
	defer srv.Close()
	cache := filepath.Join(t.TempDir(), "pricing.json")
	c := &Catalog{URL: srv.URL, Cache: cache, Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	if _, ok := c.Lookup("claude-opus-4-7"); ok {
		t.Error("priced before downloading")
	}
	if err := c.Refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	for model, want := range map[string]float64{
		"claude-opus-4-7":          2.5e-05,
		"claude-opus-4-7-20260416": 2.5e-05, // dated
		"Claude-Opus-4-7[1m]":      2.5e-05, // variant, case
		"gpt-5.1-codex":            1e-05,   // provider prefix
	} {
		p, ok := c.Lookup(model)
		if !ok || p.Output != want {
			t.Errorf("Lookup(%q) = %+v, %v", model, p, ok)
		}
	}
	if _, ok := c.Lookup("no-price"); ok {
		t.Error("priced a model without prices")
	}
	// No cache-write price: cache writes bill as input.
	if p, _ := c.Lookup("gpt-5.1-codex"); p.CacheWrite != p.Input {
		t.Errorf("gpt-5.1-codex = %+v", p)
	}

	// A new catalog reads the saved copy.
	c2 := &Catalog{Cache: cache}
	if err := c2.Load(); err != nil {
		t.Fatal(err)
	}
	if _, ok := c2.Lookup("claude-opus-4-7"); !ok || c2.Fetched().IsZero() {
		t.Error("the cache didn't load")
	}
}

func TestRefreshKeepsOldOnBadDownload(t *testing.T) {
	body := catalog()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { io.WriteString(w, body) }))
	defer srv.Close()
	c := &Catalog{URL: srv.URL, Cache: filepath.Join(t.TempDir(), "p.json"), Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	if err := c.Refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{"<html>", `{"a": {"input_cost_per_token": 1}}`} {
		body = bad
		if err := c.Refresh(context.Background()); err == nil {
			t.Errorf("accepted %q", bad)
		}
	}
	if _, ok := c.Lookup("claude-opus-4-7"); !ok {
		t.Error("a bad download replaced the prices")
	}
}

func TestCost(t *testing.T) {
	p := Price{Input: 1, Output: 2, CacheRead: 3, CacheWrite: 4}
	var sum float64
	for typ := trcv1.TokenType_INPUT; typ <= trcv1.TokenType_REASONING; typ++ {
		sum += p.Cost(typ, 10)
	}
	if math.Abs(sum-100) > 1e-9 {
		t.Errorf("cost = %v, want 100 (reasoning is free on top of output)", sum)
	}
}

func TestFamily(t *testing.T) {
	for in, want := range map[string]string{
		"claude-opus-4-7":            "Claude Opus 4.7",
		"claude-opus-4-7-20260416":   "Claude Opus 4.7",
		"claude-sonnet-4-5[1m]":      "Claude Sonnet 4.5",
		"anthropic/claude-haiku-4-5": "Claude Haiku 4.5",
		"claude-3-5-sonnet-20241022": "Claude 3.5 Sonnet",
		"claude-opus-4":              "Claude Opus 4",
		"gpt-5.1-codex":              "GPT-5.1 Codex",
		"gpt-5-mini-2025-08-07":      "GPT-5 Mini",
		"gpt-4o":                     "GPT-4o",
		"o3":                         "o3",
		"<synthetic>":                "<synthetic>",
	} {
		if got := Family(in); got != want {
			t.Errorf("Family(%q) = %q, want %q", in, got, want)
		}
	}
}
