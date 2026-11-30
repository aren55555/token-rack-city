// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Aren Patel

package service

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"
)

func plistPath(name string) string {
	home, err := os.UserHomeDir()
	if err != nil {
		home = "~"
	}
	return filepath.Join(home, "Library", "LaunchAgents", name+".plist")
}

func where(name string) string { return plistPath(name) }

func domain() string { return fmt.Sprintf("gui/%d", os.Getuid()) }

func launchctl(args ...string) error {
	out, err := command("launchctl", args...)
	if err != nil {
		return fmt.Errorf("launchctl %s: %v: %s", strings.Join(args, " "), err, strings.TrimSpace(string(out)))
	}
	return nil
}

func install(s Spec) error {
	path := plistPath(s.Name)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(path, LaunchdPlist(s), 0o644); err != nil {
		return err
	}
	// Replace a loaded copy. Unloading finishes asynchronously, so retry
	// loading briefly.
	launchctl("bootout", domain()+"/"+s.Name)
	var err error
	for range 20 {
		if err = launchctl("bootstrap", domain(), path); err == nil {
			return nil
		}
		time.Sleep(250 * time.Millisecond)
	}
	return err
}

func uninstall(name string) error {
	path := plistPath(name)
	if _, err := os.Stat(path); errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	launchctl("bootout", domain()+"/"+name) // fails if it isn't loaded
	if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}

func installed(name string) (bool, error) {
	_, err := os.Stat(plistPath(name))
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	return err == nil, err
}

// stop sends SIGTERM; the daemon then exits successfully, which KeepAlive
// (SuccessfulExit false) doesn't restart.
func stop(name string) error { return launchctl("kill", "SIGTERM", domain()+"/"+name) }

func start(name string) error { return launchctl("kickstart", domain()+"/"+name) }
