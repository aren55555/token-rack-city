// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Aren Patel

package web

import (
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/aren55555/token-rack-city/protocol/discovery"
	"github.com/aren55555/token-rack-city/server/internal/buildinfo"
	"github.com/aren55555/token-rack-city/server/internal/store"
)

func handler(t *testing.T) (*Handler, string) {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "data")
	cfg := store.Config{DisplayName: "Work <Board>", WebURL: "https://board.example", LeavePolicy: store.DeleteData, DiskBudget: store.MinDiskBudget}
	if err := store.Init(dir, cfg); err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	_, code, err := st.CreateInvite(1, time.Now().Add(time.Hour), false, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	return &Handler{Store: st, Discovery: discovery.Document{GRPCTarget: "board.example:7443", TLS: true},
		Log: slog.New(slog.NewTextHandler(testLog{t}, nil)), Now: time.Now}, code
}

func get(t *testing.T, h http.Handler, path string) (int, string) {
	t.Helper()
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("GET", path, nil))
	return rec.Code, rec.Body.String()
}

func TestWellKnown(t *testing.T) {
	h, _ := handler(t)
	code, body := get(t, h, discovery.Path)
	var d discovery.Document
	if code != 200 || json.Unmarshal([]byte(body), &d) != nil || d != h.Discovery {
		t.Errorf("well-known = %d %s", code, body)
	}
}

func TestJoinPage(t *testing.T) {
	h, invite := handler(t)
	code, body := get(t, h, "/join/"+invite)
	if code != 200 || !strings.Contains(body, "trc join https://board.example/join/"+invite) {
		t.Errorf("join page = %d\n%s", code, body)
	}
	if !strings.Contains(body, "Work &lt;Board&gt;") {
		t.Error("instance name isn't escaped")
	}
	code, body = get(t, h, "/join/AAAA-BBBB-CCCC")
	if code != 404 || strings.Contains(body, "trc join") {
		t.Errorf("bad invite page = %d\n%s", code, body)
	}
}

// AGPL Section 7(b): every page carries the attribution.
func TestAttributionOnEveryPage(t *testing.T) {
	h, invite := handler(t)
	for _, path := range []string{"/", "/join/" + invite, "/join/bad"} {
		_, body := get(t, h, path)
		if !strings.Contains(body, buildinfo.Attribution) {
			t.Errorf("%s lacks the attribution", path)
		}
	}
}

func TestUnknownPath(t *testing.T) {
	h, _ := handler(t)
	if code, _ := get(t, h, "/nope"); code != 404 {
		t.Errorf("unknown path = %d", code)
	}
}

// testLog sends the handler's log to the test's.
type testLog struct{ t *testing.T }

func (l testLog) Write(b []byte) (int, error) {
	l.t.Helper()
	l.t.Log(strings.TrimSpace(string(b)))
	return len(b), nil
}

func TestInstallsForVisitor(t *testing.T) {
	for ua, first := range map[string]string{
		"Mozilla/5.0 (Windows NT 10.0; Win64; x64) Chrome/131.0":                            "Windows",
		"Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) Safari/605.1.15":                   "macOS",
		"Mozilla/5.0 (X11; Ubuntu; Linux x86_64; rv:133.0) Firefox/133.0":                   "Linux (Debian, Ubuntu)",
		"Mozilla/5.0 (X11; Fedora; Linux x86_64; rv:133.0) Firefox/133.0":                   "Linux (Fedora, RHEL)",
		"Mozilla/5.0 (iPhone; CPU iPhone OS 18_0 like Mac OS X) Version/18.0 Mobile/15E148": "macOS", // no guess: list order
	} {
		got := installs(ua)
		if len(got) != 4 || got[0].OS != first {
			t.Errorf("%q: first is %q, want %q", ua, got[0].OS, first)
		}
		open := 0
		for _, in := range got {
			if in.Open {
				open++
			}
		}
		if want := map[bool]int{true: 0, false: 1}[strings.Contains(ua, "iPhone")]; open != want {
			t.Errorf("%q: %d open", ua, open)
		}
	}
	h, invite := handler(t)
	req := httptest.NewRequest("GET", "/join/"+invite, nil)
	req.Header.Set("User-Agent", "Mozilla/5.0 (Windows NT 10.0; Win64; x64)")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if body := rec.Body.String(); !strings.Contains(body, `<details class="install" open>
    <summary>Windows</summary>`) || !strings.Contains(body, "winget install aren55555.trc") {
		t.Errorf("join page for Windows:\n%s", body)
	}
}
