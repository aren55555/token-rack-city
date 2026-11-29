// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Aren Patel

// Package watch tells the daemon when the tools' log directories may have
// changed, using the operating system's file-change events: inotify on
// Linux, kqueue on macOS and ReadDirectoryChangesW on Windows.
//
// A Watcher only says "something changed"; the indexer finds out what by
// comparing sizes and modification times. Events can be missed (a full
// event queue, a directory created between a walk and a watch), so the
// daemon also polls with Snapshot.
package watch

import (
	"errors"
	"hash/fnv"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
)

// ErrUnsupported reports that this operating system has no watcher; the
// daemon polls instead.
var ErrUnsupported = errors.New("file-change events aren't supported on this system")

// Watcher reports changes under a set of root directories.
type Watcher interface {
	// Changes receives a value after one or more changes. Changes are
	// coalesced: a burst of writes may produce a single value.
	Changes() <-chan struct{}
	// Refresh brings the watched set up to date after the tree changed.
	Refresh()
	// Complete reports whether every directory and active file is watched.
	// When it's false (too many to watch), the daemon polls more often.
	Complete() bool
	// Kind names the mechanism, for status output.
	Kind() string
	// Close stops watching.
	Close() error
}

// New watches roots and everything below them. Roots that don't exist are
// skipped; the caller creates a new Watcher when the set of existing roots
// changes.
func New(roots []string) (Watcher, error) { return newWatcher(Existing(roots)) }

// Existing returns the roots that exist and are directories.
func Existing(roots []string) []string {
	var out []string
	for _, r := range roots {
		if fi, err := os.Stat(r); err == nil && fi.IsDir() {
			out = append(out, r)
		}
	}
	return out
}

// Snapshot fingerprints every file under roots by path, size and
// modification time. Two equal snapshots mean nothing changed.
func Snapshot(roots []string) uint64 {
	h := fnv.New64a()
	for _, root := range roots {
		filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return nil
			}
			fi, err := d.Info()
			if err != nil {
				return nil
			}
			h.Write([]byte(path))
			h.Write([]byte{0})
			h.Write(strconv.AppendInt(nil, fi.Size(), 10))
			h.Write([]byte{0})
			h.Write(strconv.AppendInt(nil, fi.ModTime().UnixNano(), 10))
			h.Write([]byte{0})
			return nil
		})
	}
	return h.Sum64()
}

// notifier coalesces change signals into a channel with room for one.
type notifier chan struct{}

func newNotifier() notifier { return make(notifier, 1) }

func (n notifier) notify() {
	select {
	case n <- struct{}{}:
	default:
	}
}
