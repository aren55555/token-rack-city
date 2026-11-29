// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Aren Patel

package watch_test

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/aren55555/token-rack-city/client/internal/watch"
)

// expect waits for a change, draining any extra signals afterwards.
func expect(t *testing.T, w watch.Watcher, what string) {
	t.Helper()
	select {
	case <-w.Changes():
	case <-time.After(5 * time.Second):
		t.Fatalf("no change reported after %s", what)
	}
	settle(w)
}

// settle drains signals until the watcher has been quiet briefly.
func settle(w watch.Watcher) {
	for {
		select {
		case <-w.Changes():
		case <-time.After(300 * time.Millisecond):
			return
		}
	}
}

func appendTo(t *testing.T, path, s string) {
	t.Helper()
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(s); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestWatcher(t *testing.T) {
	root := filepath.Join(t.TempDir(), "projects")
	existing := filepath.Join(root, "p1")
	if err := os.MkdirAll(existing, 0o755); err != nil {
		t.Fatal(err)
	}
	old := filepath.Join(existing, "a.jsonl")
	appendTo(t, old, "1\n")

	w, err := watch.New([]string{root, filepath.Join(t.TempDir(), "missing")})
	if errors.Is(err, watch.ErrUnsupported) {
		t.Skip(err)
	}
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()
	if !w.Complete() {
		t.Error("a tiny tree isn't completely watched")
	}
	t.Logf("watching with %s", w.Kind())
	settle(w)

	appendTo(t, old, "2\n")
	expect(t, w, "appending to an existing file")

	// A new project directory with a session file, as Claude Code creates.
	nested := filepath.Join(root, "p2", "sess", "subagents")
	if err := os.MkdirAll(nested, 0o755); err != nil {
		t.Fatal(err)
	}
	expect(t, w, "creating directories")
	appendTo(t, filepath.Join(nested, "agent.jsonl"), "1\n")
	expect(t, w, "creating a file in a new directory")
	w.Refresh()
	appendTo(t, filepath.Join(nested, "agent.jsonl"), "2\n")
	expect(t, w, "appending to a file in a new directory")

	if err := os.Remove(old); err != nil {
		t.Fatal(err)
	}
	expect(t, w, "deleting a file")

	done := make(chan error)
	go func() { done <- w.Close() }()
	select {
	case err := <-done:
		if err != nil {
			t.Errorf("Close: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Close hung")
	}
}

func TestSnapshot(t *testing.T) {
	root := t.TempDir()
	f := filepath.Join(root, "d", "s.jsonl")
	os.MkdirAll(filepath.Dir(f), 0o755)
	appendTo(t, f, "1\n")
	roots := []string{root, filepath.Join(root, "missing")}
	a := watch.Snapshot(roots)
	if b := watch.Snapshot(roots); a != b {
		t.Error("snapshot changed with no change")
	}
	appendTo(t, f, "2\n")
	if watch.Snapshot(roots) == a {
		t.Error("snapshot didn't change after an append")
	}
	if got := watch.Existing(roots); len(got) != 1 || got[0] != root {
		t.Errorf("Existing = %v", got)
	}
}
