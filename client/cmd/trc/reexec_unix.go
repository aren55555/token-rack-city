// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Aren Patel

//go:build unix

package main

import (
	"os"
	"syscall"
)

// canReexec says whether the daemon can replace itself with an upgraded
// executable. On Windows a running program's file can't be replaced, so
// upgrades stop the daemon first instead ("trc service stop").
const canReexec = true

// reexec runs the upgraded executable in this process, with the same
// arguments. Files trc opened are closed on exec, which releases its locks.
func reexec() error {
	path, err := exePath()
	if err != nil {
		return err
	}
	return syscall.Exec(path, os.Args, os.Environ())
}
