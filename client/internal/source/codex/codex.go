// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Aren Patel

// Package codex reads token usage from Codex CLI session "rollout" files:
// $CODEX_HOME/sessions/YYYY/MM/DD/rollout-<timestamp>-<uuid>.jsonl, which may
// be zstd-compressed (.jsonl.zst). CODEX_HOME defaults to ~/.codex.
//
// Relevant lines:
//   - session_meta: payload.id is the session ID.
//   - turn_context: payload.model is the model for the following turns.
//   - event_msg with payload.type "token_count": payload.info holds
//     total_token_usage (cumulative for the session) and last_token_usage
//     (the latest response). payload.info may be null.
//
// Usage is counted from increases in the session's cumulative total, so
// events replayed into a resumed session's file are not counted twice.
//
// These field paths come from community documentation of the format, which
// has changed between Codex releases; see docs/DESIGN.md.
package codex

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/aren55555/token-rack-city/client/internal/source"
	"github.com/aren55555/token-rack-city/client/internal/usage"
)

// Adapter is the Codex source adapter.
type Adapter struct {
	// Home is the Codex home directory. Defaults to $CODEX_HOME, then ~/.codex.
	Home string
}

var _ source.Adapter = Adapter{}

// Tool implements source.Adapter.
func (Adapter) Tool() string { return usage.ToolCodex }

// Roots implements source.Adapter.
func (a Adapter) Roots() []string {
	home := a.Home
	if home == "" {
		home = os.Getenv("CODEX_HOME")
	}
	if home == "" {
		h, err := os.UserHomeDir()
		if err != nil {
			return nil
		}
		home = filepath.Join(h, ".codex")
	}
	return []string{filepath.Join(home, "sessions"), filepath.Join(home, "archived_sessions")}
}

// Match implements source.Adapter.
func (Adapter) Match(path string) bool {
	base := filepath.Base(path)
	return strings.HasPrefix(base, "rollout-") &&
		(strings.HasSuffix(base, ".jsonl") || strings.HasSuffix(base, ".jsonl.zst"))
}

// Meta keys persisted per file.
const (
	metaSession = "session"
	metaModel   = "model"
)

// UnknownModel is reported when a token_count event precedes any
// turn_context line.
const UnknownModel = "unknown"

// NewParser implements source.Adapter.
func (Adapter) NewParser(path string, ledger source.Ledger, meta map[string]string) source.Parser {
	return &parser{path: path, ledger: ledger, meta: meta}
}

type parser struct {
	path   string
	ledger source.Ledger
	meta   map[string]string
}

var markers = [][]byte{[]byte(`"token_count"`), []byte(`"turn_context"`), []byte(`"session_meta"`)}

type line struct {
	Timestamp string          `json:"timestamp"`
	Type      string          `json:"type"`
	Payload   json.RawMessage `json:"payload"`
}

type tokenUsage struct {
	InputTokens           int64 `json:"input_tokens"`
	CachedInputTokens     int64 `json:"cached_input_tokens"`
	OutputTokens          int64 `json:"output_tokens"`
	ReasoningOutputTokens int64 `json:"reasoning_output_tokens"`
	TotalTokens           int64 `json:"total_tokens"`
}

// tokens converts OpenAI-style counts, where input includes cached input and
// output includes reasoning, to trc's token types.
func (u tokenUsage) tokens() usage.Tokens {
	cached := max(u.CachedInputTokens, 0)
	return usage.Tokens{
		Input:     max(u.InputTokens-cached, 0),
		CacheRead: cached,
		Output:    max(u.OutputTokens, 0),
		Reasoning: max(u.ReasoningOutputTokens, 0),
	}
}

func (u tokenUsage) total() int64 {
	if u.TotalTokens > 0 {
		return u.TotalTokens
	}
	return u.InputTokens + u.OutputTokens
}

type payload struct {
	Type  string `json:"type"`
	ID    string `json:"id"`
	Model string `json:"model"`
	Info  *struct {
		Total *tokenUsage `json:"total_token_usage"`
		Last  *tokenUsage `json:"last_token_usage"`
	} `json:"info"`
}

func (p *parser) Line(b []byte) []usage.Delta {
	relevant := false
	for _, m := range markers {
		if bytes.Contains(b, m) {
			relevant = true
			break
		}
	}
	if !relevant {
		return nil
	}
	var l line
	if json.Unmarshal(b, &l) != nil {
		return nil
	}
	var pl payload
	if len(l.Payload) > 0 && json.Unmarshal(l.Payload, &pl) != nil {
		return nil
	}
	switch {
	case l.Type == "session_meta":
		if pl.ID != "" {
			p.meta[metaSession] = pl.ID
		}
		return nil
	case l.Type == "turn_context":
		if pl.Model != "" {
			p.meta[metaModel] = pl.Model
		}
		return nil
	case pl.Type != "token_count" || pl.Info == nil:
		return nil
	}
	at, err := time.Parse(time.RFC3339Nano, l.Timestamp)
	if err != nil {
		return nil
	}
	var tokens usage.Tokens
	switch {
	case pl.Info.Total != nil:
		session := p.meta[metaSession]
		if session == "" {
			session = "file:" + p.path
		}
		tokens = p.ledger.Advance("codex:"+session, at, pl.Info.Total.tokens(), pl.Info.Total.total())
	case pl.Info.Last != nil:
		tokens = pl.Info.Last.tokens()
	}
	if tokens.IsZero() {
		return nil
	}
	model := p.meta[metaModel]
	if model == "" {
		model = UnknownModel
	}
	return []usage.Delta{{Tool: usage.ToolCodex, Model: model, Time: at, Tokens: tokens}}
}
