// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Aren Patel

// Package identity defines token-rack-city identities.
//
// An identity is a chain of Ed25519 keys. Its ID is the fingerprint of the
// first key, so it stays the same when the key is rotated. Each later key is
// signed by the key before it, and every key also signs its own link to prove
// that its holder has the private key.
package identity

import (
	"bytes"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base32"
	"encoding/binary"
	"errors"
	"fmt"
	"time"
)

// MaxLinks bounds the length of a chain that Verify accepts, so a peer can't
// make another spend unbounded time checking signatures.
const MaxLinks = 256

// linkContext separates link signatures from every other signature made with
// the same key.
const linkContext = "token-rack-city/v1/key-link\x00"

var fingerprintEncoding = base32.NewEncoding("abcdefghijklmnopqrstuvwxyz234567").WithPadding(base32.NoPadding)

// Fingerprint returns the 32-character ID of a public key: lowercase
// unpadded base32 of the first 160 bits of its SHA-256 hash.
func Fingerprint(pub ed25519.PublicKey) string {
	sum := sha256.Sum256(pub)
	return fingerprintEncoding.EncodeToString(sum[:20])
}

// Link adds one key to a chain.
type Link struct {
	PublicKey ed25519.PublicKey `json:"public_key"`
	// CreateTime is when the key joined the chain, in whole seconds.
	CreateTime time.Time `json:"create_time"`
	// PrevSignature is the previous key's signature over this link. It is
	// empty on the first link.
	PrevSignature []byte `json:"prev_signature,omitempty"`
	// Signature is this key's own signature over the link.
	Signature []byte `json:"signature"`
}

// Chain is an identity's keys, oldest first. The last key is current.
type Chain []Link

// ID returns the identity's ID, the fingerprint of its first key.
func (c Chain) ID() string {
	if len(c) == 0 {
		return ""
	}
	return Fingerprint(c[0].PublicKey)
}

// Current returns the newest link.
func (c Chain) Current() Link {
	if len(c) == 0 {
		return Link{}
	}
	return c[len(c)-1]
}

// Start begins a new identity with key, created at now.
func Start(key ed25519.PrivateKey, now time.Time) Chain {
	pub := key.Public().(ed25519.PublicKey)
	l := Link{PublicKey: pub, CreateTime: seconds(now)}
	l.Signature = ed25519.Sign(key, l.payload(Fingerprint(pub), nil))
	return Chain{l}
}

// Rotate returns a copy of c extended with next. current must be the private
// key of c's current link. The new link's time is now, or the current link's
// time if the clock has gone backwards.
func (c Chain) Rotate(current, next ed25519.PrivateKey, now time.Time) (Chain, error) {
	if len(c) == 0 {
		return nil, errors.New("identity: empty chain")
	}
	if len(c) >= MaxLinks {
		return nil, fmt.Errorf("identity: chain already has %d keys", len(c))
	}
	prev := c.Current()
	if !bytes.Equal(current.Public().(ed25519.PublicKey), prev.PublicKey) {
		return nil, errors.New("identity: rotating key is not the chain's current key")
	}
	pub := next.Public().(ed25519.PublicKey)
	for _, l := range c {
		if bytes.Equal(l.PublicKey, pub) {
			return nil, errors.New("identity: key is already in the chain")
		}
	}
	at := seconds(now)
	if at.Before(prev.CreateTime) {
		at = prev.CreateTime
	}
	l := Link{PublicKey: pub, CreateTime: at}
	msg := l.payload(c.ID(), prev.PublicKey)
	l.PrevSignature = ed25519.Sign(current, msg)
	l.Signature = ed25519.Sign(next, msg)
	return append(c[:len(c):len(c)], l), nil
}

// Verify checks every signature in the chain, that times never go
// backwards, and that no key appears twice.
func (c Chain) Verify() error {
	switch {
	case len(c) == 0:
		return errors.New("identity: empty chain")
	case len(c) > MaxLinks:
		return fmt.Errorf("identity: chain has %d keys, more than %d", len(c), MaxLinks)
	}
	id := c.ID()
	seen := make(map[string]bool, len(c))
	for i, l := range c {
		if len(l.PublicKey) != ed25519.PublicKeySize {
			return fmt.Errorf("identity: key %d: bad public key length %d", i, len(l.PublicKey))
		}
		if seen[string(l.PublicKey)] {
			return fmt.Errorf("identity: key %d appears twice", i)
		}
		seen[string(l.PublicKey)] = true
		if !l.CreateTime.Equal(seconds(l.CreateTime)) {
			return fmt.Errorf("identity: key %d: create time has sub-second precision", i)
		}
		var prev ed25519.PublicKey
		if i > 0 {
			prev = c[i-1].PublicKey
			if l.CreateTime.Before(c[i-1].CreateTime) {
				return fmt.Errorf("identity: key %d is older than the key before it", i)
			}
		}
		msg := l.payload(id, prev)
		if !ed25519.Verify(l.PublicKey, msg, l.Signature) {
			return fmt.Errorf("identity: key %d: bad signature", i)
		}
		switch {
		case i == 0 && len(l.PrevSignature) != 0:
			return errors.New("identity: first key has a previous-key signature")
		case i > 0 && !ed25519.Verify(prev, msg, l.PrevSignature):
			return fmt.Errorf("identity: key %d: bad signature from the previous key", i)
		}
	}
	return nil
}

// payload is the message both signatures on a link cover:
//
//	context | len(id) | id | len(prev) | prev | public key | create time (Unix seconds, big-endian)
func (l Link) payload(id string, prev ed25519.PublicKey) []byte {
	b := make([]byte, 0, len(linkContext)+2+len(id)+len(prev)+len(l.PublicKey)+8)
	b = append(b, linkContext...)
	b = append(b, byte(len(id)))
	b = append(b, id...)
	b = append(b, byte(len(prev)))
	b = append(b, prev...)
	b = append(b, l.PublicKey...)
	return binary.BigEndian.AppendUint64(b, uint64(l.CreateTime.Unix()))
}

func seconds(t time.Time) time.Time { return time.Unix(t.Unix(), 0).UTC() }
