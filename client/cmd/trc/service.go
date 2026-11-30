// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Aren Patel

package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/aren55555/token-rack-city/client/internal/paths"
	"github.com/aren55555/token-rack-city/client/internal/service"
)

// serviceName is the launchd label, systemd unit or scheduled task.
func serviceName() string {
	switch runtime.GOOS {
	case "darwin":
		return "io.github.aren55555.trc"
	case "windows":
		return "token-rack-city"
	}
	return "trc"
}

// passedEnv is the environment the daemon needs to find the same files as
// the command that installed it. Service managers start programs with a
// minimal environment.
var passedEnv = []string{"TRC_HOME", "XDG_CONFIG_HOME", "CLAUDE_CONFIG_DIR", "CODEX_HOME"}

// serviceExecutable returns the path the service should run: the one on
// PATH if it's this program (a package manager's symlink survives
// upgrades), else this program's own path.
func serviceExecutable() (string, error) {
	exe, err := os.Executable()
	if err != nil {
		return "", err
	}
	if strings.Contains(exe, "go-build") || strings.HasSuffix(strings.TrimSuffix(exe, ".exe"), ".test") {
		return "", errors.New(`trc is running from a temporary "go run" or test build; install it first ("go install ./cmd/trc")`)
	}
	if p, err := exec.LookPath("trc"); err == nil {
		if abs, err := filepath.Abs(p); err == nil {
			a, errA := os.Stat(abs)
			b, errB := os.Stat(exe)
			if errA == nil && errB == nil && os.SameFile(a, b) {
				exe = abs
			}
		}
	}
	// On Windows, prefer trcw.exe beside trc.exe: the same program built
	// without a console, so starting it at login flashes no window.
	if runtime.GOOS == "windows" {
		if w := filepath.Join(filepath.Dir(exe), "trcw.exe"); fileExists(w) {
			return w, nil
		}
	}
	return exe, nil
}

func fileExists(path string) bool {
	fi, err := os.Stat(path)
	return err == nil && fi.Mode().IsRegular()
}

func serviceSpec() (service.Spec, error) {
	exe, err := serviceExecutable()
	if err != nil {
		return service.Spec{}, err
	}
	home, err := paths.Home()
	if err != nil {
		return service.Spec{}, err
	}
	if home, err = filepath.Abs(home); err != nil {
		return service.Spec{}, err
	}
	args := []string{"daemon", "--log", filepath.Join(home, "state", "daemon.log")}
	for _, k := range passedEnv {
		if v := os.Getenv(k); v != "" {
			if abs, err := filepath.Abs(v); err == nil {
				v = abs
			}
			args = append(args, "--setenv", k+"="+v)
		}
	}
	return service.Spec{
		Name:        serviceName(),
		Description: "token-rack-city: reports AI coding-tool token usage to your leaderboards",
		Exe:         exe,
		Args:        args,
		Stderr:      filepath.Join(home, "state", "daemon.stderr"),
	}, nil
}

const serviceUsage = `usage: trc service [install | uninstall | status | stop | start]

Runs "trc daemon" in the background from login: a launchd agent on macOS,
a systemd user unit on Linux, a scheduled task on Windows. No administrator
rights needed. "stop" stops the daemon until the next login or "start",
e.g. before upgrading trc on Windows, where a running program can't be
replaced.
`

func cmdService(args []string, stdout, stderr io.Writer) error {
	sub := "status"
	if len(args) > 0 {
		sub = args[0]
	}
	fs := flag.NewFlagSet("trc service "+sub, flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() { fmt.Fprint(stderr, serviceUsage) }
	if len(args) > 1 {
		if err := fs.Parse(args[1:]); err != nil {
			return err
		}
	}
	switch sub {
	case "install":
		return installService(stdout)
	case "uninstall":
		if err := service.Uninstall(serviceName()); err != nil {
			return err
		}
		fmt.Fprintln(stdout, "Removed the background service. Push by hand with \"trc push\".")
		return nil
	case "status":
		return printDaemon(stdout, true)
	case "stop", "start":
		if ok, err := service.Installed(serviceName()); err != nil || !ok {
			return errors.Join(err, errors.New("the background service isn't installed; see \"trc service install\""))
		}
		if sub == "stop" {
			if err := service.Stop(serviceName()); err != nil {
				return err
			}
			fmt.Fprintln(stdout, "Stopped the background service. It starts again at login, or with \"trc service start\".")
			return nil
		}
		if err := service.Start(serviceName()); err != nil {
			return err
		}
		fmt.Fprintln(stdout, "Started the background service.")
		return nil
	case "-h", "-help", "--help", "help":
		fmt.Fprint(stdout, serviceUsage)
		return nil
	}
	fmt.Fprint(stderr, serviceUsage)
	return fmt.Errorf("unknown service command %q", sub)
}

func installService(stdout io.Writer) error {
	s, err := serviceSpec()
	if err != nil {
		return err
	}
	if err := service.Install(s); err != nil {
		return err
	}
	fmt.Fprintf(stdout, "Installed the background service (%s).\nIt starts at login and is running now; it pushes new usage about a minute after your tools go quiet.\n", service.Where(s.Name))
	return nil
}

// ensureService installs the service after "trc join" unless it's already
// installed or turned off. Failing to install doesn't fail the join.
func ensureService(stdout, stderr io.Writer, skip bool) {
	if skip || os.Getenv("TRC_NO_SERVICE") == "1" {
		return
	}
	if ok, err := service.Installed(serviceName()); err == nil && ok {
		return
	}
	fmt.Fprintln(stdout)
	if err := installService(stdout); err != nil {
		fmt.Fprintf(stderr, "warning: couldn't install the background service: %v\nRun \"trc push\" yourself, or try \"trc service install\" later.\n", err)
	}
}

// printDaemon describes the daemon and service. verbose adds where things
// are.
func printDaemon(w io.Writer, verbose bool) error {
	installed, err := service.Installed(serviceName())
	if err != nil {
		return err
	}
	info, running := runningDaemon()
	switch {
	case running:
		line := "Daemon: running"
		if info.PID != 0 {
			line += fmt.Sprintf(" (process %d", info.PID)
			if info.Watching != "" {
				line += ", " + info.Watching
			}
			line += ")"
		}
		if !info.LastCycle.IsZero() {
			line += ", last checked " + humanAge(now().Sub(info.LastCycle)) + " ago"
		}
		fmt.Fprintln(w, line+".")
		if info.LastError != "" {
			fmt.Fprintf(w, "  Last attempt failed: %s\n", info.LastError)
			if !info.NextRetry.IsZero() {
				fmt.Fprintf(w, "  Retrying at %s.\n", info.NextRetry.Local().Format("15:04"))
			}
		}
		if !installed {
			fmt.Fprintln(w, "  It isn't installed as a service, so it stops when you log out. \"trc service install\" runs it at login.")
		}
	case installed:
		fmt.Fprintln(w, "Daemon: installed but not running.")
		if log, err := stateFile("daemon.log"); err == nil {
			fmt.Fprintf(w, "  Its log: %s\n", log)
		}
	default:
		fmt.Fprintln(w, "Daemon: not running. \"trc service install\" runs it at login; until then, push with \"trc push\".")
	}
	if verbose {
		if installed {
			fmt.Fprintf(w, "Service: %s\n", service.Where(serviceName()))
		}
		if running && info.Log != "" {
			fmt.Fprintf(w, "Log: %s\n", info.Log)
		}
		if running && !info.Started.IsZero() {
			fmt.Fprintf(w, "Started: %s (%s)\n", info.Started.Local().Format(time.DateTime), info.Version)
		}
	}
	return nil
}
