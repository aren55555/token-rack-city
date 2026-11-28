// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Aren Patel

package config

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
	"unicode/utf8"
)

// The TOML subset trc reads: comments, [table] and [[array]] headers with
// bare names, and key = value pairs with bare keys whose values are basic
// strings, integers or booleans. That covers everything trc writes, and a
// file that uses anything else is rejected with its line number rather than
// misread.

// table is one [table] or one [[array]] element.
type table map[string]any

// document is a parsed file.
type document struct {
	tables map[string]table   // [name]
	arrays map[string][]table // [[name]]
}

func parseTOML(src string) (*document, error) {
	doc := &document{tables: map[string]table{}, arrays: map[string][]table{}}
	cur := table{}
	doc.tables[""] = cur
	for n, line := range strings.Split(src, "\n") {
		lineErr := func(format string, args ...any) error {
			return fmt.Errorf("line %d: %s", n+1, fmt.Sprintf(format, args...))
		}
		line = strings.TrimSpace(strings.TrimSuffix(line, "\r"))
		if !utf8.ValidString(line) {
			return nil, lineErr("invalid UTF-8")
		}
		switch {
		case line == "" || line[0] == '#':
			continue
		case strings.HasPrefix(line, "[["):
			name, rest, ok := strings.Cut(line[2:], "]]")
			if !ok || !bareKey(name) || !blank(rest) {
				return nil, lineErr("bad array header %q", line)
			}
			if _, dup := doc.tables[name]; dup {
				return nil, lineErr("%q is already a table", name)
			}
			cur = table{}
			doc.arrays[name] = append(doc.arrays[name], cur)
		case line[0] == '[':
			name, rest, ok := strings.Cut(line[1:], "]")
			if !ok || !bareKey(name) || !blank(rest) {
				return nil, lineErr("bad table header %q", line)
			}
			if _, dup := doc.tables[name]; dup {
				return nil, lineErr("table %q appears twice", name)
			}
			if _, dup := doc.arrays[name]; dup {
				return nil, lineErr("%q is already an array of tables", name)
			}
			cur = table{}
			doc.tables[name] = cur
		default:
			key, val, ok := strings.Cut(line, "=")
			key = strings.TrimSpace(key)
			if !ok || !bareKey(key) {
				return nil, lineErr("expected key = value")
			}
			if _, dup := cur[key]; dup {
				return nil, lineErr("key %q appears twice", key)
			}
			v, rest, err := parseValue(strings.TrimSpace(val))
			if err != nil {
				return nil, lineErr("%v", err)
			}
			if !blank(rest) {
				return nil, lineErr("unexpected %q after the value", rest)
			}
			cur[key] = v
		}
	}
	return doc, nil
}

// blank reports whether s is empty or only a comment.
func blank(s string) bool {
	s = strings.TrimSpace(s)
	return s == "" || s[0] == '#'
}

func bareKey(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '_' || r == '-') {
			return false
		}
	}
	return true
}

// parseValue reads one value from the start of s and returns the rest.
func parseValue(s string) (any, string, error) {
	switch {
	case strings.HasPrefix(s, `"`):
		return parseString(s[1:])
	case strings.HasPrefix(s, "true"):
		return true, s[4:], nil
	case strings.HasPrefix(s, "false"):
		return false, s[5:], nil
	}
	end := strings.IndexAny(s, " \t#")
	if end < 0 {
		end = len(s)
	}
	num := strings.ReplaceAll(s[:end], "_", "")
	n, err := strconv.ParseInt(num, 10, 64)
	if err != nil || num == "" || (len(num) > 1 && num[0] == '0') {
		return nil, "", fmt.Errorf("unsupported value %q (trc reads strings, integers and booleans)", s[:end])
	}
	return n, s[end:], nil
}

func parseString(s string) (string, string, error) {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c == '"':
			return b.String(), s[i+1:], nil
		case c == '\\':
			i++
			if i >= len(s) {
				return "", "", errors.New("unterminated string")
			}
			switch s[i] {
			case '"', '\\':
				b.WriteByte(s[i])
			case 'n':
				b.WriteByte('\n')
			case 't':
				b.WriteByte('\t')
			case 'r':
				b.WriteByte('\r')
			case 'u':
				if i+4 >= len(s) {
					return "", "", errors.New("bad \\u escape")
				}
				r, err := strconv.ParseUint(s[i+1:i+5], 16, 32)
				if err != nil || !utf8.ValidRune(rune(r)) {
					return "", "", errors.New("bad \\u escape")
				}
				b.WriteRune(rune(r))
				i += 4
			default:
				return "", "", fmt.Errorf("unsupported escape \\%c", s[i])
			}
		case c < 0x20 && c != '\t':
			return "", "", errors.New("control character in string")
		default:
			b.WriteByte(c)
		}
	}
	return "", "", errors.New("unterminated string")
}

// quote writes s as a TOML basic string.
func quote(s string) string {
	var b strings.Builder
	b.WriteByte('"')
	for _, r := range s {
		switch {
		case r == '"' || r == '\\':
			b.WriteByte('\\')
			b.WriteRune(r)
		case r == '\n':
			b.WriteString(`\n`)
		case r == '\t':
			b.WriteString(`\t`)
		case r == '\r':
			b.WriteString(`\r`)
		case r < 0x20 || r == 0x7f:
			fmt.Fprintf(&b, `\u%04x`, r)
		default:
			b.WriteRune(r)
		}
	}
	b.WriteByte('"')
	return b.String()
}
