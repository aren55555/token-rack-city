// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Aren Patel

package identity

import (
	"crypto/ed25519"
	"encoding/json"
	"regexp"
	"strings"
	"testing"
	"time"
)

var t0 = time.Date(2026, 11, 1, 10, 0, 0, 0, time.UTC)

func newKey(t *testing.T) ed25519.PrivateKey {
	t.Helper()
	_, k, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	return k
}

// rotated returns a chain of n keys and the current private key.
func rotated(t *testing.T, n int) (Chain, ed25519.PrivateKey) {
	t.Helper()
	k := newKey(t)
	c := Start(k, t0)
	for i := 1; i < n; i++ {
		next := newKey(t)
		var err error
		if c, err = c.Rotate(k, next, t0.Add(time.Duration(i)*time.Hour)); err != nil {
			t.Fatal(err)
		}
		k = next
	}
	return c, k
}

func TestFingerprint(t *testing.T) {
	k := newKey(t)
	fp := Fingerprint(k.Public().(ed25519.PublicKey))
	if !regexp.MustCompile(`^[a-z2-7]{32}$`).MatchString(fp) {
		t.Errorf("fingerprint %q is not 32 lowercase base32 characters", fp)
	}
	if fp == Fingerprint(newKey(t).Public().(ed25519.PublicKey)) {
		t.Error("two keys share a fingerprint")
	}
}

func TestRotationKeepsID(t *testing.T) {
	c, k := rotated(t, 4)
	if err := c.Verify(); err != nil {
		t.Fatal(err)
	}
	if got, want := c.ID(), Fingerprint(c[0].PublicKey); got != want {
		t.Errorf("ID = %s, want first key's fingerprint %s", got, want)
	}
	if !c.Current().PublicKey.Equal(k.Public()) {
		t.Error("current link isn't the newest key")
	}
}

func TestRotateDoesNotAlias(t *testing.T) {
	c, k := rotated(t, 2)
	a, err := c.Rotate(k, newKey(t), t0.Add(24*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	b, err := c.Rotate(k, newKey(t), t0.Add(24*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if a.Current().PublicKey.Equal(b.Current().PublicKey) {
		t.Error("two rotations of one chain share a backing array")
	}
}

func TestRotateRejects(t *testing.T) {
	c, k := rotated(t, 2)
	if _, err := c.Rotate(newKey(t), newKey(t), t0); err == nil {
		t.Error("rotation signed by a key outside the chain succeeded")
	}
	if _, err := c.Rotate(k, k, t0); err == nil {
		t.Error("rotation to the current key succeeded")
	}
	// A clock that went backwards doesn't produce an invalid chain.
	c2, err := c.Rotate(k, newKey(t), t0.Add(-time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if err := c2.Verify(); err != nil {
		t.Errorf("rotation with a backwards clock: %v", err)
	}
}

func TestVerifyRejectsTampering(t *testing.T) {
	cases := map[string]func(c Chain){
		"swapped key":       func(c Chain) { c[1].PublicKey = newKey(t).Public().(ed25519.PublicKey) },
		"changed time":      func(c Chain) { c[1].CreateTime = c[1].CreateTime.Add(time.Second) },
		"forged first key":  func(c Chain) { c[0].Signature[0] ^= 1 },
		"forged rotation":   func(c Chain) { c[2].PrevSignature[0] ^= 1 },
		"missing rotation":  func(c Chain) { c[1].PrevSignature = nil },
		"first has prev":    func(c Chain) { c[0].PrevSignature = c[1].PrevSignature },
		"short key":         func(c Chain) { c[1].PublicKey = c[1].PublicKey[:31] },
		"sub-second time":   func(c Chain) { c[0].CreateTime = c[0].CreateTime.Add(time.Millisecond) },
		"link moved":        func(c Chain) { c[1], c[2] = c[2], c[1] },
		"duplicated link":   func(c Chain) { c[2] = c[1] },
		"replaced identity": func(c Chain) { c[0] = Start(newKey(t), t0)[0] },
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			c, _ := rotated(t, 3)
			mutate(c)
			if err := c.Verify(); err == nil {
				t.Error("tampered chain verified")
			}
		})
	}
	if err := (Chain{}).Verify(); err == nil {
		t.Error("empty chain verified")
	}
}

// A dropped tail is still a valid chain; servers must keep the longest one
// they've seen and refuse keys that were rotated away.
func TestPrefixIsValid(t *testing.T) {
	c, _ := rotated(t, 3)
	if err := c[:2].Verify(); err != nil {
		t.Error(err)
	}
}

func TestVerifyLimitsLength(t *testing.T) {
	c, k := rotated(t, MaxLinks)
	if _, err := c.Rotate(k, newKey(t), t0); err == nil || !strings.Contains(err.Error(), "already has") {
		t.Errorf("rotating past MaxLinks: %v", err)
	}
	long := append(c[:len(c):len(c)], c[0])
	if err := long.Verify(); err == nil {
		t.Error("over-long chain verified")
	}
}

func TestJSONRoundTrip(t *testing.T) {
	c, _ := rotated(t, 3)
	b, err := json.Marshal(c)
	if err != nil {
		t.Fatal(err)
	}
	var back Chain
	if err := json.Unmarshal(b, &back); err != nil {
		t.Fatal(err)
	}
	if err := back.Verify(); err != nil {
		t.Errorf("chain after JSON round trip: %v", err)
	}
	if back.ID() != c.ID() {
		t.Error("ID changed across JSON round trip")
	}
}
