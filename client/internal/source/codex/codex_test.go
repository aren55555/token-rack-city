// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Aren Patel

package codex_test

import (
	"bufio"
	"bytes"
	"context"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/klauspost/compress/zstd"

	"github.com/aren55555/token-rack-city/client/internal/index"
	"github.com/aren55555/token-rack-city/client/internal/source/codex"
	"github.com/aren55555/token-rack-city/client/internal/usage"
)

const (
	maxModel  = "gpt-5.1-codex-max"
	miniModel = "gpt-5.1-codex-mini"
)

func key(model, typ, h string) usage.Key {
	t, err := time.Parse(time.RFC3339, h)
	if err != nil {
		panic(err)
	}
	return usage.Key{Tool: usage.ToolCodex, Model: model, Type: typ, Hour: t.Unix()}
}

// Session sess-c1 starts in the first file, switches model, and is resumed
// in the second file, which replays the last token_count event before
// adding new usage.
var want = usage.Totals{
	// First turn: cumulative 1000 in (600 cached), 200 out (50 reasoning).
	key(maxModel, usage.Input, "2026-11-01T10:00:00Z"):     400,
	key(maxModel, usage.CacheRead, "2026-11-01T10:00:00Z"): 600,
	key(maxModel, usage.Output, "2026-11-01T10:00:00Z"):    200,
	key(maxModel, usage.Reasoning, "2026-11-01T10:00:00Z"): 50,
	// After the model switch: +500 in (+300 cached), +60 out (+10 reasoning).
	key(miniModel, usage.Input, "2026-11-01T11:00:00Z"):     200,
	key(miniModel, usage.CacheRead, "2026-11-01T11:00:00Z"): 300,
	key(miniModel, usage.Output, "2026-11-01T11:00:00Z"):    60,
	key(miniModel, usage.Reasoning, "2026-11-01T11:00:00Z"): 10,
	// Resumed: the replayed event adds nothing; then +200 in (+100 cached),
	// +40 out (+10 reasoning).
	key(miniModel, usage.Input, "2026-11-02T09:00:00Z"):     100,
	key(miniModel, usage.CacheRead, "2026-11-02T09:00:00Z"): 100,
	key(miniModel, usage.Output, "2026-11-02T09:00:00Z"):    40,
	key(miniModel, usage.Reasoning, "2026-11-02T09:00:00Z"): 10,
}

func assertTotals(t *testing.T, got usage.Totals) {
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

func TestFixtureTotals(t *testing.T) {
	st := index.NewState()
	stats := index.Scan(context.Background(), st, codex.Adapter{Home: "testdata"})
	if len(stats.Errors) > 0 {
		t.Fatalf("scan errors: %v", stats.Errors)
	}
	if stats.Files != 2 {
		t.Errorf("found %d files, want 2", stats.Files)
	}
	assertTotals(t, st.Totals())
}

// Usage that is attributed by cumulative totals must not depend on the order
// in which the original and the resumed file are read. (Attribution of the
// overlapping part to an hour may differ; the per-model sums may not.)
func TestResumedFileReadFirst(t *testing.T) {
	files := fixtureFiles(t)
	st := index.NewState()
	for i := len(files) - 1; i >= 0; i-- {
		p := codex.Adapter{}.NewParser(files[i], st, map[string]string{})
		data, err := os.ReadFile(files[i])
		if err != nil {
			t.Fatal(err)
		}
		sc := bufio.NewScanner(bytes.NewReader(data))
		for sc.Scan() {
			for _, d := range p.Line(sc.Bytes()) {
				st.Totals().Add(d)
			}
		}
	}
	got := sumByType(st.Totals())
	wantSum := sumByType(want)
	if got != wantSum {
		t.Errorf("reverse-order totals %+v, want %+v", got, wantSum)
	}
}

func sumByType(tt usage.Totals) usage.Tokens {
	var s usage.Tokens
	for _, v := range tt.Sum(time.Time{}) {
		s.Input += v.Input
		s.Output += v.Output
		s.CacheRead += v.CacheRead
		s.Reasoning += v.Reasoning
	}
	return s
}

func fixtureFiles(t *testing.T) []string {
	t.Helper()
	var files []string
	err := filepath.WalkDir("testdata/sessions", func(p string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			files = append(files, p)
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return files
}

// Compressed rollouts are read the same way, and re-reading a compressed
// file after it changes doesn't double-count.
func TestCompressedRollouts(t *testing.T) {
	home := t.TempDir()
	enc, err := zstd.NewWriter(nil)
	if err != nil {
		t.Fatal(err)
	}
	defer enc.Close()
	for _, src := range fixtureFiles(t) {
		data, err := os.ReadFile(src)
		if err != nil {
			t.Fatal(err)
		}
		rel, _ := filepath.Rel("testdata", src)
		dst := filepath.Join(home, rel+".zst")
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(dst, enc.EncodeAll(data, nil), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	st := index.NewState()
	a := codex.Adapter{Home: home}
	if stats := index.Scan(context.Background(), st, a); len(stats.Errors) > 0 || stats.Files != 2 {
		t.Fatalf("scan: %d files, errors %v", stats.Files, stats.Errors)
	}
	assertTotals(t, st.Totals())

	// Touch a file so it's re-read whole.
	future := time.Now().Add(time.Hour)
	for _, f := range fixtureFiles(t) {
		rel, _ := filepath.Rel("testdata", f)
		if err := os.Chtimes(filepath.Join(home, rel+".zst"), future, future); err != nil {
			t.Fatal(err)
		}
	}
	if stats := index.Scan(context.Background(), st, a); stats.Read != 2 {
		t.Fatalf("expected both files re-read, got %d", stats.Read)
	}
	assertTotals(t, st.Totals())
}

func TestMatch(t *testing.T) {
	for path, want := range map[string]bool{
		"sessions/2026/11/01/rollout-2026-11-01T10-00-00-x.jsonl":     true,
		"sessions/2026/11/01/rollout-2026-11-01T10-00-00-x.jsonl.zst": true,
		"sessions/history.jsonl":                                      false,
		"sessions/2026/11/01/rollout-x.json":                          false,
	} {
		if got := (codex.Adapter{}).Match(path); got != want {
			t.Errorf("Match(%q) = %v, want %v", path, got, want)
		}
	}
}

func FuzzLine(f *testing.F) {
	f.Add([]byte(`{"timestamp":"2026-11-01T10:00:05Z","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":10,"cached_input_tokens":20,"output_tokens":-3,"total_tokens":7}}}}`))
	f.Add([]byte(`{"timestamp":"2026-11-01T10:00:05Z","type":"event_msg","payload":{"type":"token_count","info":{"last_token_usage":{"input_tokens":1}}}}`))
	f.Add([]byte(`{"type":"turn_context","payload":{"model":""}}`))
	f.Add([]byte(`{"type":"session_meta","payload":"token_count"}`))
	f.Fuzz(func(t *testing.T, b []byte) {
		st := index.NewState()
		p := codex.Adapter{}.NewParser("f", st, map[string]string{})
		for range 2 { // the second pass exercises the ledger with prior state
			for _, d := range p.Line(b) {
				for _, typ := range usage.TokenTypes {
					if d.Tokens.Get(typ) < 0 {
						t.Fatalf("negative %s count in %+v", typ, d)
					}
				}
			}
		}
	})
}
