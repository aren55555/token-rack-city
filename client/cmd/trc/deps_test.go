// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Aren Patel

package main

import (
	"os/exec"
	"strings"
	"testing"
)

// allowedModules is the client's dependency allowlist (docs/DESIGN.md,
// section 2): the Go standard library, Google's gRPC and protobuf modules,
// and klauspost/compress for zstd-compressed Codex logs. Prefixes end in "/"
// to match whole path segments.
var allowedModules = []string{
	"github.com/aren55555/token-rack-city/", // this repository's own modules
	"google.golang.org/",
	"golang.org/x/",
	"github.com/klauspost/compress",
}

// TestDependencyAllowlist fails if the trc binary links any module outside
// the allowlist.
func TestDependencyAllowlist(t *testing.T) {
	gocmd, err := exec.LookPath("go")
	if err != nil {
		t.Skip("go command not found")
	}
	out, err := exec.Command(gocmd, "list", "-deps", "-f", "{{with .Module}}{{.Path}}{{end}}", ".").Output()
	if err != nil {
		t.Fatalf("go list: %v", err)
	}
	seen := map[string]bool{}
	for _, mod := range strings.Fields(string(out)) {
		if seen[mod] {
			continue
		}
		seen[mod] = true
		ok := false
		for _, prefix := range allowedModules {
			if mod == strings.TrimSuffix(prefix, "/") || strings.HasPrefix(mod, prefix) {
				ok = true
				break
			}
		}
		if !ok {
			t.Errorf("trc depends on %s, which is not in the allowlist (see docs/DESIGN.md before adding it)", mod)
		}
	}
}
