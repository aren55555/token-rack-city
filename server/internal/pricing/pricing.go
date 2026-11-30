// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Aren Patel

// Package pricing estimates what token usage would cost at API prices,
// from LiteLLM's model catalog, downloaded daily.
package pricing

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	trcv1 "github.com/aren55555/token-rack-city/protocol/gen/go/trc/v1"
)

// DefaultURL is LiteLLM's model catalog.
const DefaultURL = "https://raw.githubusercontent.com/BerriAI/litellm/main/model_prices_and_context_window.json"

// RefreshEvery is how often the catalog is downloaded.
const RefreshEvery = 24 * time.Hour

const maxCatalog = 64 << 20

// Price is a model's API price in US dollars per token.
type Price struct {
	Input      float64 `json:"i,omitempty"`
	Output     float64 `json:"o,omitempty"`
	CacheRead  float64 `json:"cr,omitempty"`
	CacheWrite float64 `json:"cw,omitempty"`
}

// Cost returns the price of count tokens of type t. Reasoning tokens cost
// nothing extra: they're already counted, and billed, as output.
func (p Price) Cost(t trcv1.TokenType, count int64) float64 {
	n := float64(count)
	switch t {
	case trcv1.TokenType_INPUT:
		return n * p.Input
	case trcv1.TokenType_OUTPUT:
		return n * p.Output
	case trcv1.TokenType_CACHE_READ:
		return n * p.CacheRead
	case trcv1.TokenType_CACHE_WRITE:
		return n * p.CacheWrite
	}
	return 0
}

// Catalog holds model prices. It is safe for concurrent use.
type Catalog struct {
	URL   string // where to download from; empty to never download
	Cache string // file that keeps the last download
	Log   *slog.Logger
	HTTP  *http.Client

	mu      sync.RWMutex
	prices  map[string]Price
	fetched time.Time
}

type cacheFile struct {
	Fetched time.Time        `json:"fetched"`
	Prices  map[string]Price `json:"prices"`
}

// Load reads the cached catalog, if there is one.
func (c *Catalog) Load() error {
	b, err := os.ReadFile(c.Cache)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	var f cacheFile
	if err := json.Unmarshal(b, &f); err != nil {
		return fmt.Errorf("reading %s: %w", c.Cache, err)
	}
	c.set(f.Prices, f.Fetched)
	return nil
}

func (c *Catalog) set(p map[string]Price, fetched time.Time) {
	c.mu.Lock()
	c.prices, c.fetched = p, fetched
	c.mu.Unlock()
}

// Fetched returns when the catalog was downloaded, or zero.
func (c *Catalog) Fetched() time.Time {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.fetched
}

// Run downloads the catalog when it's older than RefreshEvery, until ctx is
// done. Failures are retried hourly.
func (c *Catalog) Run(ctx context.Context) {
	if c.URL == "" {
		return
	}
	for {
		wait := RefreshEvery - time.Since(c.Fetched())
		if wait <= 0 {
			if err := c.Refresh(ctx); err != nil {
				c.Log.Warn("downloading model prices", "url", c.URL, "err", err)
				wait = time.Hour
			} else {
				wait = RefreshEvery
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
	}
}

// Refresh downloads the catalog now and saves it.
func (c *Catalog) Refresh(ctx context.Context) error {
	req, err := http.NewRequestWithContext(ctx, "GET", c.URL, nil)
	if err != nil {
		return err
	}
	client := c.HTTP
	if client == nil {
		client = &http.Client{Timeout: time.Minute}
	}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("%s", resp.Status)
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, maxCatalog+1))
	if err != nil {
		return err
	}
	if len(b) > maxCatalog {
		return errors.New("catalog is too large")
	}
	prices, err := Parse(b)
	if err != nil {
		return err
	}
	now := time.Now().UTC()
	c.set(prices, now)
	data, err := json.Marshal(cacheFile{Fetched: now, Prices: prices})
	if err != nil {
		return err
	}
	tmp := c.Cache + ".tmp"
	if err := os.MkdirAll(filepath.Dir(c.Cache), 0o700); err != nil {
		return err
	}
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return err
	}
	if err := os.Rename(tmp, c.Cache); err != nil {
		return err
	}
	c.Log.Info("downloaded model prices", "models", len(prices))
	return nil
}

// Parse reads LiteLLM's catalog: an object of models, each with per-token
// costs. Entries without a cost, and fields it doesn't know, are ignored.
func Parse(b []byte) (map[string]Price, error) {
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(b, &raw); err != nil {
		return nil, fmt.Errorf("catalog isn't a JSON object: %w", err)
	}
	out := map[string]Price{}
	for name, v := range raw {
		var e struct {
			Input      *float64 `json:"input_cost_per_token"`
			Output     *float64 `json:"output_cost_per_token"`
			CacheRead  *float64 `json:"cache_read_input_token_cost"`
			CacheWrite *float64 `json:"cache_creation_input_token_cost"`
		}
		if json.Unmarshal(v, &e) != nil || (e.Input == nil && e.Output == nil) {
			continue
		}
		p := Price{Input: val(e.Input), Output: val(e.Output), CacheRead: val(e.CacheRead), CacheWrite: val(e.CacheWrite)}
		// Models without separate cache prices bill cached input as input.
		if e.CacheRead == nil {
			p.CacheRead = p.Input
		}
		if e.CacheWrite == nil {
			p.CacheWrite = p.Input
		}
		out[strings.ToLower(name)] = p
	}
	if len(out) < 10 {
		return nil, fmt.Errorf("catalog has only %d priced models", len(out))
	}
	return out, nil
}

func val(f *float64) float64 {
	if f == nil || *f < 0 {
		return 0
	}
	return *f
}

// Lookup returns a model's price. Tools report model IDs in several forms,
// so it also tries the ID without a date suffix or bracketed variant, and
// with the provider's prefix.
func (c *Catalog) Lookup(model string) (Price, bool) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	if c.prices == nil {
		return Price{}, false
	}
	for _, m := range candidates(model) {
		if p, ok := c.prices[m]; ok {
			return p, true
		}
	}
	return Price{}, false
}

var (
	bracketSuffix = regexp.MustCompile(`\[[^\]]*\]$`)
	dateSuffix    = regexp.MustCompile(`-(\d{8}|\d{4}-\d{2}-\d{2})$`)
)

func candidates(model string) []string {
	m := strings.ToLower(strings.TrimSpace(model))
	out := []string{m}
	add := func(s string) {
		for _, o := range out {
			if o == s {
				return
			}
		}
		out = append(out, s)
	}
	m = bracketSuffix.ReplaceAllString(m, "")
	add(m)
	add(dateSuffix.ReplaceAllString(m, ""))
	for _, base := range append([]string(nil), out...) {
		for _, prefix := range []string{"anthropic/", "openai/"} {
			add(prefix + base)
		}
	}
	return out
}

// Family returns a display name for a model ID that groups its dated and
// variant forms, e.g. "claude-opus-4-7-20260416" and "claude-opus-4-7"
// both become "Claude Opus 4.7", and "gpt-5.1-codex" "GPT-5.1 Codex".
// Unfamiliar IDs are returned as they are.
func Family(model string) string {
	m := strings.ToLower(strings.TrimSpace(model))
	if i := strings.LastIndexByte(m, '/'); i >= 0 {
		m = m[i+1:]
	}
	m = bracketSuffix.ReplaceAllString(m, "")
	m = dateSuffix.ReplaceAllString(m, "")
	parts := strings.Split(m, "-")
	switch parts[0] {
	case "claude":
	case "gpt":
		if len(parts) < 2 {
			return model
		}
		parts = append([]string{"GPT-" + parts[1]}, parts[2:]...)
	default:
		return model
	}
	var words []string
	for i, p := range parts {
		if p == "" {
			continue
		}
		if isNumber(p) && i > 0 && len(words) > 0 && isNumber(parts[i-1]) {
			words[len(words)-1] += "." + p
			continue
		}
		if !strings.HasPrefix(p, "GPT-") {
			p = strings.ToUpper(p[:1]) + p[1:]
		}
		words = append(words, p)
	}
	return strings.Join(words, " ")
}

func isNumber(s string) bool {
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return s != ""
}
