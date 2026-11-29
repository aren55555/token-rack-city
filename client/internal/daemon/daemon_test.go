// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Aren Patel

package daemon_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aren55555/token-rack-city/client/internal/daemon"
	"github.com/aren55555/token-rack-city/client/internal/watch"
)

type fakeWatcher struct {
	ch       chan struct{}
	roots    []string
	complete bool
	closed   atomic.Bool
}

func (f *fakeWatcher) Changes() <-chan struct{} { return f.ch }
func (f *fakeWatcher) Refresh()                 {}
func (f *fakeWatcher) Complete() bool           { return f.complete }
func (f *fakeWatcher) Kind() string             { return "fake" }
func (f *fakeWatcher) Close() error             { f.closed.Store(true); return nil }

// harness runs the daemon with short timings and records cycles.
type harness struct {
	t        *testing.T
	root     string
	mu       sync.Mutex
	cycles   []time.Time
	fail     atomic.Int32 // fail this many more cycles
	watchers []*fakeWatcher
	statuses []daemon.Status
	cancel   context.CancelFunc
	done     chan error
}

// start runs the daemon; its first fails cycles fail.
func start(t *testing.T, o daemon.Options, fails int32) *harness {
	h := &harness{t: t, root: t.TempDir(), done: make(chan error, 1)}
	h.fail.Store(fails)
	if o.Roots == nil {
		o.Roots = func() []string { return []string{h.root} }
	}
	o.Cycle = func(context.Context) error {
		h.mu.Lock()
		h.cycles = append(h.cycles, time.Now())
		h.mu.Unlock()
		if h.fail.Add(-1) >= 0 {
			return errors.New("board unreachable")
		}
		return nil
	}
	if o.NewWatcher == nil {
		o.NewWatcher = func(roots []string) (watch.Watcher, error) {
			w := &fakeWatcher{ch: make(chan struct{}, 1), roots: roots, complete: true}
			h.mu.Lock()
			h.watchers = append(h.watchers, w)
			h.mu.Unlock()
			return w, nil
		}
	}
	o.OnStatus = func(s daemon.Status) {
		h.mu.Lock()
		h.statuses = append(h.statuses, s)
		h.mu.Unlock()
	}
	o.Quiet = cmpOr(o.Quiet, 80*time.Millisecond)
	o.MaxWait = cmpOr(o.MaxWait, 400*time.Millisecond)
	o.Poll = cmpOr(o.Poll, time.Hour)
	o.FastPoll = cmpOr(o.FastPoll, time.Hour)
	o.RetryMin = cmpOr(o.RetryMin, 100*time.Millisecond)
	o.RetryMax = cmpOr(o.RetryMax, 400*time.Millisecond)
	ctx, cancel := context.WithCancel(context.Background())
	h.cancel = cancel
	go func() { h.done <- daemon.Run(ctx, o) }()
	t.Cleanup(h.stop)
	return h
}

func cmpOr(d, def time.Duration) time.Duration {
	if d != 0 {
		return d
	}
	return def
}

func (h *harness) stop() {
	h.cancel()
	select {
	case err := <-h.done:
		if err != nil {
			h.t.Errorf("Run: %v", err)
		}
	case <-time.After(5 * time.Second):
		h.t.Fatal("Run didn't return after cancel")
	}
	h.done <- nil // stop is idempotent
}

func (h *harness) count() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.cycles)
}

func (h *harness) watcher(i int) *fakeWatcher {
	h.mu.Lock()
	defer h.mu.Unlock()
	if i >= len(h.watchers) {
		return nil
	}
	return h.watchers[i]
}

func (h *harness) waitCycles(n int, within time.Duration) {
	h.t.Helper()
	deadline := time.Now().Add(within)
	for h.count() < n {
		if time.Now().After(deadline) {
			h.t.Fatalf("got %d cycles, want %d", h.count(), n)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func signal(w *fakeWatcher) {
	select {
	case w.ch <- struct{}{}:
	default:
	}
}

func TestStartupCycleThenQuiet(t *testing.T) {
	h := start(t, daemon.Options{}, 0)
	h.waitCycles(1, time.Second)
	time.Sleep(300 * time.Millisecond)
	if n := h.count(); n != 1 {
		t.Errorf("idle daemon ran %d cycles, want 1", n)
	}
}

func TestBurstWaitsForQuiet(t *testing.T) {
	h := start(t, daemon.Options{}, 0)
	h.waitCycles(1, time.Second)
	w := h.watcher(0)
	// Writes every 20ms for 200ms: one cycle, about Quiet after the last.
	begin := time.Now()
	for time.Since(begin) < 200*time.Millisecond {
		signal(w)
		time.Sleep(20 * time.Millisecond)
	}
	lastWrite := time.Now()
	h.waitCycles(2, time.Second)
	h.mu.Lock()
	ran := h.cycles[1]
	h.mu.Unlock()
	if ran.Before(lastWrite.Add(50 * time.Millisecond)) {
		t.Errorf("cycle ran %v after the last write, want about the quiet period", ran.Sub(lastWrite))
	}
	time.Sleep(200 * time.Millisecond)
	if n := h.count(); n != 2 {
		t.Errorf("a burst caused %d cycles, want 1", n-1)
	}
}

func TestConstantActivityStillReports(t *testing.T) {
	h := start(t, daemon.Options{}, 0)
	h.waitCycles(1, time.Second)
	w := h.watcher(0)
	// Never quiet for 1.3s: cycles still run every MaxWait (400ms).
	begin := time.Now()
	for time.Since(begin) < 1300*time.Millisecond {
		signal(w)
		time.Sleep(10 * time.Millisecond)
	}
	if n := h.count() - 1; n < 2 || n > 4 {
		t.Errorf("constant activity caused %d cycles in 1.3s, want about 3", n)
	}
}

func TestRetriesWithBackoff(t *testing.T) {
	h := start(t, daemon.Options{}, 3)
	// Three failures then success: retries after 100ms, 200ms and 400ms.
	h.waitCycles(4, 3*time.Second)
	time.Sleep(600 * time.Millisecond)
	n := h.count()
	if n > 5 {
		t.Errorf("%d cycles; retries didn't stop after success", n)
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if n >= 4 {
		gap1 := h.cycles[2].Sub(h.cycles[1])
		gap2 := h.cycles[3].Sub(h.cycles[2])
		if gap2 < gap1 {
			t.Errorf("retry gaps %v then %v; want growing", gap1, gap2)
		}
	}
	last := h.statuses[len(h.statuses)-1]
	if last.LastError != "" || last.LastCycle.IsZero() {
		t.Errorf("final status %+v", last)
	}
	sawError := false
	for _, s := range h.statuses {
		sawError = sawError || (s.LastError != "" && !s.NextRetry.IsZero())
	}
	if !sawError {
		t.Error("no status reported the failure")
	}
}

func TestPollingWithoutEvents(t *testing.T) {
	h := start(t, daemon.Options{
		FastPoll:   60 * time.Millisecond,
		NewWatcher: func([]string) (watch.Watcher, error) { return nil, watch.ErrUnsupported },
	}, 0)
	h.waitCycles(1, time.Second)
	time.Sleep(200 * time.Millisecond)
	if h.count() != 1 {
		t.Fatalf("polling with no changes ran %d cycles", h.count())
	}
	os.WriteFile(filepath.Join(h.root, "s.jsonl"), []byte("x\n"), 0o644)
	h.waitCycles(2, 2*time.Second)
	h.mu.Lock()
	defer h.mu.Unlock()
	if w := h.statuses[0].Watching; w != "polling every 60ms" {
		t.Errorf("Watching = %q", w)
	}
}

func TestNewRootIsWatched(t *testing.T) {
	base := t.TempDir()
	claude := filepath.Join(base, "claude")
	codex := filepath.Join(base, "codex") // doesn't exist yet
	os.Mkdir(claude, 0o755)
	h := start(t, daemon.Options{
		Roots: func() []string { return []string{claude, codex} },
		Poll:  50 * time.Millisecond,
	}, 0)
	h.waitCycles(1, time.Second)
	if w := h.watcher(0); len(w.roots) != 1 {
		t.Fatalf("first watcher roots = %v", w.roots)
	}
	os.Mkdir(codex, 0o755)
	h.waitCycles(2, 2*time.Second)
	w := h.watcher(1)
	if w == nil || len(w.roots) != 2 {
		t.Fatalf("no new watcher for the new root")
	}
	if !h.watcher(0).closed.Load() {
		t.Error("old watcher not closed")
	}
}
