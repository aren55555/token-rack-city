// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Aren Patel

// Package claudecode reads token usage from Claude Code's session
// transcripts: <config dir>/projects/**/*.jsonl, including subagent
// transcripts under <session>/subagents/.
//
// Only "assistant" lines carry usage, in message.usage. Claude Code writes one
// line per content block of a response, so the same response (same
// message.id and requestId) appears several times; resumed sessions also copy
// earlier lines into new files. Usage is therefore counted once per
// message.id/requestId pair through the Ledger.
package claudecode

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

// Adapter is the Claude Code source adapter.
type Adapter struct {
	// Home is the user's home directory. Defaults to os.UserHomeDir().
	Home string
	// ConfigDir overrides discovery, like Claude Code's CLAUDE_CONFIG_DIR.
	// Defaults to $CLAUDE_CONFIG_DIR.
	ConfigDir string
}

var _ source.Adapter = Adapter{}

// Tool implements source.Adapter.
func (Adapter) Tool() string { return usage.ToolClaudeCode }

// Roots returns the projects directory of $CLAUDE_CONFIG_DIR if set, and
// otherwise of every ~/.claude* profile directory (e.g. ~/.claude and
// ~/.claude-work).
func (a Adapter) Roots() []string {
	cfg := a.ConfigDir
	if cfg == "" {
		cfg = os.Getenv("CLAUDE_CONFIG_DIR")
	}
	if cfg != "" {
		return []string{filepath.Join(cfg, "projects")}
	}
	home := a.Home
	if home == "" {
		var err error
		if home, err = os.UserHomeDir(); err != nil {
			return nil
		}
	}
	dirs, _ := filepath.Glob(filepath.Join(home, ".claude*"))
	var roots []string
	for _, d := range dirs {
		p := filepath.Join(d, "projects")
		if fi, err := os.Stat(p); err == nil && fi.IsDir() {
			roots = append(roots, p)
		}
	}
	return roots
}

// Match implements source.Adapter.
func (Adapter) Match(path string) bool { return strings.HasSuffix(path, ".jsonl") }

// NewParser implements source.Adapter.
func (Adapter) NewParser(_ string, ledger source.Ledger, _ map[string]string) source.Parser {
	return parser{ledger}
}

type parser struct{ ledger source.Ledger }

// syntheticModel marks messages Claude Code generates locally (e.g. for
// interruptions or errors) rather than receiving from the API.
const syntheticModel = "<synthetic>"

var usageMarker = []byte(`"usage"`)

type line struct {
	Type      string `json:"type"`
	Timestamp string `json:"timestamp"`
	RequestID string `json:"requestId"`
	Message   *struct {
		ID    string `json:"id"`
		Model string `json:"model"`
		Usage *struct {
			InputTokens         int64 `json:"input_tokens"`
			OutputTokens        int64 `json:"output_tokens"`
			CacheReadTokens     int64 `json:"cache_read_input_tokens"`
			CacheCreationTokens int64 `json:"cache_creation_input_tokens"`
			OutputDetails       *struct {
				ThinkingTokens int64 `json:"thinking_tokens"`
			} `json:"output_tokens_details"`
		} `json:"usage"`
	} `json:"message"`
}

func (p parser) Line(b []byte) []usage.Delta {
	// Most lines are prompts, tool results and metadata; skip them without
	// decoding.
	if !bytes.Contains(b, usageMarker) {
		return nil
	}
	var l line
	if json.Unmarshal(b, &l) != nil || l.Type != "assistant" || l.Message == nil || l.Message.Usage == nil {
		return nil
	}
	m := l.Message
	if m.Model == "" || m.Model == syntheticModel {
		return nil
	}
	at, err := time.Parse(time.RFC3339Nano, l.Timestamp)
	if err != nil {
		return nil
	}
	u := m.Usage
	tokens := usage.Tokens{
		Input:      max(u.InputTokens, 0),
		Output:     max(u.OutputTokens, 0),
		CacheRead:  max(u.CacheReadTokens, 0),
		CacheWrite: max(u.CacheCreationTokens, 0),
	}
	if u.OutputDetails != nil {
		tokens.Reasoning = max(u.OutputDetails.ThinkingTokens, 0)
	}
	if m.ID != "" {
		tokens = p.ledger.Observe("claude:"+m.ID+"|"+l.RequestID, at, tokens)
	}
	if tokens.IsZero() {
		return nil
	}
	return []usage.Delta{{Tool: usage.ToolClaudeCode, Model: m.Model, Time: at, Tokens: tokens}}
}
