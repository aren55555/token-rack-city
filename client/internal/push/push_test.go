// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Aren Patel

package push

import (
	"path/filepath"
	"regexp"
	"testing"
	"time"

	"github.com/aren55555/token-rack-city/client/internal/usage"
	trcv1 "github.com/aren55555/token-rack-city/protocol/gen/go/trc/v1"
)

var h0 = time.Date(2026, 11, 27, 10, 0, 0, 0, time.UTC)

func totals() usage.Totals {
	t := usage.Totals{}
	add := func(h time.Time, model, typ string, n int64) {
		t[usage.Key{Tool: usage.ToolClaudeCode, Model: model, Type: typ, Hour: h.Unix()}] = n
	}
	add(h0, "opus", usage.Output, 50)
	add(h0, "opus", usage.Input, 10)
	add(h0, "opus", usage.Reasoning, 20)
	add(h0.Add(time.Hour), "sonnet", usage.Output, 3)
	add(h0.Add(time.Hour), "sonnet", usage.CacheRead, 0)
	add(h0.Add(-48*time.Hour), "opus", usage.Output, 7)
	return t
}

func TestRecords(t *testing.T) {
	recs := Records(totals(), time.Time{})
	if len(recs) != 3 {
		t.Fatalf("got %d hours, want 3", len(recs))
	}
	r := recs[h0.Unix()]
	if len(r.Counts) != 3 || r.Counts[0].TokenType != trcv1.TokenType_INPUT || r.Counts[2].TokenType != trcv1.TokenType_REASONING {
		t.Errorf("hour record = %v", r.Counts)
	}
	if got := recs[h0.Add(time.Hour).Unix()]; len(got.Counts) != 1 {
		t.Errorf("zero counts kept: %v", got.Counts)
	}
	if got := Records(totals(), h0); len(got) != 2 {
		t.Errorf("since filter kept %d hours, want 2", len(got))
	}
}

func TestDigestChanges(t *testing.T) {
	a := Records(totals(), time.Time{})[h0.Unix()]
	da, err := digest("m", "d", a)
	if err != nil {
		t.Fatal(err)
	}
	tot := totals()
	tot[usage.Key{Tool: usage.ToolClaudeCode, Model: "opus", Type: usage.Output, Hour: h0.Unix()}] = 51
	b := Records(tot, time.Time{})[h0.Unix()]
	db, _ := digest("m", "d", b)
	again, _ := digest("m", "d", Records(totals(), time.Time{})[h0.Unix()])
	if da == db || da != again {
		t.Errorf("digests: %s %s %s", da, db, again)
	}
}

func TestStateRoundTrip(t *testing.T) {
	path := StatePath(t.TempDir(), "Board.Example:8080")
	if filepath.Base(path) != "board.example_8080.json" {
		t.Errorf("state file name = %s", filepath.Base(path))
	}
	st, err := LoadState(path)
	if err != nil || len(st.Hours) != 0 {
		t.Fatalf("missing state = %v, %v", st, err)
	}
	st.Hours[h0.Unix()] = "abc"
	st.LastPush = h0
	if err := st.Save(path); err != nil {
		t.Fatal(err)
	}
	back, err := LoadState(path)
	if err != nil || back.Hours[h0.Unix()] != "abc" || !back.LastPush.Equal(h0) {
		t.Errorf("loaded = %+v, %v", back, err)
	}
}

func TestDeviceID(t *testing.T) {
	home := t.TempDir()
	a, err := DeviceID(home)
	if err != nil {
		t.Fatal(err)
	}
	if !regexp.MustCompile(`^[a-z2-7]{16}$`).MatchString(a) {
		t.Errorf("device ID %q", a)
	}
	if b, _ := DeviceID(home); b != a {
		t.Error("device ID changed")
	}
	if c, _ := DeviceID(t.TempDir()); c == a {
		t.Error("two installs share a device ID")
	}
}

func TestNewRequestID(t *testing.T) {
	if id := NewRequestID(); !regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`).MatchString(id) {
		t.Errorf("request ID %q isn't a UUID v4", id)
	}
}
