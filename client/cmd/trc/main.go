// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Aren Patel

// Command trc collects AI coding-tool token usage and reports it to the
// token-rack-city leaderboards you've joined.
package main

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"slices"
	"strings"
	"syscall"
	"text/tabwriter"
	"time"

	"github.com/aren55555/token-rack-city/client/internal/buildinfo"
	"github.com/aren55555/token-rack-city/client/internal/index"
	"github.com/aren55555/token-rack-city/client/internal/keystore"
	"github.com/aren55555/token-rack-city/client/internal/scrub"
	"github.com/aren55555/token-rack-city/client/internal/source"
	"github.com/aren55555/token-rack-city/client/internal/source/claudecode"
	"github.com/aren55555/token-rack-city/client/internal/source/codex"
	"github.com/aren55555/token-rack-city/client/internal/usage"
)

const usageText = `trc collects AI coding-tool token usage for token-rack-city leaderboards.

Usage:
  trc <command> [flags]

Commands:
  init           Set up this machine: create or import your identity
  join <url>     Join a leaderboard with an invite URL
  push           Send new usage to your leaderboards
  daemon         Watch your tools' logs and push automatically (foreground)
  service        Install or remove the daemon as a login service
  status         Show collected usage and your leaderboards
  open           Open a leaderboard in your browser, signed in
  members        List a leaderboard's members
  leave          Leave a leaderboard
  key            Show, rotate, export, import, send or receive your identity key
  admin          Owner commands: invites and removing members
  version        Show version information
  debug scrub    Reduce a log file to the fields trc reads, for test fixtures

Run "trc <command> -h" for a command's flags.
`

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	err := run(ctx, os.Args[1:], os.Stdin, os.Stdout, os.Stderr)
	if errors.Is(err, errUpgraded) {
		stop()
		err = reexec() // only returns on failure
	}
	if err != nil {
		if !errors.Is(err, flag.ErrHelp) {
			fmt.Fprintln(os.Stderr, "trc:", err)
		}
		os.Exit(2)
	}
}

func run(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer) error {
	if len(args) == 0 {
		fmt.Fprint(stderr, usageText)
		return flag.ErrHelp
	}
	if needsLock(args) {
		l, err := lockState(ctx, stderr)
		if err != nil {
			return err
		}
		defer l.Unlock()
	}
	switch args[0] {
	case "init":
		return cmdInit(args[1:], stdin, stdout, stderr)
	case "key":
		return cmdKey(ctx, args[1:], stdin, stdout, stderr)
	case "join":
		return cmdJoin(ctx, args[1:], stdin, stdout, stderr)
	case "push":
		return cmdPush(ctx, args[1:], stdout, stderr)
	case "daemon":
		return cmdDaemon(ctx, args[1:], stdout, stderr)
	case "service":
		return cmdService(args[1:], stdout, stderr)
	case "leave":
		return cmdLeave(ctx, args[1:], stdout, stderr)
	case "members":
		return cmdMembers(ctx, args[1:], stdout, stderr)
	case "open":
		return cmdOpen(ctx, args[1:], stdout, stderr)
	case "admin":
		return cmdAdmin(ctx, args[1:], stdout, stderr)
	case "status":
		return cmdStatus(ctx, args[1:], stdout, stderr)
	case "version", "-version", "--version", "-v":
		fmt.Fprintln(stdout, buildinfo.String("trc"))
		fmt.Fprintln(stdout, buildinfo.Attribution)
		return nil
	case "debug":
		return cmdDebug(args[1:], stdout, stderr)
	case "help", "-h", "-help", "--help":
		fmt.Fprint(stdout, usageText)
		return nil
	}
	fmt.Fprint(stderr, usageText)
	return fmt.Errorf("unknown command %q", args[0])
}

func adapters() []source.Adapter {
	return []source.Adapter{claudecode.Adapter{}, codex.Adapter{}}
}

func cmdStatus(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("trc status", flag.ContinueOnError)
	fs.SetOutput(stderr)
	asJSON := fs.Bool("json", false, "print collected usage as JSON")
	if err := fs.Parse(args); err != nil {
		return err
	}
	start := time.Now()
	st, stats, err := collect(ctx)
	if err != nil {
		return err
	}
	for _, e := range stats.Errors {
		fmt.Fprintln(stderr, "warning:", e)
	}
	if *asJSON {
		return printJSON(stdout, st.Totals())
	}
	fmt.Fprintln(stdout, buildinfo.String("trc"))
	if err := printIdentityLine(stdout); err != nil {
		return err
	}
	if err := printBoards(stdout); err != nil {
		return err
	}
	if err := printDaemon(stdout, false); err != nil {
		return err
	}
	fmt.Fprintln(stdout)
	printStatus(stdout, st.Totals(), stats, time.Since(start), time.Now())
	return nil
}

func printIdentityLine(w io.Writer) error {
	id, _, err := loadIdentity()
	switch {
	case errors.Is(err, keystore.ErrNoIdentity):
		fmt.Fprintln(w, `No identity yet. Run "trc init" to create one.`)
		return nil
	case err != nil:
		return err
	}
	fmt.Fprintf(w, "Identity %s, key %s\n", id.ID(), id.KeyID())
	if warn := rotationWarning(id, now()); warn != "" {
		fmt.Fprintln(w, warn)
	}
	return nil
}

var periods = []struct {
	label string
	d     time.Duration // zero means all time
}{
	{"24H", 24 * time.Hour},
	{"7D", 7 * 24 * time.Hour},
	{"30D", 30 * 24 * time.Hour},
	{"ALL", 0},
}

func printStatus(w io.Writer, totals usage.Totals, stats index.Stats, took time.Duration, now time.Time) {
	fmt.Fprintf(w, "Scanned %d log files (%d with new data, %s) in %s.\n\n",
		stats.Files, stats.Read, humanBytes(stats.Bytes), took.Round(time.Millisecond))
	if len(totals) == 0 {
		fmt.Fprintln(w, "No usage collected yet. trc reads Claude Code (~/.claude*/projects) and Codex ($CODEX_HOME/sessions).")
		return
	}

	sums := make([]map[usage.Series]usage.Tokens, len(periods))
	for i, win := range periods {
		var since time.Time
		if win.d > 0 {
			since = now.Add(-win.d)
		}
		sums[i] = totals.Sum(since)
	}
	all := sums[len(sums)-1]

	fmt.Fprintln(w, "Output tokens")
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', tabwriter.AlignRight)
	fmt.Fprint(tw, "TOOL\tMODEL\t")
	for _, win := range periods {
		fmt.Fprintf(tw, "%s\t", win.label)
	}
	fmt.Fprintln(tw)
	for _, s := range usage.SortedSeries(all) {
		fmt.Fprintf(tw, "%s\t%s\t", s.Tool, s.Model)
		for i := range periods {
			fmt.Fprintf(tw, "%s\t", humanCount(sums[i][s].Output))
		}
		fmt.Fprintln(tw)
	}
	tw.Flush()

	fmt.Fprintln(w, "\nAll token types, last 7 days")
	week := sums[1]
	tw = tabwriter.NewWriter(w, 0, 0, 2, ' ', tabwriter.AlignRight)
	fmt.Fprintln(tw, "TOOL\tMODEL\tINPUT\tOUTPUT\tCACHE READ\tCACHE WRITE\t(REASONING)\t")
	for _, s := range usage.SortedSeries(week) {
		t := week[s]
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\t%s\t\n", s.Tool, s.Model,
			humanCount(t.Input), humanCount(t.Output), humanCount(t.CacheRead),
			humanCount(t.CacheWrite), humanCount(t.Reasoning))
	}
	tw.Flush()
	fmt.Fprintln(w, "\nReasoning is included in output. ALL covers everything trc has seen, which can predate your current logs.")
}

type jsonRow struct {
	Tool  string `json:"tool"`
	Model string `json:"model"`
	Type  string `json:"token_type"`
	Hour  string `json:"hour"`
	Count int64  `json:"count"`
}

func printJSON(w io.Writer, totals usage.Totals) error {
	rows := make([]jsonRow, 0, len(totals))
	for k, n := range totals {
		rows = append(rows, jsonRow{k.Tool, k.Model, k.Type, time.Unix(k.Hour, 0).UTC().Format(time.RFC3339), n})
	}
	slices.SortFunc(rows, func(a, b jsonRow) int {
		return cmp.Or(
			cmp.Compare(a.Hour, b.Hour),
			cmp.Compare(a.Tool, b.Tool),
			cmp.Compare(a.Model, b.Model),
			cmp.Compare(a.Type, b.Type),
		)
	})
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	return enc.Encode(rows)
}

func cmdDebug(args []string, stdout, stderr io.Writer) error {
	if len(args) == 0 || args[0] != "scrub" {
		fmt.Fprintln(stderr, "usage: trc debug scrub [file...]   (reads stdin if no files)")
		return flag.ErrHelp
	}
	files := args[1:]
	if len(files) == 0 {
		return scrub.Stream(stdout, os.Stdin)
	}
	for _, name := range files {
		f, err := os.Open(name)
		if err != nil {
			return err
		}
		err = scrub.Stream(stdout, f)
		f.Close()
		if err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
	}
	return nil
}

func humanCount(n int64) string {
	switch {
	case n == 0:
		return "-"
	case n < 1_000:
		return fmt.Sprint(n)
	case n < 1_000_000:
		return trimZero(fmt.Sprintf("%.1f", float64(n)/1e3)) + "K"
	case n < 1_000_000_000:
		return trimZero(fmt.Sprintf("%.1f", float64(n)/1e6)) + "M"
	default:
		return trimZero(fmt.Sprintf("%.1f", float64(n)/1e9)) + "B"
	}
}

func trimZero(s string) string { return strings.TrimSuffix(s, ".0") }

func humanBytes(n int64) string {
	switch {
	case n < 1<<10:
		return fmt.Sprintf("%d B", n)
	case n < 1<<20:
		return fmt.Sprintf("%.1f KiB", float64(n)/(1<<10))
	case n < 1<<30:
		return fmt.Sprintf("%.1f MiB", float64(n)/(1<<20))
	default:
		return fmt.Sprintf("%.1f GiB", float64(n)/(1<<30))
	}
}
