// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Aren Patel

// Command trc-server runs a token-rack-city leaderboard instance: the
// group's always-on peer. See docs/DESIGN.md.
package main

import (
	"fmt"
	"io"
	"os"

	"github.com/aren55555/token-rack-city/server/internal/buildinfo"
)

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

func run(args []string, stdout, stderr io.Writer) int {
	if len(args) > 0 {
		switch args[0] {
		case "version", "-version", "--version", "-v":
			fmt.Fprintln(stdout, buildinfo.String("trc-server"))
			fmt.Fprintln(stdout, buildinfo.Attribution)
			return 0
		}
	}
	fmt.Fprintln(stderr, "trc-server is not implemented yet (milestone M3). See docs/DESIGN.md.")
	return 2
}
