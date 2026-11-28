// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Aren Patel

package identity

import (
	"bytes"

	"google.golang.org/protobuf/types/known/timestamppb"

	trcv1 "github.com/aren55555/token-rack-city/protocol/gen/go/trc/v1"
)

// Proto converts c to its wire form.
func (c Chain) Proto() *trcv1.KeyChain {
	p := &trcv1.KeyChain{Links: make([]*trcv1.KeyChain_Link, len(c))}
	for i, l := range c {
		p.Links[i] = &trcv1.KeyChain_Link{
			PublicKey:     l.PublicKey,
			CreateTime:    timestamppb.New(l.CreateTime),
			PrevSignature: l.PrevSignature,
			Signature:     l.Signature,
		}
	}
	return p
}

// FromProto converts a wire key chain. Call Verify before trusting it.
func FromProto(p *trcv1.KeyChain) Chain {
	c := make(Chain, len(p.GetLinks()))
	for i, l := range p.GetLinks() {
		c[i] = Link{
			PublicKey:     l.GetPublicKey(),
			CreateTime:    l.GetCreateTime().AsTime().UTC(),
			PrevSignature: l.GetPrevSignature(),
			Signature:     l.GetSignature(),
		}
	}
	return c
}

// Contains reports whether pub is one of the chain's keys, and whether it
// is the current one.
func (c Chain) Contains(pub []byte) (found, current bool) {
	for i, l := range c {
		if bytes.Equal(l.PublicKey, pub) {
			return true, i == len(c)-1
		}
	}
	return false, false
}

// HasPrefix reports whether c starts with the same keys as prefix.
func (c Chain) HasPrefix(prefix Chain) bool {
	if len(prefix) > len(c) {
		return false
	}
	for i, l := range prefix {
		if !l.PublicKey.Equal(c[i].PublicKey) {
			return false
		}
	}
	return true
}
