// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Aren Patel

package flock_test

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/aren55555/token-rack-city/client/internal/flock"
)

func TestLockExcludes(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state", "lock")
	l, err := flock.TryLock(path)
	if err != nil {
		t.Fatal(err)
	}
	// Locks are per open file, so a second open in the same process
	// conflicts too, as another process would.
	if _, err := flock.TryLock(path); !errors.Is(err, flock.ErrLocked) {
		t.Fatalf("second TryLock = %v, want ErrLocked", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	waited := false
	if _, err := flock.Wait(ctx, path, func() { waited = true }); !errors.Is(err, context.DeadlineExceeded) || !waited {
		t.Fatalf("Wait on a held lock = %v (waited %v)", err, waited)
	}

	go func() {
		time.Sleep(200 * time.Millisecond)
		l.Unlock()
	}()
	l2, err := flock.Wait(context.Background(), path, nil)
	if err != nil {
		t.Fatalf("Wait after unlock: %v", err)
	}
	l2.Unlock()
	l2.Unlock() // harmless
}

// TestLockAcrossProcesses runs a child process that tries the lock this
// process holds.
func TestLockAcrossProcesses(t *testing.T) {
	if p := os.Getenv("FLOCK_CHILD"); p != "" {
		if _, err := flock.TryLock(p); errors.Is(err, flock.ErrLocked) {
			os.Exit(3)
		}
		os.Exit(0)
	}
	path := filepath.Join(t.TempDir(), "lock")
	l, err := flock.TryLock(path)
	if err != nil {
		t.Fatal(err)
	}
	child := func() int {
		cmd := exec.Command(os.Args[0], "-test.run=^TestLockAcrossProcesses$")
		cmd.Env = append(os.Environ(), "FLOCK_CHILD="+path)
		err := cmd.Run()
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			return ee.ExitCode()
		}
		if err != nil {
			t.Fatal(err)
		}
		return 0
	}
	if code := child(); code != 3 {
		t.Errorf("child while held exited %d, want 3 (locked)", code)
	}
	l.Unlock()
	if code := child(); code != 0 {
		t.Errorf("child after unlock exited %d, want 0", code)
	}
	// The lock file stays readable while locked (Windows locks byte ranges).
	l, _ = flock.TryLock(path)
	defer l.Unlock()
	if _, err := os.ReadFile(path); err != nil {
		t.Errorf("reading a locked file: %v", err)
	}
}
