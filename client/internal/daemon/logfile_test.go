// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Aren Patel

package daemon_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aren55555/token-rack-city/client/internal/daemon"
)

func TestLogFileRotates(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state", "daemon.log")
	l, err := daemon.OpenLog(path, 100)
	if err != nil {
		t.Fatal(err)
	}
	line := strings.Repeat("x", 39) + "\n" // 40 bytes
	for range 7 {
		if _, err := l.Write([]byte(line)); err != nil {
			t.Fatal(err)
		}
	}
	l.Close()
	cur, _ := os.ReadFile(path)
	old, _ := os.ReadFile(path + ".1")
	if len(cur) > 100 || len(old) > 100 || len(cur)+len(old) < 120 {
		t.Errorf("sizes %d and %d; want each ≤ 100 holding the newest lines", len(cur), len(old))
	}

	// Reopening appends and keeps counting from the existing size.
	l, _ = daemon.OpenLog(path, 100)
	l.Write([]byte(line))
	l.Write([]byte(line))
	l.Close()
	if cur, _ := os.ReadFile(path); len(cur) > 100 {
		t.Errorf("log grew to %d bytes after reopening", len(cur))
	}
}
