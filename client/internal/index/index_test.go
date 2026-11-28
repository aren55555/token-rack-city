// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Aren Patel

package index_test

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/aren55555/token-rack-city/client/internal/index"
	"github.com/aren55555/token-rack-city/client/internal/source/claudecode"
	"github.com/aren55555/token-rack-city/client/internal/usage"
)

// msg returns a Claude Code assistant line with a unique response ID.
func msg(id string, out int64) string {
	return fmt.Sprintf(`{"type":"assistant","timestamp":"2026-11-01T10:00:00Z","requestId":"req_%s","message":{"id":"msg_%s","model":"m","usage":{"input_tokens":1,"output_tokens":%d}}}`, id, id, out)
}

type env struct {
	t    *testing.T
	dir  string
	file string
	st   *index.State
	// mtime is the last write's modification time.
	mtime time.Time
}

func newEnv(t *testing.T) *env {
	dir := t.TempDir()
	proj := filepath.Join(dir, "projects", "p")
	if err := os.MkdirAll(proj, 0o755); err != nil {
		t.Fatal(err)
	}
	return &env{t: t, dir: dir, file: filepath.Join(proj, "s.jsonl"), st: index.NewState()}
}

func (e *env) scan() index.Stats {
	e.t.Helper()
	s := index.Scan(context.Background(), e.st, claudecode.Adapter{ConfigDir: e.dir})
	if len(s.Errors) > 0 {
		e.t.Fatalf("scan errors: %v", s.Errors)
	}
	return s
}

func (e *env) write(content string) {
	e.t.Helper()
	if err := os.WriteFile(e.file, []byte(content), 0o644); err != nil {
		e.t.Fatal(err)
	}
	// Give every write its own mtime: two quick writes of the same length
	// can otherwise share one on coarse clocks (Windows) and look unchanged.
	if e.mtime.IsZero() {
		e.mtime = time.Now().Truncate(time.Second)
	}
	e.mtime = e.mtime.Add(time.Second)
	if err := os.Chtimes(e.file, e.mtime, e.mtime); err != nil {
		e.t.Fatal(err)
	}
}

func (e *env) output() int64 {
	var n int64
	for k, v := range e.st.Totals() {
		if k.Type == usage.Output {
			n += v
		}
	}
	return n
}

func TestIncrementalAppendAndPartialLine(t *testing.T) {
	e := newEnv(t)
	first := msg("a", 10) + "\n"
	partial := msg("b", 20) // no trailing newline yet: still being written
	e.write(first + partial)
	e.scan()
	if got := e.output(); got != 10 {
		t.Fatalf("after first scan output = %d, want 10 (partial line must wait)", got)
	}
	// The line is completed and another is appended.
	e.write(first + partial + "\n" + msg("c", 30) + "\n")
	s := e.scan()
	if got := e.output(); got != 60 {
		t.Fatalf("after append output = %d, want 60", got)
	}
	if s.Restarted != 0 {
		t.Errorf("append caused %d restarts, want 0", s.Restarted)
	}
	if want := int64(len(partial) + 1 + len(msg("c", 30)) + 1); s.Bytes != want {
		t.Errorf("read %d bytes, want only the %d new bytes", s.Bytes, want)
	}
}

func TestReplacedAndTruncatedFiles(t *testing.T) {
	e := newEnv(t)
	e.write(msg("a", 10) + "\n" + msg("b", 20) + "\n")
	e.scan()

	// Truncated and rewritten with one old and one new response: the file is
	// read again from the start and only the new response counts.
	e.write(msg("b", 20) + "\n" + msg("c", 5) + "\n")
	s := e.scan()
	if s.Restarted != 1 {
		t.Errorf("restarts = %d, want 1", s.Restarted)
	}
	if got := e.output(); got != 35 {
		t.Errorf("output = %d, want 35", got)
	}

	// Same length but different leading bytes: also a replacement.
	e.write(msg("d", 20) + "\n" + msg("c", 5) + "\n")
	if s := e.scan(); s.Restarted != 1 {
		t.Errorf("restarts = %d, want 1", s.Restarted)
	}
	if got := e.output(); got != 55 {
		t.Errorf("output = %d, want 55", got)
	}
}

func TestDeletedLogsKeepTotals(t *testing.T) {
	e := newEnv(t)
	e.write(msg("a", 10) + "\n")
	e.scan()
	if err := os.Remove(e.file); err != nil {
		t.Fatal(err)
	}
	e.scan()
	if got := e.output(); got != 10 {
		t.Errorf("output after deletion = %d, want 10", got)
	}
	if len(e.st.Files) != 0 {
		t.Errorf("deleted file still tracked: %v", e.st.Files)
	}
}

func TestSaveLoadRoundTrip(t *testing.T) {
	e := newEnv(t)
	e.write(msg("a", 10) + "\n" + msg("b", 20) + "\n")
	e.scan()
	path := filepath.Join(t.TempDir(), "state", "usage.json")
	now := time.Date(2026, 11, 2, 0, 0, 0, 0, time.UTC)
	if err := e.st.Save(path, now); err != nil {
		t.Fatal(err)
	}
	loaded, err := index.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if fmt.Sprint(loaded.Totals()) != fmt.Sprint(e.st.Totals()) {
		t.Errorf("totals differ after round trip:\n got %v\nwant %v", loaded.Totals(), e.st.Totals())
	}
	// The loaded state continues where the saved one stopped: nothing new.
	e.st = loaded
	if s := e.scan(); s.Read != 0 {
		t.Errorf("loaded state re-read %d files", s.Read)
	}
	// And still deduplicates: a copy of a counted response adds nothing.
	e.write(msg("a", 10) + "\n" + msg("b", 20) + "\n" + msg("a", 10) + "\n")
	e.scan()
	if got := e.output(); got != 30 {
		t.Errorf("output = %d, want 30", got)
	}
}

func TestLoadMissingAndBadVersion(t *testing.T) {
	dir := t.TempDir()
	st, err := index.Load(filepath.Join(dir, "none.json"))
	if err != nil || len(st.Totals()) != 0 {
		t.Fatalf("Load(missing) = %v, %v", st, err)
	}
	bad := filepath.Join(dir, "bad.json")
	os.WriteFile(bad, []byte(`{"version":99}`), 0o600)
	if _, err := index.Load(bad); err == nil {
		t.Error("Load accepted an unsupported version")
	}
}

func TestLedgerRetention(t *testing.T) {
	st := index.NewState()
	old := time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC)
	st.Observe("old", old, usage.Tokens{Output: 1})
	st.Observe("new", old.AddDate(1, 6, 0), usage.Tokens{Output: 1})
	path := filepath.Join(t.TempDir(), "s.json")
	if err := st.Save(path, old.AddDate(1, 6, 0)); err != nil {
		t.Fatal(err)
	}
	if _, ok := st.Seen["old"]; ok {
		t.Error("entry older than the retention period was kept")
	}
	if _, ok := st.Seen["new"]; !ok {
		t.Error("recent entry was dropped")
	}
}
