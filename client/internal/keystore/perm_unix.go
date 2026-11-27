// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Aren Patel

//go:build !windows

package keystore

import (
	"fmt"
	"os"
)

func makePrivate(f *os.File) error { return f.Chmod(0o600) }

// checkPrivate refuses a key file that other users can read or write, as
// OpenSSH does.
func checkPrivate(path string) error {
	fi, err := os.Stat(path)
	if err != nil {
		return err
	}
	if perm := fi.Mode().Perm(); perm&0o077 != 0 {
		return fmt.Errorf("%s is accessible by other users (mode %04o); run: chmod 600 %q", path, perm, path)
	}
	return nil
}
