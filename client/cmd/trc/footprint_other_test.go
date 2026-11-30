// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Aren Patel

//go:build !windows

package main

import "time"

// measureWindows is only used on Windows.
var measureWindows func(pid int) (int64, time.Duration, error)
