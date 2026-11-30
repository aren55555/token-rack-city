// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Aren Patel

package main

import (
	"errors"
	"os"
	"path/filepath"
)

// errUpgraded ends the daemon when a package manager has replaced trc's
// executable. main then starts the new version in the same process (on
// macOS and Linux), so the service manager sees no change.
var errUpgraded = errors.New("trc was upgraded")

// exePath is the path the daemon was started as: the service's path (often
// a package manager's symlink, which an upgrade points at the new version)
// rather than the file it resolved to.
func exePath() (string, error) {
	if filepath.IsAbs(os.Args[0]) {
		if _, err := os.Stat(os.Args[0]); err == nil {
			return os.Args[0], nil
		}
	}
	return os.Executable()
}

// exeWatch notices when the file at a path is replaced.
type exeWatch struct {
	path string
	info os.FileInfo
}

func watchExe(path string) (*exeWatch, error) {
	fi, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	return &exeWatch{path: path, info: fi}, nil
}

// changed reports whether path now holds a different file. A missing file
// (mid-upgrade, or uninstalled) isn't a change.
func (w *exeWatch) changed() bool {
	fi, err := os.Stat(w.path)
	if err != nil {
		return false
	}
	return !os.SameFile(fi, w.info) || !fi.ModTime().Equal(w.info.ModTime()) || fi.Size() != w.info.Size()
}
