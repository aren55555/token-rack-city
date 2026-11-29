// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Aren Patel

//go:build !linux && !darwin && !windows

package watch

func newWatcher([]string) (Watcher, error) { return nil, ErrUnsupported }
