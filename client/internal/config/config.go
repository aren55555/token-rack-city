// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Aren Patel

// Package config reads and writes trc's config file, <trc home>/config.toml.
// trc writes it; editing it by hand is possible but rarely needed.
package config

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// Board is a leaderboard instance this machine reports to.
type Board struct {
	// Name is a short local name for the board: its URL's host.
	Name string
	// URL is the instance's web URL, e.g. https://board.example.com.
	URL string
	// GRPC is the gRPC API's host:port, from the instance's discovery
	// document.
	GRPC string
	// TLS says whether the gRPC API uses TLS.
	TLS bool
	// Member is this identity's member resource name on the board.
	Member string
	// Keys is how many keys of this identity's chain the board has seen. If
	// the local chain is longer, trc sends the rotation before pushing.
	Keys int
	// Since is the first hour this device reports. A device joining an
	// identity that already has usage on the board starts at the time it
	// joined, so history copied from another machine isn't counted twice.
	Since time.Time
	// Joined is when this device joined the board.
	Joined time.Time
}

// Config is the whole file.
type Config struct {
	Boards []Board
}

// Board returns the board with this name or URL.
func (c *Config) Board(nameOrURL string) (*Board, bool) {
	for i := range c.Boards {
		b := &c.Boards[i]
		if b.Name == nameOrURL || b.URL == strings.TrimRight(nameOrURL, "/") {
			return b, true
		}
	}
	return nil, false
}

// Put adds b, or replaces the board with the same name.
func (c *Config) Put(b Board) {
	if old, ok := c.Board(b.Name); ok {
		*old = b
		return
	}
	c.Boards = append(c.Boards, b)
	slices.SortFunc(c.Boards, func(a, b Board) int { return strings.Compare(a.Name, b.Name) })
}

// Remove deletes the board with this name.
func (c *Config) Remove(name string) {
	c.Boards = slices.DeleteFunc(c.Boards, func(b Board) bool { return b.Name == name })
}

// Load reads the config at path. A missing file is an empty config.
func Load(path string) (*Config, error) {
	src, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return &Config{}, nil
	}
	if err != nil {
		return nil, err
	}
	c, err := Parse(string(src))
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return c, nil
}

// Parse reads a config file's contents.
func Parse(src string) (*Config, error) {
	doc, err := parseTOML(src)
	if err != nil {
		return nil, err
	}
	for name := range doc.tables {
		if name != "" {
			return nil, fmt.Errorf("unknown table [%s]", name)
		}
	}
	if len(doc.tables[""]) > 0 {
		return nil, errors.New("settings outside a [[board]] aren't supported yet")
	}
	for name := range doc.arrays {
		if name != "board" {
			return nil, fmt.Errorf("unknown table [[%s]]", name)
		}
	}
	c := &Config{}
	for i, t := range doc.arrays["board"] {
		b, err := boardFrom(t)
		if err != nil {
			return nil, fmt.Errorf("board %d: %w", i+1, err)
		}
		if _, dup := c.Board(b.Name); dup {
			return nil, fmt.Errorf("board %q appears twice", b.Name)
		}
		c.Boards = append(c.Boards, b)
	}
	return c, nil
}

func boardFrom(t table) (Board, error) {
	var b Board
	var errs []error
	str := func(key string, required bool) string {
		v, ok := t[key]
		delete(t, key)
		s, isStr := v.(string)
		switch {
		case !ok && required:
			errs = append(errs, fmt.Errorf("%s is missing", key))
		case ok && !isStr:
			errs = append(errs, fmt.Errorf("%s must be a string", key))
		}
		return s
	}
	tm := func(key string) time.Time {
		s := str(key, false)
		if s == "" {
			return time.Time{}
		}
		v, err := time.Parse(time.RFC3339, s)
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", key, err))
		}
		return v
	}
	b.Name = str("name", true)
	b.URL = str("url", true)
	b.GRPC = str("grpc", true)
	b.Member = str("member", true)
	b.Since = tm("since")
	b.Joined = tm("joined")
	if v, ok := t["tls"]; ok {
		b.TLS, ok = v.(bool)
		if !ok {
			errs = append(errs, errors.New("tls must be true or false"))
		}
		delete(t, "tls")
	}
	if v, ok := t["keys"]; ok {
		n, ok := v.(int64)
		if !ok || n < 0 {
			errs = append(errs, errors.New("keys must be a non-negative integer"))
		}
		b.Keys = int(n)
		delete(t, "keys")
	}
	for k := range t {
		errs = append(errs, fmt.Errorf("unknown key %q", k))
	}
	return b, errors.Join(errs...)
}

// Format writes c as TOML.
func (c *Config) Format() string {
	var b strings.Builder
	b.WriteString("# trc configuration. trc writes this file; see \"trc help\".\n")
	for _, bd := range c.Boards {
		b.WriteString("\n[[board]]\n")
		fmt.Fprintf(&b, "name = %s\n", quote(bd.Name))
		fmt.Fprintf(&b, "url = %s\n", quote(bd.URL))
		fmt.Fprintf(&b, "grpc = %s\n", quote(bd.GRPC))
		fmt.Fprintf(&b, "tls = %t\n", bd.TLS)
		fmt.Fprintf(&b, "member = %s\n", quote(bd.Member))
		fmt.Fprintf(&b, "keys = %d\n", bd.Keys)
		if !bd.Since.IsZero() {
			fmt.Fprintf(&b, "since = %s\n", quote(bd.Since.UTC().Format(time.RFC3339)))
		}
		if !bd.Joined.IsZero() {
			fmt.Fprintf(&b, "joined = %s\n", quote(bd.Joined.UTC().Format(time.RFC3339)))
		}
	}
	return b.String()
}

// Save writes c to path atomically.
func (c *Config) Save(path string) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".config-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.WriteString(c.Format()); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}
