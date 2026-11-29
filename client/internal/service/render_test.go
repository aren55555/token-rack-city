// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Aren Patel

package service

import (
	"bytes"
	"encoding/binary"
	"encoding/xml"
	"io"
	"strings"
	"testing"
	"unicode/utf16"
)

var spec = Spec{
	Name:        "io.github.aren55555.trc",
	Description: "token-rack-city: reports token usage to your leaderboards",
	Exe:         "/Users/a b/bin/trc",
	Args:        []string{"daemon", "--log", "/tmp/50% & $HOME/\"x\".log"},
	Stderr:      "/tmp/err.log",
}

// texts returns the character data of every element named name.
func texts(t *testing.T, doc []byte, name string) []string {
	t.Helper()
	d := xml.NewDecoder(bytes.NewReader(doc))
	d.Strict = true
	d.CharsetReader = func(_ string, r io.Reader) (io.Reader, error) { return r, nil }
	var out []string
	var cur *strings.Builder
	for {
		tok, err := d.Token()
		if err == io.EOF {
			return out
		}
		if err != nil {
			t.Fatalf("not well-formed XML: %v\n%s", err, doc)
		}
		switch tok := tok.(type) {
		case xml.StartElement:
			if tok.Name.Local == name {
				cur = &strings.Builder{}
			}
		case xml.CharData:
			if cur != nil {
				cur.Write(tok)
			}
		case xml.EndElement:
			if tok.Name.Local == name && cur != nil {
				out = append(out, cur.String())
				cur = nil
			}
		}
	}
}

func TestLaunchdPlist(t *testing.T) {
	p := LaunchdPlist(spec)
	got := texts(t, p, "string")
	want := []string{spec.Name, spec.Exe, "daemon", "--log", spec.Args[2], "Background", spec.Stderr}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Errorf("strings = %q, want %q", got, want)
	}
}

func TestSystemdUnit(t *testing.T) {
	u := string(SystemdUnit(spec))
	want := `ExecStart="/Users/a b/bin/trc" "daemon" "--log" "/tmp/50%% & $$HOME/\"x\".log"`
	if !strings.Contains(u, want+"\n") {
		t.Errorf("unit lacks %s:\n%s", want, u)
	}
	for _, line := range []string{"Restart=on-failure", "WantedBy=default.target", "Description=" + spec.Description} {
		if !strings.Contains(u, line+"\n") {
			t.Errorf("unit lacks %q", line)
		}
	}
}

func TestWindowsQuote(t *testing.T) {
	for in, want := range map[string]string{
		"daemon":            `daemon`,
		"":                  `""`,
		`C:\Program Files\`: `"C:\Program Files\\"`,
		`a"b`:               `"a\"b"`,
		`a\"b c`:            `"a\\\"b c"`,
		`C:\no\spaces`:      `C:\no\spaces`,
	} {
		if got := windowsQuote(in); got != want {
			t.Errorf("windowsQuote(%q) = %s, want %s", in, got, want)
		}
	}
}

func TestTaskXML(t *testing.T) {
	raw := TaskXML(spec, `DESKTOP\ana`)
	if raw[0] != 0xFF || raw[1] != 0xFE || len(raw)%2 != 0 {
		t.Fatal("not UTF-16LE with a byte-order mark")
	}
	units := make([]uint16, 0, len(raw)/2-1)
	for i := 2; i < len(raw); i += 2 {
		units = append(units, binary.LittleEndian.Uint16(raw[i:]))
	}
	doc := []byte(string(utf16.Decode(units)))
	if got := texts(t, doc, "Command"); len(got) != 1 || got[0] != spec.Exe {
		t.Errorf("Command = %q", got)
	}
	wantArgs := `daemon --log "/tmp/50% & $HOME/\"x\".log"`
	if got := texts(t, doc, "Arguments"); len(got) != 1 || got[0] != wantArgs {
		t.Errorf("Arguments = %q, want %q", got, wantArgs)
	}
	if got := texts(t, doc, "UserId"); len(got) != 2 || got[0] != `DESKTOP\ana` {
		t.Errorf("UserId = %q", got)
	}
}
