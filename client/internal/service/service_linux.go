// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Aren Patel

package service

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

func unitPath(name string) string {
	dir := os.Getenv("XDG_CONFIG_HOME")
	if dir == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			home = "~"
		}
		dir = filepath.Join(home, ".config")
	}
	return filepath.Join(dir, "systemd", "user", name+".service")
}

func where(name string) string { return unitPath(name) }

func systemctl(args ...string) error {
	args = append([]string{"--user"}, args...)
	out, err := command("systemctl", args...)
	if errors.Is(err, exec.ErrNotFound) {
		return ErrUnsupported
	}
	if err != nil {
		return fmt.Errorf("systemctl %s: %v: %s", strings.Join(args, " "), err, strings.TrimSpace(string(out)))
	}
	return nil
}

func install(s Spec) error {
	// Without a user manager (some containers, WSL without systemd) there's
	// nothing to install into.
	if err := systemctl("show-environment"); err != nil {
		if errors.Is(err, ErrUnsupported) {
			return err
		}
		return fmt.Errorf("%w (%v)", ErrUnsupported, err)
	}
	path := unitPath(s.Name)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(path, SystemdUnit(s), 0o644); err != nil {
		return err
	}
	unit := s.Name + ".service"
	for _, args := range [][]string{{"daemon-reload"}, {"enable", unit}, {"restart", unit}} {
		if err := systemctl(args...); err != nil {
			return err
		}
	}
	return nil
}

func uninstall(name string) error {
	path := unitPath(name)
	if _, err := os.Stat(path); errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	systemctl("disable", "--now", name+".service") // fails without a user manager
	if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	systemctl("daemon-reload")
	return nil
}

func installed(name string) (bool, error) {
	_, err := os.Stat(unitPath(name))
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	return err == nil, err
}

func stop(name string) error { return systemctl("stop", name+".service") }

func start(name string) error { return systemctl("start", name+".service") }
