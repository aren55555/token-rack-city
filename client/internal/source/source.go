// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Aren Patel

// Package source defines the interface between the indexer and the
// per-tool adapters that turn a tool's local logs into usage deltas.
package source

import (
	"time"

	"github.com/aren55555/token-rack-city/client/internal/usage"
)

// Ledger is the persistent bookkeeping parsers use so that every token is
// counted exactly once, however often a log line is re-read or copied.
type Ledger interface {
	// Observe records the absolute usage of one model response, identified
	// by key, and returns the part that hasn't been counted before. Re-reading
	// the same response returns zero; a later, larger report of the same
	// response (e.g. a streaming update) returns only the increase.
	Observe(key string, at time.Time, tokens usage.Tokens) usage.Tokens

	// Advance records a session's cumulative usage and returns the increase
	// since the session's previous cumulative value. Reports that don't
	// exceed the previous total (e.g. history replayed into a resumed
	// session's file) return zero.
	Advance(session string, at time.Time, cumulative usage.Tokens, total int64) usage.Tokens
}

// Parser turns the lines of one log file into usage deltas.
type Parser interface {
	// Line parses one complete line, without its trailing newline.
	Line(line []byte) []usage.Delta
}

// Adapter knows where one tool keeps its logs and how to parse them.
type Adapter interface {
	// Tool returns the tool identifier, e.g. usage.ToolClaudeCode.
	Tool() string
	// Roots returns the directories to search for log files. Missing
	// directories are skipped.
	Roots() []string
	// Match reports whether a file under a root is a log file to read.
	Match(path string) bool
	// NewParser returns a parser for one file. meta is persisted with the
	// file's read position, so a parser can keep context (such as the
	// current model) across incremental reads of the same file.
	NewParser(path string, ledger Ledger, meta map[string]string) Parser
}
