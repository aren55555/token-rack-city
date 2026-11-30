// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Aren Patel

package service

import (
	"fmt"
	"os"
	"os/user"
	"path/filepath"
	"strings"
)

func where(name string) string { return `Task Scheduler, task "` + name + `"` }

func schtasks(args ...string) error {
	out, err := command("schtasks", args...)
	if err != nil {
		return fmt.Errorf("schtasks %s: %v: %s", strings.Join(args, " "), err, strings.TrimSpace(string(out)))
	}
	return nil
}

func install(s Spec) error {
	u, err := user.Current()
	if err != nil {
		return err
	}
	dir, err := os.MkdirTemp("", "trc-task")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	xmlPath := filepath.Join(dir, "task.xml")
	if err := os.WriteFile(xmlPath, TaskXML(s, u.Username), 0o600); err != nil {
		return err
	}
	schtasks("/End", "/TN", s.Name) // stop a running copy; fails if none
	if err := schtasks("/Create", "/TN", s.Name, "/XML", xmlPath, "/F"); err != nil {
		return err
	}
	// The logon trigger starts it at the next logon; start it now too.
	return schtasks("/Run", "/TN", s.Name)
}

func uninstall(name string) error {
	if ok, _ := installed(name); !ok {
		return nil
	}
	schtasks("/End", "/TN", name)
	return schtasks("/Delete", "/TN", name, "/F")
}

func installed(name string) (bool, error) {
	// Query fails both for a missing task and for other errors; schtasks
	// doesn't distinguish them in its exit code.
	_, err := command("schtasks", "/Query", "/TN", name)
	return err == nil, nil
}

func stop(name string) error { return schtasks("/End", "/TN", name) }

func start(name string) error { return schtasks("/Run", "/TN", name) }
