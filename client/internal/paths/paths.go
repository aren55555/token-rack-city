// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Aren Patel

// Package paths locates trc's own files.
package paths

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
)

// Home returns trc's directory, in order of preference:
//  1. $TRC_HOME
//  2. $XDG_CONFIG_HOME/trc
//  3. %AppData%\trc on Windows
//  4. ~/.config/trc elsewhere, including macOS
func Home() (string, error) {
	if d := os.Getenv("TRC_HOME"); d != "" {
		return d, nil
	}
	if d := os.Getenv("XDG_CONFIG_HOME"); d != "" {
		return filepath.Join(d, "trc"), nil
	}
	if runtime.GOOS == "windows" {
		d, err := os.UserConfigDir()
		if err != nil {
			return "", err
		}
		return filepath.Join(d, "trc"), nil
	}
	h, err := os.UserHomeDir()
	if err != nil {
		return "", errors.New("can't determine home directory; set TRC_HOME")
	}
	return filepath.Join(h, ".config", "trc"), nil
}

// UsageState returns the path of the collected-usage state file.
func UsageState() (string, error) {
	h, err := Home()
	if err != nil {
		return "", err
	}
	return filepath.Join(h, "state", "usage.json"), nil
}

// Identity returns the path of this machine's identity: the private key and
// its key chain.
func Identity() (string, error) {
	h, err := Home()
	if err != nil {
		return "", err
	}
	return filepath.Join(h, "identity.json"), nil
}
