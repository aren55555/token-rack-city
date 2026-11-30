// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Aren Patel

package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/exec"
	"runtime"
	"strings"

	"github.com/aren55555/token-rack-city/client/internal/config"
	"github.com/aren55555/token-rack-city/client/internal/keystore"
	"github.com/aren55555/token-rack-city/protocol/signin"
)

const openUsage = `usage: trc open [flags] [me | compare <member>...]

Opens the board in your browser, signed in. The link works once, within 5
minutes. A browser that has no passkey for the board offers to add one, so
it can sign in on its own later.

  trc open                       the leaderboard
  trc open me                    your stats
  trc open compare ana bo        you, ana and bo, head to head
`

func cmdOpen(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("trc open", flag.ContinueOnError)
	fs.SetOutput(stderr)
	name := fs.String("board", "", "the board (needed if you're on several)")
	printOnly := fs.Bool("print", false, "print the link instead of opening a browser")
	fs.Usage = func() {
		fmt.Fprint(stderr, openUsage)
		fs.PrintDefaults()
	}
	if err := parseInterspersed(fs, args); err != nil {
		return err
	}
	id, _, err := loadIdentity()
	if errors.Is(err, keystore.ErrNoIdentity) {
		return errors.New(`this machine has no identity; join a board with "trc join <invite-url>"`)
	}
	if err != nil {
		return err
	}
	cfg, _, err := loadConfig()
	if err != nil {
		return err
	}
	b, err := pickBoard(cfg, *name)
	if err != nil {
		return err
	}
	me := strings.TrimPrefix(b.Member, "members/")
	path := "/"
	switch fs.Arg(0) {
	case "":
	case "me":
		path = "/members/" + me
	case "compare":
		if fs.NArg() < 2 {
			return errors.New("usage: trc open compare <member>...")
		}
		if path, err = comparePath(ctx, b, id, me, fs.Args()[1:]); err != nil {
			return err
		}
	default:
		fs.Usage()
		return fmt.Errorf("unknown view %q", fs.Arg(0))
	}
	return openBoard(stdout, b, id, path, *printOnly)
}

// comparePath resolves members by name and returns the compare view of
// them and me.
func comparePath(ctx context.Context, b *config.Board, id *keystore.Identity, me string, who []string) (string, error) {
	c, err := dialBoard(b, id)
	if err != nil {
		return "", err
	}
	defer c.Close()
	members, err := listMembers(ctx, c)
	if err != nil {
		return "", rpcError(b.Name, err)
	}
	q := url.Values{"m": {me}}
	for _, w := range who {
		m, err := findMember(members, w)
		if err != nil {
			return "", err
		}
		q.Add("m", strings.TrimPrefix(m.GetName(), "members/"))
	}
	return "/compare?" + q.Encode(), nil
}

// openBoard opens path on the board in a browser, signed in, or prints the
// link when there's no browser to open.
func openBoard(stdout io.Writer, b *config.Board, id *keystore.Identity, path string, printOnly bool) error {
	link, err := signin.New(b.URL, id.ID(), path, id.Key, now())
	if err != nil {
		return err
	}
	if !printOnly && canOpenBrowser() {
		if err := openBrowser(link); err == nil {
			fmt.Fprintf(stdout, "Opened %s in your browser.\n", b.Name)
			return nil
		}
	}
	fmt.Fprintf(stdout, "Open this link to sign in to %s. It works once, within 5 minutes:\n\n  %s\n", b.Name, link)
	return nil
}

// canOpenBrowser reports whether there's likely a browser to open: not
// when told not to, and on Linux only with a display.
func canOpenBrowser() bool {
	if os.Getenv("TRC_NO_BROWSER") == "1" {
		return false
	}
	switch runtime.GOOS {
	case "darwin", "windows":
		return true
	}
	return os.Getenv("DISPLAY") != "" || os.Getenv("WAYLAND_DISPLAY") != ""
}

// openBrowser opens url in the default browser. Tests replace it.
var openBrowser = func(url string) error {
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "darwin":
		cmd = exec.Command("open", url)
	case "windows":
		cmd = exec.Command("rundll32", "url.dll,FileProtocolHandler", url)
	default:
		cmd = exec.Command("xdg-open", url)
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	go cmd.Wait()
	return nil
}
