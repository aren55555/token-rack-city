// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Aren Patel

package claudecode_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/aren55555/token-rack-city/client/internal/index"
	"github.com/aren55555/token-rack-city/client/internal/source/claudecode"
	"github.com/aren55555/token-rack-city/client/internal/usage"
)

func hour(s string) int64 {
	t, err := time.Parse(time.RFC3339, s)
	if err != nil {
		panic(err)
	}
	return t.Unix()
}

func key(model, typ, h string) usage.Key {
	return usage.Key{Tool: usage.ToolClaudeCode, Model: model, Type: typ, Hour: hour(h)}
}

// The fixture covers: a response logged once per content block with a
// streaming update (counted once, at its final size), a synthetic message,
// a tool result mentioning "usage", an invalid line, a response without a
// requestId, and a subagent transcript that copies a parent response.
func TestFixtureTotals(t *testing.T) {
	st := index.NewState()
	stats := index.Scan(context.Background(), st, claudecode.Adapter{ConfigDir: "testdata"})
	if len(stats.Errors) > 0 {
		t.Fatalf("scan errors: %v", stats.Errors)
	}
	if stats.Files != 2 {
		t.Errorf("found %d files, want 2 (including the subagent transcript)", stats.Files)
	}
	const opus, sonnet = "claude-opus-5-5", "claude-sonnet-5-5"
	want := usage.Totals{
		key(opus, usage.Input, "2026-11-01T10:00:00Z"):      10,
		key(opus, usage.Output, "2026-11-01T10:00:00Z"):     50,
		key(opus, usage.CacheRead, "2026-11-01T10:00:00Z"):  100,
		key(opus, usage.CacheWrite, "2026-11-01T10:00:00Z"): 20,
		key(opus, usage.Reasoning, "2026-11-01T10:00:00Z"):  20,
		key(opus, usage.Input, "2026-11-01T11:00:00Z"):      1 + 3,
		key(opus, usage.Output, "2026-11-01T11:00:00Z"):     7 + 4,
		key(opus, usage.CacheRead, "2026-11-01T11:00:00Z"):  40,
		key(sonnet, usage.Input, "2026-11-01T11:00:00Z"):    2,
		key(sonnet, usage.Output, "2026-11-01T11:00:00Z"):   3,
	}
	assertTotals(t, st.Totals(), want)

	// Scanning again finds nothing new.
	again := index.Scan(context.Background(), st, claudecode.Adapter{ConfigDir: "testdata"})
	if again.Read != 0 || again.Deltas != 0 {
		t.Errorf("rescan read %d files and added %d deltas, want 0 and 0", again.Read, again.Deltas)
	}
	assertTotals(t, st.Totals(), want)
}

func assertTotals(t *testing.T, got, want usage.Totals) {
	t.Helper()
	for k, n := range want {
		if got[k] != n {
			t.Errorf("%+v = %d, want %d", k, got[k], n)
		}
	}
	for k, n := range got {
		if _, ok := want[k]; !ok {
			t.Errorf("unexpected %+v = %d", k, n)
		}
	}
}

func TestRootsDiscoversProfiles(t *testing.T) {
	home := t.TempDir()
	for _, d := range []string{".claude/projects", ".claude-work/projects", ".claude-empty"} {
		if err := os.MkdirAll(filepath.Join(home, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(home, ".claude.json"), []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	got := claudecode.Adapter{Home: home}.Roots()
	want := []string{filepath.Join(home, ".claude", "projects"), filepath.Join(home, ".claude-work", "projects")}
	if len(got) != len(want) || got[0] != want[0] || got[1] != want[1] {
		t.Errorf("Roots() = %v, want %v", got, want)
	}

	t.Setenv("CLAUDE_CONFIG_DIR", "/custom")
	if got := (claudecode.Adapter{Home: home}).Roots(); len(got) != 1 || got[0] != filepath.Join("/custom", "projects") {
		t.Errorf("with CLAUDE_CONFIG_DIR, Roots() = %v", got)
	}
}

func FuzzLine(f *testing.F) {
	f.Add([]byte(`{"type":"assistant","timestamp":"2026-11-01T10:00:00Z","requestId":"r","message":{"id":"m","model":"x","usage":{"input_tokens":1,"output_tokens":2}}}`))
	f.Add([]byte(`{"type":"assistant","timestamp":"2026-11-01T10:00:00Z","message":{"id":"m","model":"x","usage":{"input_tokens":-5,"output_tokens_details":null}}}`))
	f.Add([]byte(`{"usage":`))
	f.Fuzz(func(t *testing.T, b []byte) {
		st := index.NewState()
		p := claudecode.Adapter{}.NewParser("f", st, map[string]string{})
		for _, d := range p.Line(b) {
			for _, typ := range usage.TokenTypes {
				if d.Tokens.Get(typ) < 0 {
					t.Fatalf("negative %s count in %+v", typ, d)
				}
			}
		}
	})
}
