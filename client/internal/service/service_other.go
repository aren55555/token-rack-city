// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Aren Patel

//go:build !darwin && !linux && !windows

package service

func where(string) string            { return "" }
func install(Spec) error             { return ErrUnsupported }
func uninstall(string) error         { return nil }
func installed(string) (bool, error) { return false, nil }
func stop(string) error              { return ErrUnsupported }
func start(string) error             { return ErrUnsupported }
