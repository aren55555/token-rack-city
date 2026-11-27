// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Aren Patel

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aren55555/token-rack-city/client/internal/buildinfo"
)

func runTRC(t *testing.T, args ...string) (string, string, error) {
	t.Helper()
	var out, errOut bytes.Buffer
	err := run(context.Background(), args, strings.NewReader(""), &out, &errOut)
	return out.String(), errOut.String(), err
}

// The AGPL Section 7(b) terms require the attribution in --version output.
func TestVersionIncludesAttribution(t *testing.T) {
	for _, arg := range []string{"version", "--version"} {
		out, _, err := runTRC(t, arg)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(out, buildinfo.Attribution) {
			t.Errorf("%s output lacks the attribution:\n%s", arg, out)
		}
	}
}

func fixtureEnv(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("TRC_HOME", home)
	t.Setenv("CLAUDE_CONFIG_DIR", filepath.Join("..", "..", "internal", "source", "claudecode", "testdata"))
	t.Setenv("CODEX_HOME", filepath.Join("..", "..", "internal", "source", "codex", "testdata"))
	return home
}

func TestStatusOnFixtures(t *testing.T) {
	home := fixtureEnv(t)
	out, errOut, err := runTRC(t, "status")
	if err != nil {
		t.Fatalf("status: %v\n%s", err, errOut)
	}
	for _, want := range []string{"Scanned 4 log files", "claude-code", "claude-opus-5-5", "codex", "gpt-5.1-codex-mini"} {
		if !strings.Contains(out, want) {
			t.Errorf("status output lacks %q:\n%s", want, out)
		}
	}
	if _, err := os.Stat(filepath.Join(home, "state", "usage.json")); err != nil {
		t.Errorf("state not saved: %v", err)
	}
	out, _, _ = runTRC(t, "status")
	if !strings.Contains(out, "(0 with new data") {
		t.Errorf("second status re-read files:\n%s", out)
	}
}

func TestStatusJSON(t *testing.T) {
	fixtureEnv(t)
	out, _, err := runTRC(t, "status", "--json")
	if err != nil {
		t.Fatal(err)
	}
	var rows []jsonRow
	if err := json.Unmarshal([]byte(out), &rows); err != nil {
		t.Fatalf("invalid JSON: %v\n%s", err, out)
	}
	var output int64
	for _, r := range rows {
		if r.Type == "output" {
			output += r.Count
		}
	}
	// Claude Code fixture: 50+7+4+3; Codex fixture: 200+60+40.
	if output != 64+300 {
		t.Errorf("total output = %d, want %d", output, 64+300)
	}
}

func TestUnknownCommand(t *testing.T) {
	if _, _, err := runTRC(t, "frobnicate"); err == nil {
		t.Error("unknown command succeeded")
	}
}

func TestHumanCount(t *testing.T) {
	for n, want := range map[int64]string{0: "-", 999: "999", 1000: "1K", 1500: "1.5K", 2_400_000: "2.4M", 3_000_000_000: "3B"} {
		if got := humanCount(n); got != want {
			t.Errorf("humanCount(%d) = %q, want %q", n, got, want)
		}
	}
}
