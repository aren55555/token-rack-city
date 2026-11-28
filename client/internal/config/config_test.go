// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Aren Patel

package config

import (
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

func sample() *Config {
	return &Config{Boards: []Board{
		{Name: "board.example.com", URL: "https://board.example.com", GRPC: "board.example.com:7443", TLS: true,
			Member: "members/abc", Keys: 2, Since: time.Date(2026, 11, 27, 13, 0, 0, 0, time.UTC),
			Joined: time.Date(2026, 11, 27, 13, 5, 0, 0, time.UTC)},
		{Name: "127.0.0.1:8080", URL: "http://127.0.0.1:8080", GRPC: "127.0.0.1:7443", Member: "members/abc", Keys: 1},
	}}
}

func TestRoundTrip(t *testing.T) {
	c := sample()
	back, err := Parse(c.Format())
	if err != nil {
		t.Fatalf("%v\n%s", err, c.Format())
	}
	if !reflect.DeepEqual(c, back) {
		t.Errorf("round trip changed the config:\n%+v\n%+v", c, back)
	}
	path := filepath.Join(t.TempDir(), "sub", "config.toml")
	if err := c.Save(path); err != nil {
		t.Fatal(err)
	}
	loaded, err := Load(path)
	if err != nil || !reflect.DeepEqual(c, loaded) {
		t.Errorf("Load = %+v, %v", loaded, err)
	}
	empty, err := Load(filepath.Join(t.TempDir(), "missing.toml"))
	if err != nil || len(empty.Boards) != 0 {
		t.Errorf("missing file = %+v, %v", empty, err)
	}
}

func TestParseHandWritten(t *testing.T) {
	src := `# my boards
[[board]]
name = "work"   # short name
url = "https://w.example"
grpc = "w.example:7443"
tls = true
member = "members/x\u0041\"q\\"
keys = 1_0
`
	c, err := Parse(src)
	if err != nil {
		t.Fatal(err)
	}
	b := c.Boards[0]
	if b.Name != "work" || !b.TLS || b.Member != `members/xA"q\` || b.Keys != 10 {
		t.Errorf("board = %+v", b)
	}
}

func TestParseErrors(t *testing.T) {
	ok := "[[board]]\nname = \"a\"\nurl = \"u\"\ngrpc = \"g\"\nmember = \"m\"\n"
	if _, err := Parse(ok); err != nil {
		t.Fatal(err)
	}
	for name, src := range map[string]string{
		"missing key":    "[[board]]\nname = \"a\"\n",
		"unknown key":    ok + "color = \"red\"\n",
		"duplicate key":  ok + "name = \"b\"\n",
		"wrong type":     strings.Replace(ok, `url = "u"`, "url = 3", 1),
		"bad tls":        ok + "tls = \"yes\"\n",
		"float":          ok + "keys = 1.5\n",
		"unterminated":   "[[board]]\nname = \"a\n",
		"bad escape":     "[[board]]\nname = \"\\q\"\n",
		"inline table":   "[[board]]\nname = {a = 1}\n",
		"array value":    "[[board]]\nname = [1]\n",
		"unknown table":  "[other]\n",
		"dotted header":  "[a.b]\n",
		"top-level key":  "x = 1\n",
		"duplicate name": ok + ok,
		"trailing junk":  "[[board]]\nname = \"a\" x\n",
		"bad time":       ok + "since = \"yesterday\"\n",
		"leading zero":   ok + "keys = 01\n",
	} {
		if _, err := Parse(src); err == nil {
			t.Errorf("%s: parsed", name)
		}
	}
}

func TestQuoteRoundTrip(t *testing.T) {
	for _, s := range []string{"", "plain", `q"uo\te`, "tab\tnew\nline\r", "\x00\x1f\x7f", "ünïcødé ✓"} {
		got, rest, err := parseString(quote(s)[1:])
		if err != nil || got != s || rest != "" {
			t.Errorf("quote(%q) round trip = %q, %q, %v", s, got, rest, err)
		}
	}
}

func FuzzParse(f *testing.F) {
	f.Add(sample().Format())
	f.Add("[[board]]\nname = \"\\u00e9\" # c\n")
	f.Fuzz(func(t *testing.T, src string) {
		c, err := Parse(src)
		if err != nil {
			return
		}
		back, err := Parse(c.Format())
		if err != nil {
			t.Fatalf("formatted config doesn't parse: %v\n%s", err, c.Format())
		}
		if !reflect.DeepEqual(c, back) {
			t.Fatalf("round trip changed the config:\n%+v\n%+v", c, back)
		}
	})
}
