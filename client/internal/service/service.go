// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Aren Patel

// Package service installs trc's daemon to start at login: a launchd agent
// on macOS, a systemd user unit on Linux and a scheduled task at logon on
// Windows. None of these need administrator rights.
package service

import (
	"errors"
	"os/exec"
)

// ErrUnsupported reports that this system has no supported service
// manager.
var ErrUnsupported = errors.New("no supported service manager on this system; start \"trc daemon\" from your own login scripts")

// Spec describes the service.
type Spec struct {
	// Name is the launchd label, systemd unit name (without ".service") or
	// task name.
	Name        string
	Description string
	// Exe is the program's absolute path, and Args its arguments.
	Exe  string
	Args []string
	// Stderr is where launchd writes the program's standard error, which
	// holds crash reports. systemd sends it to the journal instead.
	Stderr string
}

// Install writes the service definition, replacing any earlier one, and
// starts it.
func Install(s Spec) error { return install(s) }

// Uninstall stops the service and removes its definition. It's not an
// error if the service isn't installed.
func Uninstall(name string) error { return uninstall(name) }

// Installed reports whether the service is installed.
func Installed(name string) (bool, error) { return installed(name) }

// Where returns where the service is defined, for messages: a file path,
// or the task's name.
func Where(name string) string { return where(name) }

// Stop stops the installed service's program without uninstalling it, e.g.
// so a package manager can replace it. It starts again at next login, or
// with Start.
func Stop(name string) error { return stop(name) }

// Start starts the installed service's program if it isn't running.
func Start(name string) error { return start(name) }

// command runs a service-manager command; tests replace it.
var command = func(name string, args ...string) ([]byte, error) {
	return exec.Command(name, args...).CombinedOutput()
}
