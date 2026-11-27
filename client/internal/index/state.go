// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Aren Patel

package index

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"time"

	"github.com/aren55555/token-rack-city/client/internal/source"
	"github.com/aren55555/token-rack-city/client/internal/usage"
)

// stateVersion is bumped on incompatible changes to the state file.
const stateVersion = 1

// ledgerRetention is how long dedup and session entries are kept. Tools
// delete old logs (Claude Code after 30 days by default), but a resumed
// session can copy older messages into a new file, so entries are kept well
// beyond that.
const ledgerRetention = 400 * 24 * time.Hour

// State is everything trc persists about collected usage: read positions per
// log file, dedup bookkeeping, and the running totals themselves. Totals
// outlive the logs they came from.
type State struct {
	Version  int                   `json:"version"`
	Files    map[string]*FileState `json:"files"`
	Seen     map[string]seenEntry  `json:"seen"`
	Sessions map[string]session    `json:"sessions"`
	Rows     []row                 `json:"totals"`

	totals usage.Totals
}

// FileState is the read position in one log file.
type FileState struct {
	Tool    string            `json:"tool"`
	Size    int64             `json:"size"`
	ModTime time.Time         `json:"mtime"`
	Offset  int64             `json:"offset"`
	HeadLen int64             `json:"head_len"`
	Head    string            `json:"head"` // hash of the first HeadLen bytes
	Meta    map[string]string `json:"meta,omitempty"`
}

type seenEntry struct {
	Tokens usage.Tokens `json:"t"`
	Day    int32        `json:"d"`
}

type session struct {
	Tokens usage.Tokens `json:"t"`
	Total  int64        `json:"n"`
	Day    int32        `json:"d"`
}

type row struct {
	Tool  string `json:"tool"`
	Model string `json:"model"`
	Type  string `json:"type"`
	Hour  int64  `json:"hour"`
	Count int64  `json:"count"`
}

// NewState returns an empty state.
func NewState() *State {
	return &State{
		Version:  stateVersion,
		Files:    map[string]*FileState{},
		Seen:     map[string]seenEntry{},
		Sessions: map[string]session{},
		totals:   usage.Totals{},
	}
}

// Totals returns the running totals. Callers must not modify them.
func (s *State) Totals() usage.Totals { return s.totals }

var _ source.Ledger = (*State)(nil)

func dayOf(t time.Time) int32 { return int32(t.Unix() / 86400) }

// Observe implements source.Ledger.
func (s *State) Observe(key string, at time.Time, tokens usage.Tokens) usage.Tokens {
	prev, ok := s.Seen[key]
	delta := tokens
	if ok {
		delta = tokens.Sub(prev.Tokens)
		tokens = tokens.Max(prev.Tokens)
	}
	s.Seen[key] = seenEntry{Tokens: tokens, Day: max(dayOf(at), prev.Day)}
	return delta
}

// Advance implements source.Ledger.
func (s *State) Advance(key string, at time.Time, cumulative usage.Tokens, total int64) usage.Tokens {
	prev, ok := s.Sessions[key]
	if ok && total <= prev.Total {
		return usage.Tokens{}
	}
	s.Sessions[key] = session{Tokens: cumulative.Max(prev.Tokens), Total: total, Day: max(dayOf(at), prev.Day)}
	return cumulative.Sub(prev.Tokens)
}

// Load reads state from path. A missing file yields an empty state.
func Load(path string) (*State, error) {
	b, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return NewState(), nil
	}
	if err != nil {
		return nil, err
	}
	s := NewState()
	if err := json.Unmarshal(b, s); err != nil {
		return nil, fmt.Errorf("reading %s: %w", path, err)
	}
	if s.Version != stateVersion {
		return nil, fmt.Errorf("%s has unsupported version %d (want %d)", path, s.Version, stateVersion)
	}
	if s.Files == nil {
		s.Files = map[string]*FileState{}
	}
	if s.Seen == nil {
		s.Seen = map[string]seenEntry{}
	}
	if s.Sessions == nil {
		s.Sessions = map[string]session{}
	}
	for _, r := range s.Rows {
		s.totals[usage.Key{Tool: r.Tool, Model: r.Model, Type: r.Type, Hour: r.Hour}] += r.Count
	}
	s.Rows = nil
	return s, nil
}

// Save writes state to path atomically, creating parent directories, after
// dropping ledger entries older than the retention period.
func (s *State) Save(path string, now time.Time) error {
	cutoff := dayOf(now.Add(-ledgerRetention))
	for k, e := range s.Seen {
		if e.Day < cutoff {
			delete(s.Seen, k)
		}
	}
	for k, e := range s.Sessions {
		if e.Day < cutoff {
			delete(s.Sessions, k)
		}
	}
	s.Rows = make([]row, 0, len(s.totals))
	for k, n := range s.totals {
		s.Rows = append(s.Rows, row{k.Tool, k.Model, k.Type, k.Hour, n})
	}
	sort.Slice(s.Rows, func(i, j int) bool {
		a, b := s.Rows[i], s.Rows[j]
		if a.Hour != b.Hour {
			return a.Hour < b.Hour
		}
		if a.Tool != b.Tool {
			return a.Tool < b.Tool
		}
		if a.Model != b.Model {
			return a.Model < b.Model
		}
		return a.Type < b.Type
	})
	b, err := json.Marshal(s)
	s.Rows = nil
	if err != nil {
		return err
	}
	return writeFileAtomic(path, b)
}

func writeFileAtomic(path string, data []byte) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, ".tmp-"+filepath.Base(path)+"-*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	defer os.Remove(tmp) // no-op after a successful rename
	if _, err := f.Write(data); err != nil {
		f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}
