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
