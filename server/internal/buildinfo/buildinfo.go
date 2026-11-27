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

// Attribution must be preserved in the user interface and --version output
// of this program and of any work based on it (AGPL v3 Section 7(b); see
// README.md).
const Attribution = "Powered by token-rack-city — © 2026 Aren Patel — https://github.com/aren55555/token-rack-city"

// String returns a one-line version description.
func String(program string) string {
	v := Version
	if v == "" {
		v = "dev"
		if bi, ok := debug.ReadBuildInfo(); ok && bi.Main.Version != "" && bi.Main.Version != "(devel)" {
			v = bi.Main.Version
		}
	}
	return fmt.Sprintf("%s %s (%s, %s/%s)", program, v, runtime.Version(), runtime.GOOS, runtime.GOARCH)
}
