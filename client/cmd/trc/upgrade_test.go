// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Aren Patel

package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestExeWatch(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "trc")
	os.WriteFile(path, []byte("v1"), 0o755)
	w, err := watchExe(path)
	if err != nil {
		t.Fatal(err)
	}
	if w.changed() {
		t.Error("changed before anything happened")
	}
	os.Remove(path) // mid-upgrade
	if w.changed() {
		t.Error("a missing file counts as a change")
	}
	// Package managers write the new version beside the old and rename it
	// into place.
	os.WriteFile(path+".new", []byte("v2"), 0o755)
	if err := os.Rename(path+".new", path); err != nil {
		t.Fatal(err)
	}
	if !w.changed() {
		t.Error("replacing the file isn't a change")
	}
}

func TestDaemonRestartsAfterUpgrade(t *testing.T) {
	if !canReexec {
		t.Skip("upgrades stop the daemon first on this system")
	}
	home := fixtureEnv(t)
	exe := filepath.Join(t.TempDir(), "trc")
	os.WriteFile(exe, []byte("v1"), 0o755)
	oldEvery, oldExe := exeCheckEvery, daemonExe
	exeCheckEvery = 20 * time.Millisecond
	daemonExe = func() (string, error) { return exe, nil }
	t.Cleanup(func() { exeCheckEvery, daemonExe = oldEvery, oldExe })

	done := make(chan error, 1)
	go func() {
		done <- run(context.Background(), []string{"daemon", "--quiet", "50ms"}, nil, os.Stdout, os.Stderr)
	}()
	waitDaemon(t, home, nil)

	os.WriteFile(exe+".new", []byte("v2"), 0o755)
	os.Rename(exe+".new", exe)
	select {
	case err := <-done:
		if !errors.Is(err, errUpgraded) {
			t.Fatalf("daemon returned %v, want errUpgraded", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the daemon didn't notice the upgrade")
	}
	if _, err := os.Stat(filepath.Join(home, "state", "daemon.json")); !errors.Is(err, os.ErrNotExist) {
		t.Error("daemon.json left behind; the new version would find stale status")
	}
}
