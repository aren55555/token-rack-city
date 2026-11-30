// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Aren Patel

package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/aren55555/token-rack-city/client/internal/buildinfo"
	"github.com/aren55555/token-rack-city/client/internal/daemon"
	"github.com/aren55555/token-rack-city/client/internal/flock"
	"github.com/aren55555/token-rack-city/client/internal/keystore"
	"github.com/aren55555/token-rack-city/client/internal/paths"
	"github.com/aren55555/token-rack-city/client/internal/push"
)

// stateFile returns a path in <trc home>/state.
func stateFile(name string) (string, error) {
	h, err := paths.Home()
	if err != nil {
		return "", err
	}
	return filepath.Join(h, "state", name), nil
}

// lockState takes the lock that keeps trc processes from changing trc's
// files at the same time.
func lockState(ctx context.Context, stderr io.Writer) (*flock.Lock, error) {
	path, err := stateFile("lock")
	if err != nil {
		return nil, err
	}
	return flock.Wait(ctx, path, func() {
		fmt.Fprintln(stderr, "Waiting for another trc process (probably the daemon pushing)...")
	})
}

// needsLock reports whether a command changes trc's files. "key receive"
// locks only once the identity arrives, not while it waits.
func needsLock(args []string) bool {
	switch args[0] {
	case "init", "join", "push", "leave", "status", "members", "admin":
		return true
	case "key":
		return len(args) < 2 || args[1] != "receive"
	}
	return false
}

// daemonInfo is what a running daemon publishes in state/daemon.json.
type daemonInfo struct {
	PID     int       `json:"pid"`
	Version string    `json:"version"`
	Started time.Time `json:"started"`
	Log     string    `json:"log,omitempty"`
	daemon.Status
}

// runningDaemon reports whether a daemon holds the daemon lock, and what
// it last published.
func runningDaemon() (*daemonInfo, bool) {
	lockPath, err := stateFile("daemon.lock")
	if err != nil {
		return nil, false
	}
	l, err := flock.TryLock(lockPath)
	if err == nil {
		l.Unlock()
		return nil, false
	}
	if !errors.Is(err, flock.ErrLocked) {
		return nil, false
	}
	info := &daemonInfo{}
	if path, err := stateFile("daemon.json"); err == nil {
		if b, err := os.ReadFile(path); err == nil {
			json.Unmarshal(b, info)
		}
	}
	return info, true
}

const daemonUsage = `usage: trc daemon [flags]

Runs in the foreground: scans your tools' logs when they change and pushes
new usage to your boards. "trc service install" runs it at login.
`

func cmdDaemon(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("trc daemon", flag.ContinueOnError)
	fs.SetOutput(stderr)
	logPath := fs.String("log", "", "append the log to this file, keeping it under 2 MiB (default: standard error)")
	var setenv []string
	fs.Func("setenv", "set `NAME=value` in the environment first (repeatable); the service uses this to keep your TRC_HOME, CLAUDE_CONFIG_DIR and CODEX_HOME", func(s string) error {
		if !strings.Contains(s, "=") {
			return errors.New("want NAME=value")
		}
		setenv = append(setenv, s)
		return nil
	})
	quiet := fs.Duration("quiet", time.Minute, "after a change, wait this long without further changes before pushing")
	maxWait := fs.Duration("max-wait", 5*time.Minute, "but push at most this long after the first change")
	poll := fs.Duration("poll", time.Minute, "how often to check for changes that file events miss (5x longer when events cover everything)")
	fs.Usage = func() {
		fmt.Fprint(stderr, daemonUsage)
		fs.PrintDefaults()
	}
	if err := fs.Parse(args); err != nil {
		return err
	}
	for _, kv := range setenv {
		k, v, _ := strings.Cut(kv, "=")
		os.Setenv(k, v)
	}
	// The daemon mostly waits on files and the network. Fewer processors
	// means fewer threads, each with its own stack.
	runtime.GOMAXPROCS(min(2, runtime.NumCPU()))

	var out io.Writer = stderr
	if *logPath != "" {
		detachConsole() // started by Task Scheduler: don't keep a console window open
		lf, err := daemon.OpenLog(*logPath, 1<<20)
		if err != nil {
			return err
		}
		defer lf.Close()
		out = lf
	}
	log := slog.New(slog.NewTextHandler(out, nil))

	lockPath, err := stateFile("daemon.lock")
	if err != nil {
		return err
	}
	// Retry briefly: "trc status" takes this lock for a moment to check it.
	var l *flock.Lock
	for range 5 {
		if l, err = flock.TryLock(lockPath); !errors.Is(err, flock.ErrLocked) {
			break
		}
		time.Sleep(200 * time.Millisecond)
	}
	if errors.Is(err, flock.ErrLocked) {
		// Exit successfully, so a service manager doesn't keep retrying.
		msg := "trc daemon is already running"
		if info, ok := runningDaemon(); ok && info.PID != 0 {
			msg += fmt.Sprintf(" (process %d)", info.PID)
		}
		fmt.Fprintln(stderr, msg+".")
		log.Info(msg)
		return nil
	}
	if err != nil {
		return err
	}
	defer l.Unlock()

	infoPath, _ := stateFile("daemon.json")
	info := daemonInfo{PID: os.Getpid(), Version: buildinfo.String("trc"), Started: time.Now().UTC().Truncate(time.Second), Log: *logPath}
	defer os.Remove(infoPath)
	home, _ := paths.Home()
	log.Info("trc daemon starting", "version", info.Version, "pid", info.PID, "home", home)
	if *logPath != "" {
		fmt.Fprintf(stderr, "trc daemon running; logging to %s\n", *logPath)
	}

	// Restart with the new version when a package manager upgrades trc.
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	if canReexec {
		if path, err := daemonExe(); err == nil {
			if w, err := watchExe(path); err == nil {
				go func() {
					t := time.NewTicker(exeCheckEvery)
					defer t.Stop()
					for {
						select {
						case <-ctx.Done():
							return
						case <-t.C:
							if w.changed() {
								log.Info("trc was upgraded; restarting with the new version", "path", path)
								cancel(errUpgraded)
								return
							}
						}
					}
				}()
			}
		}
	}

	err = daemon.Run(ctx, daemon.Options{
		Roots: func() []string {
			var roots []string
			for _, a := range adapters() {
				roots = append(roots, a.Roots()...)
			}
			return roots
		},
		Cycle:    func(ctx context.Context) error { return daemonCycle(ctx, log) },
		Quiet:    *quiet,
		MaxWait:  *maxWait,
		FastPoll: *poll,
		Poll:     5 * *poll,
		Log:      log,
		OnStatus: func(s daemon.Status) {
			info.Status = s
			if b, err := json.MarshalIndent(info, "", "  "); err == nil {
				writeFileAtomic(infoPath, append(b, '\n'))
			}
		},
	})
	if errors.Is(context.Cause(ctx), errUpgraded) {
		log.Info("trc daemon stopped for the upgrade")
		return errUpgraded
	}
	log.Info("trc daemon stopped")
	return err
}

// exeCheckEvery is how often the daemon checks whether trc was upgraded,
// and daemonExe what it watches. Tests change them.
var (
	exeCheckEvery = time.Minute
	daemonExe     = exePath
)

// daemonCycle scans the logs and, if anything changed or an earlier push
// failed, pushes to every board.
func daemonCycle(ctx context.Context, log *slog.Logger) error {
	lockPath, err := stateFile("lock")
	if err != nil {
		return err
	}
	// Commands hold the lock briefly; wait for them rather than retrying a
	// minute later.
	lctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	l, err := flock.Wait(lctx, lockPath, nil)
	cancel()
	if errors.Is(err, context.DeadlineExceeded) {
		return errors.New("another trc command has been running for 30 seconds")
	}
	if err != nil {
		return err
	}
	defer l.Unlock()

	st, stats, err := collect(ctx)
	if err != nil {
		return err
	}
	for i, e := range stats.Errors {
		if i == 5 {
			log.Warn("more log files couldn't be read", "count", len(stats.Errors)-i)
			break
		}
		log.Warn("reading a log file", "err", e)
	}
	if stats.Deltas > 0 {
		log.Info("collected new usage", "files", stats.Read, "bytes", stats.Bytes)
	}

	cfg, cfgPath, err := loadConfig()
	if err != nil {
		return err
	}
	if len(cfg.Boards) == 0 {
		return nil
	}
	id, _, err := loadIdentity()
	if errors.Is(err, keystore.ErrNoIdentity) {
		return errors.New(`this machine's identity is missing; restore it with "trc key import" or "trc key receive"`)
	}
	if err != nil {
		return err
	}
	home, err := paths.Home()
	if err != nil {
		return err
	}
	device, err := push.DeviceID(home)
	if err != nil {
		return err
	}
	totals := st.Totals()
	var failed []error
	for i := range cfg.Boards {
		b := &cfg.Boards[i]
		if stats.Deltas == 0 {
			// Nothing new: push only to boards that haven't had everything.
			ps, err := push.LoadState(push.StatePath(home, b.Name))
			if err == nil && ps.LastError == "" && !ps.LastPush.IsZero() {
				continue
			}
		}
		res, err := pushOne(ctx, b, id, device, totals, home)
		if err != nil {
			log.Warn("push failed", "board", b.Name, "err", err)
			failed = append(failed, err)
			continue
		}
		log.Info("pushed", "board", b.Name, "hours", res.Sent, "old", res.Old, "rejected", res.Rejected)
	}
	if err := cfg.Save(cfgPath); err != nil { // key counts may have changed
		return err
	}
	return errors.Join(failed...)
}

// writeFileAtomic replaces path's contents so readers never see a partial
// file.
func writeFileAtomic(path string, data []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), filepath.Base(path)+".tmp*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}
