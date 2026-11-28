// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Aren Patel

package board

import "testing"

func TestParseURL(t *testing.T) {
	for in, want := range map[string][2]string{
		"https://board.example.com/join/7F3K-Q9XM-2HDP":   {"https://board.example.com", "7F3K-Q9XM-2HDP"},
		" https://board.example.com/join/7F3K-Q9XM-2HDP/": {"https://board.example.com", "7F3K-Q9XM-2HDP"},
		"https://board.example.com":                       {"https://board.example.com", ""},
		"http://127.0.0.1:8080/":                          {"http://127.0.0.1:8080", ""},
	} {
		base, code, err := ParseURL(in)
		if err != nil || base != want[0] || code != want[1] {
			t.Errorf("ParseURL(%q) = %q, %q, %v", in, base, code, err)
		}
	}
	for _, bad := range []string{"", "board.example.com", "ftp://x/join/a", "https://x/other", "https://x/join/", "https://x/join/a/b"} {
		if _, _, err := ParseURL(bad); err == nil {
			t.Errorf("ParseURL(%q) succeeded", bad)
		}
	}
	if Name("http://127.0.0.1:8080") != "127.0.0.1:8080" {
		t.Error("Name")
	}
}
