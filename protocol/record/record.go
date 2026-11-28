// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Aren Patel

// Package record signs and checks hour records: a device's running token
// totals for one UTC hour.
//
// The signature covers a canonical encoding rather than protobuf bytes, so
// anyone holding a record and the member's key chain can check it, however
// the record was stored or relayed.
package record

import (
	"cmp"
	"crypto/ed25519"
	"encoding/binary"
	"errors"
	"fmt"
	"slices"
	"time"
	"unicode/utf8"

	trcv1 "github.com/aren55555/token-rack-city/protocol/gen/go/trc/v1"
)

const (
	// MaxCounts bounds the counts in one record.
	MaxCounts = 1000
	// MaxNameLen bounds tool and model names, in bytes.
	MaxNameLen = 200
)

const signContext = "token-rack-city/v1/hour-record\x00"

// Key identifies one count within a record.
type Key struct {
	Tool, Model string
	Type        trcv1.TokenType
}

func keyOf(c *trcv1.HourRecord_Count) Key {
	return Key{c.GetTool(), c.GetModel(), c.GetTokenType()}
}

func compareKeys(a, b Key) int {
	return cmp.Or(cmp.Compare(a.Tool, b.Tool), cmp.Compare(a.Model, b.Model), cmp.Compare(a.Type, b.Type))
}

// Normalize sorts r's counts into canonical order and drops zero counts.
func Normalize(r *trcv1.HourRecord) {
	r.Counts = slices.DeleteFunc(r.Counts, func(c *trcv1.HourRecord_Count) bool { return c.GetCount() == 0 })
	slices.SortFunc(r.Counts, func(a, b *trcv1.HourRecord_Count) int { return compareKeys(keyOf(a), keyOf(b)) })
}

// Payload returns the bytes a record's signature covers:
//
//	context | member | device | hour (Unix seconds) | count of counts |
//	for each count: tool | model | token type | count
//
// Strings are prefixed with their length as a uvarint; numbers are
// big-endian 64-bit. It fails if the record isn't valid and normalized.
func Payload(member, device string, r *trcv1.HourRecord) ([]byte, error) {
	if err := Validate(r); err != nil {
		return nil, err
	}
	b := []byte(signContext)
	b = appendString(b, member)
	b = appendString(b, device)
	b = binary.BigEndian.AppendUint64(b, uint64(r.GetHourTime().GetSeconds()))
	b = binary.AppendUvarint(b, uint64(len(r.GetCounts())))
	for _, c := range r.GetCounts() {
		b = appendString(b, c.GetTool())
		b = appendString(b, c.GetModel())
		b = binary.BigEndian.AppendUint64(b, uint64(c.GetTokenType()))
		b = binary.BigEndian.AppendUint64(b, uint64(c.GetCount()))
	}
	return b, nil
}

func appendString(b []byte, s string) []byte {
	return append(binary.AppendUvarint(b, uint64(len(s))), s...)
}

// Validate checks that r is on the hour, has at most MaxCounts positive
// counts in canonical order with no duplicates, and has valid names.
func Validate(r *trcv1.HourRecord) error {
	t := r.GetHourTime()
	switch {
	case t == nil:
		return errors.New("record has no hour")
	case t.GetNanos() != 0 || t.GetSeconds()%3600 != 0:
		return fmt.Errorf("record time %v is not on the hour", t.AsTime())
	case len(r.GetCounts()) > MaxCounts:
		return fmt.Errorf("record has %d counts, more than %d", len(r.GetCounts()), MaxCounts)
	}
	for i, c := range r.GetCounts() {
		for _, name := range []string{c.GetTool(), c.GetModel()} {
			if name == "" || len(name) > MaxNameLen || !utf8.ValidString(name) {
				return fmt.Errorf("record count %d has an invalid tool or model name", i)
			}
		}
		if _, ok := trcv1.TokenType_name[int32(c.GetTokenType())]; !ok || c.GetTokenType() == trcv1.TokenType_TOKEN_TYPE_UNSPECIFIED {
			return fmt.Errorf("record count %d has token type %d", i, c.GetTokenType())
		}
		if c.GetCount() <= 0 {
			return fmt.Errorf("record count %d is %d; counts must be positive", i, c.GetCount())
		}
		if i > 0 && compareKeys(keyOf(r.GetCounts()[i-1]), keyOf(c)) >= 0 {
			return errors.New("record counts are not in canonical order, or repeat")
		}
	}
	return nil
}

// Sign normalizes r and signs it with key.
func Sign(key ed25519.PrivateKey, member, device string, r *trcv1.HourRecord) error {
	Normalize(r)
	msg, err := Payload(member, device, r)
	if err != nil {
		return err
	}
	r.Signature = ed25519.Sign(key, msg)
	return nil
}

// Verify checks r's signature with pub.
func Verify(pub ed25519.PublicKey, member, device string, r *trcv1.HourRecord) error {
	msg, err := Payload(member, device, r)
	if err != nil {
		return err
	}
	if len(pub) != ed25519.PublicKeySize || !ed25519.Verify(pub, msg, r.GetSignature()) {
		return errors.New("record signature is invalid")
	}
	return nil
}

// Hour returns the record's hour.
func Hour(r *trcv1.HourRecord) time.Time { return r.GetHourTime().AsTime().UTC() }

// Compare reports how a newer record relates to an older one for the same
// device and hour. Running totals only grow, so a valid update has every
// count at least as large.
func Compare(newer, older *trcv1.HourRecord) Relation {
	old := make(map[Key]int64, len(older.GetCounts()))
	for _, c := range older.GetCounts() {
		old[keyOf(c)] = c.GetCount()
	}
	grew := len(newer.GetCounts()) != len(older.GetCounts())
	for _, c := range newer.GetCounts() {
		prev, ok := old[keyOf(c)]
		switch {
		case !ok || c.GetCount() > prev:
			grew = true
		case c.GetCount() < prev:
			return Shrank
		}
		delete(old, keyOf(c))
	}
	if len(old) > 0 {
		return Shrank // a count disappeared
	}
	if grew {
		return Grew
	}
	return Same
}

// Relation is the result of Compare.
type Relation int

const (
	// Same means the records hold the same counts.
	Same Relation = iota
	// Grew means the newer record supersedes the older one.
	Grew
	// Shrank means some count went down, which a running total can't do.
	Shrank
)
