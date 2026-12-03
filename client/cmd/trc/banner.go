// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Aren Patel

package main

import (
	"fmt"
	"io"
	"os"
	"runtime"

	"github.com/aren55555/token-rack-city/client/internal/buildinfo"
)

// printBanner prints the Brick, a banded stack of bills, beside the name
// and version: the CLI's version of the logo (docs/BRAND.md).
func printBanner(w io.Writer) {
	top, body, band, reset := "", "", "", ""
	if colorful(w) {
		top, body, band, reset = "\x1b[38;5;48m", "\x1b[38;5;29m", "\x1b[38;5;223m", "\x1b[0m"
	}
	fmt.Fprintf(w, "%s▄▄%s▄▄%s▄▄%s  token-rack-city\n", top, band, top, reset)
	fmt.Fprintf(w, "%s██%s▓▓%s██%s  %s\n", body, band, body, reset, buildinfo.String("trc"))
}

// colorful reports whether w is a terminal that takes color codes.
func colorful(w io.Writer) bool {
	f, ok := w.(*os.File)
	if !ok || os.Getenv("NO_COLOR") != "" || os.Getenv("TERM") == "dumb" {
		return false
	}
	// The classic Windows console shows the codes as text; Windows
	// Terminal sets WT_SESSION.
	if runtime.GOOS == "windows" && os.Getenv("WT_SESSION") == "" {
		return false
	}
	fi, err := f.Stat()
	return err == nil && fi.Mode()&os.ModeCharDevice != 0
}
