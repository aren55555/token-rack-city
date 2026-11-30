// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Aren Patel

package signin

import (
	"crypto/ed25519"
	"net/url"
	"strings"
	"testing"
	"time"
)

func parse(t *testing.T, link string) (Link, url.Values) {
	t.Helper()
	u, err := url.Parse(link)
	if err != nil {
		t.Fatal(err)
	}
	if u.Path != Path {
		t.Fatalf("path = %q", u.Path)
	}
	return Link{}, u.Query()
}

func TestRoundTrip(t *testing.T) {
	pub, key, _ := ed25519.GenerateKey(nil)
	now := time.Now()
	link, err := New("https://board.example/", "member1", "/compare?m=a&m=b", key, now)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(link, "https://board.example/signin/link?") {
		t.Errorf("link = %s", link)
	}
	_, q := parse(t, link)
	l, err := Parse("https://board.example", q)
	if err != nil {
		t.Fatal(err)
	}
	if l.Member != "member1" || l.Path != "/compare?m=a&m=b" {
		t.Errorf("parsed %+v", l)
	}
	if err := l.Verify(pub, now.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}

	other, _, _ := ed25519.GenerateKey(nil)
	if l.Verify(other, now) == nil {
		t.Error("verified with another key")
	}
	if err := l.Verify(pub, now.Add(MaxAge+time.Second)); err == nil || !strings.Contains(err.Error(), "expired") {
		t.Errorf("old link: %v", err)
	}
	if err := l.Verify(pub, now.Add(-MaxAge-time.Minute)); err == nil || !strings.Contains(err.Error(), "future") {
		t.Errorf("future link: %v", err)
	}
	// The signature covers the instance, the member and the path.
	for name, change := range map[string]func(url.Values) string{
		"instance": func(url.Values) string { return "https://evil.example" },
		"member":   func(q url.Values) string { q.Set("m", "member2"); return "https://board.example" },
		"path":     func(q url.Values) string { q.Set("p", "/members/x"); return "https://board.example" },
		"time":     func(q url.Values) string { q.Set("t", "1"); return "https://board.example" },
	} {
		_, q := parse(t, link)
		web := change(q)
		l, err := Parse(web, q)
		if err == nil {
			err = l.Verify(pub, now)
		}
		if err == nil {
			t.Errorf("changed %s still verifies", name)
		}
	}
}

func TestPaths(t *testing.T) {
	_, key, _ := ed25519.GenerateKey(nil)
	for _, p := range []string{"//evil.example/", "https://evil.example/", "/\\evil.example", "x"} {
		if _, err := New("https://board.example", "m", p, key, time.Now()); err == nil {
			t.Errorf("New accepted path %q", p)
		}
	}
	link, err := New("https://board.example", "m", "", key, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	_, q := parse(t, link)
	q.Set("p", "//evil.example")
	if _, err := Parse("https://board.example", q); err == nil {
		t.Error("Parse accepted an off-site path")
	}
}

func FuzzParse(f *testing.F) {
	_, key, _ := ed25519.GenerateKey(nil)
	link, _ := New("https://board.example", "m", "/x", key, time.Now())
	u, _ := url.Parse(link)
	f.Add(u.RawQuery)
	f.Fuzz(func(t *testing.T, raw string) {
		q, err := url.ParseQuery(raw)
		if err != nil {
			return
		}
		l, err := Parse("https://board.example", q)
		if err == nil && !ValidPath(l.Path) {
			t.Errorf("accepted path %q", l.Path)
		}
	})
}
