// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Aren Patel

package main

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"github.com/aren55555/token-rack-city/server/internal/buildinfo"
)

// The AGPL Section 7(b) terms require the attribution in --version output.
func TestVersionIncludesAttribution(t *testing.T) {
	var out bytes.Buffer
	if code := run(context.Background(), []string{"--version"}, &out, &out); code != 0 {
		t.Fatalf("exit code %d", code)
	}
	if !strings.Contains(out.String(), buildinfo.Attribution) {
		t.Errorf("--version output lacks the attribution:\n%s", out.String())
	}
}
