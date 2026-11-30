// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Aren Patel

//go:build !unix

package main

import "errors"

const canReexec = false

func reexec() error { return errors.New("can't restart in place on this system") }
