// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Aren Patel

package main

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"
)

// waitDaemon waits until the daemon has published a finished cycle.
func waitDaemon(t *testing.T, home string, ok func() bool) daemonInfo {
	t.Helper()
	path := filepath.Join(home, "state", "daemon.json")
	for deadline := time.Now().Add(20 * time.Second); ; time.Sleep(50 * time.Millisecond) {
		var info daemonInfo
		if b, err := os.ReadFile(path); err == nil && json.Unmarshal(b, &info) == nil && !info.LastCycle.IsZero() {
			return info
		}
		if ok != nil && !ok() {
			t.Fatal("daemon exited")
		}
		if time.Now().After(deadline) {
			t.Fatal("daemon didn't finish a cycle")
		}
	}
}

func TestDaemonInProcess(t *testing.T) {
	home := fixtureEnv(t)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- run(ctx, []string{"daemon", "--quiet", "50ms"}, nil, os.Stdout, os.Stderr) }()
	info := waitDaemon(t, home, nil)
	if info.PID != os.Getpid() || info.Watching == "" || info.LastError != "" {
		t.Errorf("daemon.json = %+v", info)
	}
	if _, err := os.Stat(filepath.Join(home, "state", "usage.json")); err != nil {
		t.Errorf("the daemon didn't save the scan: %v", err)
	}

	out, _, err := runTRC(t, "status")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "Daemon: running (process "+strconv.Itoa(os.Getpid())) {
		t.Errorf("status doesn't show the daemon:\n%s", out)
	}
	// A second daemon exits quietly.
	if _, errOut, err := runTRC(t, "daemon"); err != nil || !strings.Contains(errOut, "already running") {
		t.Errorf("second daemon: %v, %q", err, errOut)
	}

	cancel()
	if err := <-done; err != nil {
		t.Fatalf("daemon: %v", err)
	}
	out, _, _ = runTRC(t, "status")
	if !strings.Contains(out, "Daemon: not running") {
		t.Errorf("status after stopping:\n%s", out)
	}
	if _, err := os.Stat(filepath.Join(home, "state", "daemon.json")); !errors.Is(err, os.ErrNotExist) {
		t.Error("daemon.json left behind")
	}
}

// TestDaemonFootprint checks the design's idle budget: under 15 MB of
// memory and about no CPU.
func TestDaemonFootprint(t *testing.T) {
	if testing.Short() {
		t.Skip("builds and runs the trc binary")
	}
	var measure func(pid int) (memKB int64, cpu time.Duration, err error)
	switch runtime.GOOS {
	case "darwin":
		if _, err := exec.LookPath("vmmap"); err != nil {
			t.Skip("no vmmap")
		}
		measure = measureDarwin
	case "linux":
		measure = measureLinux
	case "windows":
		measure = measureWindows
	default:
		t.Skip("no memory measurement on " + runtime.GOOS)
	}
	home := fixtureEnv(t)
	bin := filepath.Join(t.TempDir(), "trc")
	if runtime.GOOS == "windows" {
		bin += ".exe"
	}
	goTool := "go"
	if p, err := exec.LookPath(filepath.Join(runtime.GOROOT(), "bin", "go")); err == nil {
		goTool = p
	}
	if out, err := exec.Command(goTool, "build", "-o", bin, ".").CombinedOutput(); err != nil {
		t.Fatalf("build: %v\n%s", err, out)
	}
	cmd := exec.Command(bin, "daemon", "--log", filepath.Join(home, "daemon.log"))
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	exited := make(chan struct{})
	go func() { cmd.Wait(); close(exited) }()
	defer func() { cmd.Process.Kill(); <-exited }()
	alive := func() bool {
		select {
		case <-exited:
			return false
		default:
			return true
		}
	}
	waitDaemon(t, home, alive)

	time.Sleep(2 * time.Second) // settle after the startup cycle
	_, cpu0, err := measure(cmd.Process.Pid)
	if err != nil {
		t.Fatal(err)
	}
	const idle = 5 * time.Second
	time.Sleep(idle)
	mem, cpu1, err := measure(cmd.Process.Pid)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("idle: %d KiB, %v CPU in %v", mem, cpu1-cpu0, idle)
	if mem > 15*1024 {
		t.Errorf("idle daemon uses %d KiB, over the 15 MiB budget", mem)
	}
	if used := cpu1 - cpu0; used > idle/100 {
		t.Errorf("idle daemon used %v CPU in %v, over 1%%", used, idle)
	}
}

// measureDarwin returns the physical footprint, as Activity Monitor shows
// it, and the CPU time used.
func measureDarwin(pid int) (int64, time.Duration, error) {
	p := strconv.Itoa(pid)
	out, err := exec.Command("vmmap", "--summary", p).Output()
	if err != nil {
		return 0, 0, err
	}
	var mem int64 = -1
	for line := range strings.Lines(string(out)) {
		if v, ok := strings.CutPrefix(line, "Physical footprint:"); ok {
			mem = parseSize(strings.TrimSpace(v))
			break
		}
	}
	if mem < 0 {
		return 0, 0, errors.New("no physical footprint in vmmap output")
	}
	out, err = exec.Command("ps", "-o", "time=", "-p", p).Output()
	if err != nil {
		return 0, 0, err
	}
	// [[hh:]mm:]ss.cc
	var cpu time.Duration
	for _, f := range strings.Split(strings.TrimSpace(string(out)), ":") {
		v, _ := strconv.ParseFloat(f, 64)
		cpu = cpu*60 + time.Duration(v*float64(time.Second))
	}
	return mem, cpu, nil
}

// parseSize parses vmmap sizes such as "7137K" or "12.5M" into KiB.
func parseSize(s string) int64 {
	mult := 1.0
	switch {
	case strings.HasSuffix(s, "K"):
	case strings.HasSuffix(s, "M"):
		mult = 1024
	case strings.HasSuffix(s, "G"):
		mult = 1024 * 1024
	}
	v, err := strconv.ParseFloat(strings.TrimRight(s, "KMG"), 64)
	if err != nil {
		return -1
	}
	return int64(v * mult)
}

// measureLinux returns anonymous resident memory (not the shared program
// file) and the CPU time used.
func measureLinux(pid int) (int64, time.Duration, error) {
	dir := filepath.Join("/proc", strconv.Itoa(pid))
	status, err := os.ReadFile(filepath.Join(dir, "status"))
	if err != nil {
		return 0, 0, err
	}
	var mem int64 = -1
	for line := range strings.Lines(string(status)) {
		if v, ok := strings.CutPrefix(line, "RssAnon:"); ok {
			mem, _ = strconv.ParseInt(strings.TrimSuffix(strings.TrimSpace(v), " kB"), 10, 64)
		}
	}
	stat, err := os.ReadFile(filepath.Join(dir, "stat"))
	if err != nil {
		return 0, 0, err
	}
	// Fields after the parenthesized command name; utime and stime are the
	// 14th and 15th fields overall, in clock ticks (100 per second).
	rest := string(stat[strings.LastIndexByte(string(stat), ')')+2:])
	f := strings.Fields(rest)
	utime, _ := strconv.ParseInt(f[11], 10, 64)
	stime, _ := strconv.ParseInt(f[12], 10, 64)
	return mem, time.Duration(utime+stime) * 10 * time.Millisecond, nil
}
