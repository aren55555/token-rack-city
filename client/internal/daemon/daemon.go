// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Aren Patel

// Package daemon decides when trc scans the tools' logs and pushes: soon
// after the tools go quiet, with retries while boards are unreachable.
//
// The daemon runs a cycle (scan and push) at startup, then waits for
// changes. File-change events say when to look; polling catches whatever
// events miss. After a change it waits for Quiet without further changes,
// but no longer than MaxWait after the first, so constant activity still
// reports regularly.
package daemon

import (
	"context"
	"errors"
	"log/slog"
	"runtime/debug"
	"slices"
	"time"

	"github.com/aren55555/token-rack-city/client/internal/watch"
)

// Options configure Run. Zero durations take the defaults.
type Options struct {
	// Roots returns the tools' log directories. It's called again on every
	// poll, so directories created later (a first Codex session) are found.
	Roots func() []string
	// Cycle scans and pushes. An error schedules a retry with backoff.
	Cycle func(ctx context.Context) error

	Quiet    time.Duration // default 60s
	MaxWait  time.Duration // default 5m
	Poll     time.Duration // poll interval when events cover everything; default 5m
	FastPoll time.Duration // poll interval otherwise; default 60s
	RetryMin time.Duration // first retry delay; default 1m
	RetryMax time.Duration // longest retry delay; default 30m

	Log *slog.Logger
	// OnStatus, if set, is called when the status changes.
	OnStatus func(Status)
	// NewWatcher defaults to watch.New.
	NewWatcher func(roots []string) (watch.Watcher, error)
}

// Status describes the daemon for "trc status".
type Status struct {
	Watching  string    `json:"watching"` // e.g. "kqueue", or "polling every 1m0s"
	LastCycle time.Time `json:"last_cycle,omitzero"`
	LastError string    `json:"last_error,omitempty"`
	NextRetry time.Time `json:"next_retry,omitzero"`
}

func (o *Options) defaults() {
	set := func(d *time.Duration, v time.Duration) {
		if *d <= 0 {
			*d = v
		}
	}
	set(&o.Quiet, time.Minute)
	set(&o.MaxWait, 5*time.Minute)
	set(&o.Poll, 5*time.Minute)
	set(&o.FastPoll, time.Minute)
	set(&o.RetryMin, time.Minute)
	set(&o.RetryMax, 30*time.Minute)
	if o.Log == nil {
		o.Log = slog.New(slog.DiscardHandler)
	}
	if o.NewWatcher == nil {
		o.NewWatcher = watch.New
	}
	if o.OnStatus == nil {
		o.OnStatus = func(Status) {}
	}
}

// Run runs until ctx is done.
func Run(ctx context.Context, o Options) error {
	o.defaults()
	d := &loop{o: o}
	defer d.closeWatcher()
	d.rewatch()

	// Run a cycle at startup.
	now := time.Now()
	d.first, d.last = now, now.Add(-o.Quiet)
	timer := time.NewTimer(0)
	defer timer.Stop()
	poll := time.NewTimer(d.pollEvery())
	defer poll.Stop()

	for {
		var events <-chan struct{}
		if d.w != nil {
			events = d.w.Changes()
		}
		select {
		case <-ctx.Done():
			return nil
		case <-events:
			d.changed(time.Now())
		case <-poll.C:
			d.poll(time.Now())
			poll.Reset(d.pollEvery())
		case <-timer.C:
			d.cycle(ctx)
		}
		if ctx.Err() != nil {
			return nil
		}
		if due, ok := d.due(); ok {
			timer.Reset(max(0, time.Until(due)))
		} else {
			timer.Stop()
		}
	}
}

type loop struct {
	o     Options
	w     watch.Watcher
	roots []string // the existing roots w watches
	snap  uint64

	first, last time.Time // first and latest change since the last cycle; zero if none
	retryAt     time.Time
	backoff     time.Duration
	status      Status
}

// due returns when the next cycle should run, if one is pending.
func (d *loop) due() (time.Time, bool) {
	if d.first.IsZero() {
		return time.Time{}, false
	}
	at := d.last.Add(d.o.Quiet)
	if limit := d.first.Add(d.o.MaxWait); limit.Before(at) {
		at = limit
	}
	if d.retryAt.After(at) {
		at = d.retryAt
	}
	return at, true
}

func (d *loop) changed(now time.Time) {
	if d.first.IsZero() {
		d.first = now
	}
	d.last = now
}

func (d *loop) cycle(ctx context.Context) {
	d.snap = watch.Snapshot(d.roots) // before scanning, so later writes differ
	d.first, d.last = time.Time{}, time.Time{}
	start := time.Now()
	err := d.o.Cycle(ctx)
	if ctx.Err() != nil {
		return
	}
	d.status.LastCycle = start
	if err != nil {
		d.backoff = min(max(d.backoff*2, d.o.RetryMin), d.o.RetryMax)
		d.retryAt = time.Now().Add(d.backoff)
		d.first, d.last = d.retryAt, d.retryAt.Add(-d.o.Quiet)
		d.status.LastError, d.status.NextRetry = err.Error(), d.retryAt
		d.o.Log.Warn("cycle failed; will retry", "err", err, "in", d.backoff)
	} else {
		d.backoff, d.retryAt = 0, time.Time{}
		d.status.LastError, d.status.NextRetry = "", time.Time{}
	}
	d.o.OnStatus(d.status)
	if d.w != nil {
		d.w.Refresh()
	}
	// Scans briefly hold the whole usage state; give that memory back.
	debug.FreeOSMemory()
}

// poll looks for new roots and for changes the events missed.
func (d *loop) poll(now time.Time) {
	if roots := watch.Existing(d.o.Roots()); !slices.Equal(roots, d.roots) {
		d.o.Log.Info("log directories changed", "roots", roots)
		d.rewatch()
		d.changed(now)
		return
	}
	if d.w != nil {
		d.w.Refresh()
	}
	if s := watch.Snapshot(d.roots); s != d.snap {
		d.snap = s
		d.changed(now)
	}
}

func (d *loop) rewatch() {
	d.closeWatcher()
	d.roots = watch.Existing(d.o.Roots())
	w, err := d.o.NewWatcher(d.roots)
	switch {
	case err == nil:
		d.w = w
		d.status.Watching = w.Kind()
		if !w.Complete() {
			d.status.Watching += " (partly) and polling every " + d.o.FastPoll.String()
		}
	case errors.Is(err, watch.ErrUnsupported):
		d.status.Watching = "polling every " + d.o.FastPoll.String()
	default:
		d.o.Log.Warn("can't watch for file changes; polling instead", "err", err)
		d.status.Watching = "polling every " + d.o.FastPoll.String()
	}
	d.o.Log.Info("watching", "how", d.status.Watching, "directories", d.roots)
	d.o.OnStatus(d.status)
}

func (d *loop) closeWatcher() {
	if d.w != nil {
		d.w.Close()
		d.w = nil
	}
}

func (d *loop) pollEvery() time.Duration {
	if d.w != nil && d.w.Complete() {
		return d.o.Poll
	}
	return d.o.FastPoll
}
