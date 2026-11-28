// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Aren Patel

// Package buildinfo holds version information and the attribution notice
// required by the AGPL Section 7(b) additional terms in README.md.
package buildinfo

import (
	"fmt"
	"runtime"
	"runtime/debug"
)

// Version is set at release time with -ldflags "-X ...buildinfo.Version=v1.2.3".
var Version = ""

// Attribution must be preserved in the --version output of this program and
// of any work based on it (AGPL v3 Section 7(b); see README.md).
const Attribution = "Powered by token-rack-city — © 2026 Aren Patel — https://github.com/aren55555/token-rack-city"

// String returns a one-line version description.
func String(program string) string {
	return fmt.Sprintf("%s %s (%s, %s/%s)", program, version(), runtime.Version(), runtime.GOOS, runtime.GOARCH)
}

func version() string {
	if Version != "" {
		return Version
	}
	if bi, ok := debug.ReadBuildInfo(); ok && bi.Main.Version != "" && bi.Main.Version != "(devel)" {
		return bi.Main.Version
	}
	return "dev"
}

// UserAgent identifies trc to boards: only its version and OS.
func UserAgent() string {
	return fmt.Sprintf("trc/%s (%s/%s)", version(), runtime.GOOS, runtime.GOARCH)
}
