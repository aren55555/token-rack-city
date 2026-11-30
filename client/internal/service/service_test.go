// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Aren Patel

package service

import (
	"crypto/rand"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"
)

// TestInstallCommands checks what Install and Uninstall ask the service
// manager to do, without doing it.
func TestInstallCommands(t *testing.T) {
	if runtime.GOOS != "darwin" && runtime.GOOS != "linux" && runtime.GOOS != "windows" {
		t.Skip("no service manager")
	}
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	var calls []string
	queryOK := false
	old := command
	t.Cleanup(func() { command = old })
	command = func(name string, args ...string) ([]byte, error) {
		call := name + " " + strings.Join(args, " ")
		calls = append(calls, call)
		if strings.Contains(call, "/Query") && !queryOK {
			return nil, errors.New("not found")
		}
		return nil, nil
	}

	if err := Install(spec); err != nil {
		t.Fatal(err)
	}
	queryOK = true
	ok, err := Installed(spec.Name)
	if err != nil || !ok {
		t.Fatalf("Installed = %v, %v after Install", ok, err)
	}
	all := strings.Join(calls, "\n")
	want := map[string][]string{
		"darwin":  {"launchctl bootstrap gui/"},
		"linux":   {"systemctl --user daemon-reload", "systemctl --user enable " + spec.Name + ".service", "systemctl --user restart"},
		"windows": {"schtasks /Create /TN " + spec.Name, "schtasks /Run /TN " + spec.Name},
	}[runtime.GOOS]
	for _, w := range want {
		if !strings.Contains(all, w) {
			t.Errorf("Install didn't run %q; ran:\n%s", w, all)
		}
	}
	if runtime.GOOS != "windows" {
		if _, err := os.Stat(Where(spec.Name)); err != nil {
			t.Errorf("no definition at %s: %v", Where(spec.Name), err)
		}
	}

	calls = nil
	if err := Stop(spec.Name); err != nil {
		t.Fatal(err)
	}
	if err := Start(spec.Name); err != nil {
		t.Fatal(err)
	}
	stopStart := map[string][]string{
		"darwin":  {"launchctl kill SIGTERM gui/", "launchctl kickstart gui/"},
		"linux":   {"systemctl --user stop " + spec.Name, "systemctl --user start " + spec.Name},
		"windows": {"schtasks /End /TN " + spec.Name, "schtasks /Run /TN " + spec.Name},
	}[runtime.GOOS]
	for i, w := range stopStart {
		if len(calls) <= i || !strings.HasPrefix(calls[i], w) {
			t.Errorf("stop/start ran %q, want %q first", calls, w)
		}
	}

	calls = nil
	if err := Uninstall(spec.Name); err != nil {
		t.Fatal(err)
	}
	queryOK = false
	if ok, _ := Installed(spec.Name); ok {
		t.Error("still installed after Uninstall")
	}
	if len(calls) == 0 {
		t.Error("Uninstall ran nothing")
	}
}

// TestServiceHelper is the program the real service runs in
// TestRealService. It records its process ID and waits to be stopped.
func TestServiceHelper(t *testing.T) {
	if flag.NArg() != 1 {
		t.Skip("run by TestRealService")
	}
	marker := flag.Arg(0)
	os.WriteFile(marker, []byte(strconv.Itoa(os.Getpid())), 0o644)
	stop := make(chan os.Signal, 1)
	signal.Notify(stop, os.Interrupt)
	select {
	case <-stop:
	case <-time.After(2 * time.Minute):
	}
}

// TestRealService installs a real service that runs TestServiceHelper,
// then removes it. It changes the system's service manager, so it only
// runs with TRC_SERVICE_TEST=1 (set in CI).
func TestRealService(t *testing.T) {
	if os.Getenv("TRC_SERVICE_TEST") != "1" {
		t.Skip("set TRC_SERVICE_TEST=1 to install a real service")
	}
	if runtime.GOOS == "linux" {
		if _, err := command("systemctl", "--user", "show-environment"); err != nil {
			t.Skipf("no systemd user manager: %v", err)
		}
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(t.TempDir(), "started")
	s := Spec{
		Name:        "trc-test-" + rand.Text()[:8],
		Description: "token-rack-city service test",
		Exe:         exe,
		Args:        []string{"-test.run=^TestServiceHelper$", "--", marker},
	}
	if runtime.GOOS == "darwin" {
		s.Name = "io.github.aren55555." + s.Name
	}
	if err := Install(s); err != nil {
		t.Fatal(err)
	}
	removed := false
	t.Cleanup(func() {
		if !removed {
			Uninstall(s.Name)
		}
	})
	var pid int
	for deadline := time.Now().Add(30 * time.Second); pid == 0; {
		if b, err := os.ReadFile(marker); err == nil && len(b) > 0 {
			pid, _ = strconv.Atoi(string(b))
		}
		if time.Now().After(deadline) {
			t.Fatal("the service didn't start")
		}
		time.Sleep(100 * time.Millisecond)
	}
	if ok, err := Installed(s.Name); !ok || err != nil {
		t.Errorf("Installed = %v, %v", ok, err)
	}
	if err := Uninstall(s.Name); err != nil {
		t.Fatal(err)
	}
	removed = true
	if ok, _ := Installed(s.Name); ok {
		t.Error("still installed after Uninstall")
	}
	for deadline := time.Now().Add(15 * time.Second); alive(pid); {
		if time.Now().After(deadline) {
			t.Fatalf("service process %d still running after Uninstall", pid)
		}
		time.Sleep(100 * time.Millisecond)
	}
	fmt.Fprintf(os.Stderr, "service %s ran as process %d and was removed\n", s.Name, pid)
}
