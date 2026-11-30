// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Aren Patel

package web

import (
	"crypto/ed25519"
	"encoding/json"
	"log/slog"
	"math"
	"math/rand/v2"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"google.golang.org/protobuf/types/known/timestamppb"

	trcv1 "github.com/aren55555/token-rack-city/protocol/gen/go/trc/v1"
	"github.com/aren55555/token-rack-city/protocol/identity"
	"github.com/aren55555/token-rack-city/protocol/record"
	"github.com/aren55555/token-rack-city/server/internal/pricing"
	"github.com/aren55555/token-rack-city/server/internal/store"
)

// TestDemo serves a board full of made-up usage, for looking at the web UI:
//
//	TRC_WEB_DEMO=127.0.0.1:8099 go test -run TestDemo -timeout 0 ./internal/web
//
// Every request is signed in as the first player. With TRC_WEB_DEMO_PRICES
// set to a LiteLLM catalog file, costs are priced.
func TestDemo(t *testing.T) {
	addr := os.Getenv("TRC_WEB_DEMO")
	if addr == "" {
		t.Skip("set TRC_WEB_DEMO=host:port to serve a demo board")
	}
	dir := filepath.Join(t.TempDir(), "data")
	cfg := store.Config{DisplayName: "Rack City Demo", WebURL: "http://" + addr, LeavePolicy: store.KeepInactive, DiskBudget: 1 << 30}
	if err := store.Init(dir, cfg); err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	now := time.Now()
	rng := rand.New(rand.NewPCG(1, 2))
	players := []struct {
		name   string
		scale  float64
		models []string
		tool   string
	}{
		{"ada", 3e5, []string{"claude-opus-4-7", "claude-sonnet-4-5-20250929"}, "claude-code"},
		{"grace.h", 4.5e5, []string{"claude-opus-4-7", "claude-haiku-4-5-20251001"}, "claude-code"},
		{"linus", 2e5, []string{"gpt-5.1-codex", "gpt-5.2-codex"}, "codex"},
		{"margaret", 1.2e5, []string{"claude-sonnet-4-5-20250929", "gpt-5.1-codex"}, "claude-code"},
		{"ken", 6e4, []string{"claude-opus-4-7"}, "claude-code"},
		{"barbara", 2.5e4, []string{"gpt-5-codex"}, "codex"},
	}
	var first *store.Member
	for i, p := range players {
		_, code, _ := st.CreateInvite(1, now.Add(time.Hour), i == 0, now)
		_, key, _ := ed25519.GenerateKey(nil)
		m, _, err := st.Join(code, identity.Start(key, now), p.name, now.AddDate(0, -11, 0))
		if err != nil {
			t.Fatal(err)
		}
		if first == nil {
			first = m
		}
		var recs []*trcv1.HourRecord
		start := now.Truncate(time.Hour).Add(-30 * 24 * time.Hour)
		for h := start; !h.After(now); h = h.Add(time.Hour) {
			hour := h.Hour()
			if hour < 8 || hour > 22 || rng.Float64() < 0.4 || (h.Weekday() == time.Saturday && rng.Float64() < 0.7) {
				continue
			}
			busy := 0.5 + math.Sin(float64(hour-8)/14*math.Pi)
			out := int64(p.scale * busy * (0.2 + rng.Float64()) / 10)
			model := p.models[rng.IntN(len(p.models))]
			r := &trcv1.HourRecord{HourTime: timestamppb.New(h), Counts: []*trcv1.HourRecord_Count{
				{Tool: p.tool, Model: model, TokenType: trcv1.TokenType_OUTPUT, Count: out},
				{Tool: p.tool, Model: model, TokenType: trcv1.TokenType_INPUT, Count: out / 8},
				{Tool: p.tool, Model: model, TokenType: trcv1.TokenType_CACHE_READ, Count: out * 30},
				{Tool: p.tool, Model: model, TokenType: trcv1.TokenType_CACHE_WRITE, Count: out * 2},
				{Tool: p.tool, Model: model, TokenType: trcv1.TokenType_REASONING, Count: out / 3},
			}}
			record.Normalize(r)
			recs = append(recs, r)
		}
		if _, err := st.Report(m.ID, "laptop", recs, now); err != nil {
			t.Fatal(err)
		}
	}
	// A day a week of older history, for the heatmap.
	for i, p := range players[:4] {
		ms, _ := st.AllMembers()
		var m store.Member
		for _, x := range ms {
			if x.DisplayName == p.name {
				m = x
			}
		}
		var recs []*trcv1.HourRecord
		for d := 31; d < 360; d++ {
			if rng.Float64() < 0.35+float64(i)*0.1 {
				continue
			}
			h := now.Truncate(24*time.Hour).AddDate(0, 0, -d).Add(14 * time.Hour)
			out := int64(p.scale * (0.5 + rng.Float64()))
			r := &trcv1.HourRecord{HourTime: timestamppb.New(h), Counts: []*trcv1.HourRecord_Count{
				{Tool: p.tool, Model: p.models[0], TokenType: trcv1.TokenType_OUTPUT, Count: out},
			}}
			record.Normalize(r)
			recs = append(recs, r)
		}
		if _, err := st.Report(m.ID, "laptop", recs, now); err != nil {
			t.Fatal(err)
		}
	}

	var prices *pricing.Catalog
	if f := os.Getenv("TRC_WEB_DEMO_PRICES"); f != "" {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		p, err := pricing.Parse(b)
		if err != nil {
			t.Fatal(err)
		}
		cache := filepath.Join(t.TempDir(), "prices.json")
		b, _ = json.Marshal(map[string]any{"fetched": now.UTC(), "prices": p})
		if err := os.WriteFile(cache, b, 0o600); err != nil {
			t.Fatal(err)
		}
		prices = &pricing.Catalog{Cache: cache}
		if err := prices.Load(); err != nil {
			t.Fatal(err)
		}
	}
	token, err := st.CreateSession(first.ID, 24*time.Hour, now)
	if err != nil {
		t.Fatal(err)
	}
	h := &Handler{Store: st, Prices: prices, Log: slog.New(slog.NewTextHandler(os.Stderr, nil)), Now: time.Now}
	signedIn := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, err := r.Cookie(sessionCookie); err != nil && r.URL.Query().Get("signed-out") == "" {
			r.AddCookie(&http.Cookie{Name: sessionCookie, Value: token})
		}
		h.ServeHTTP(w, r)
	})
	t.Logf("serving the demo board at http://%s", addr)
	if err := http.ListenAndServe(addr, signedIn); err != nil {
		t.Fatal(err)
	}
}
