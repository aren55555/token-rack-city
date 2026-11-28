// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Aren Patel

package record

import (
	"crypto/ed25519"
	"testing"
	"time"

	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"

	trcv1 "github.com/aren55555/token-rack-city/protocol/gen/go/trc/v1"
)

var hour = time.Date(2026, 11, 27, 13, 0, 0, 0, time.UTC)

func count(tool, model string, t trcv1.TokenType, n int64) *trcv1.HourRecord_Count {
	return &trcv1.HourRecord_Count{Tool: tool, Model: model, TokenType: t, Count: n}
}

func sample() *trcv1.HourRecord {
	return &trcv1.HourRecord{
		HourTime: timestamppb.New(hour),
		Counts: []*trcv1.HourRecord_Count{
			count("codex", "gpt-5.1", trcv1.TokenType_OUTPUT, 7),
			count("claude-code", "claude-opus-5-5", trcv1.TokenType_OUTPUT, 50),
			count("claude-code", "claude-opus-5-5", trcv1.TokenType_INPUT, 10),
			count("claude-code", "claude-opus-5-5", trcv1.TokenType_REASONING, 0),
		},
	}
}

func TestSignVerify(t *testing.T) {
	pub, key, _ := ed25519.GenerateKey(nil)
	r := sample()
	if err := Sign(key, "member", "device", r); err != nil {
		t.Fatal(err)
	}
	if len(r.Counts) != 3 || r.Counts[0].Tool != "claude-code" || r.Counts[0].TokenType != trcv1.TokenType_INPUT {
		t.Errorf("Sign didn't normalize: %v", r.Counts)
	}
	if err := Verify(pub, "member", "device", r); err != nil {
		t.Fatal(err)
	}
	// Survives a protobuf round trip.
	b, _ := proto.Marshal(r)
	var back trcv1.HourRecord
	proto.Unmarshal(b, &back)
	if err := Verify(pub, "member", "device", &back); err != nil {
		t.Errorf("after round trip: %v", err)
	}

	for name, mutate := range map[string]func(r *trcv1.HourRecord){
		"count":  func(r *trcv1.HourRecord) { r.Counts[1].Count++ },
		"model":  func(r *trcv1.HourRecord) { r.Counts[1].Model = "claude-opus-5-6" },
		"type":   func(r *trcv1.HourRecord) { r.Counts[1].TokenType = trcv1.TokenType_CACHE_READ },
		"hour":   func(r *trcv1.HourRecord) { r.HourTime = timestamppb.New(hour.Add(time.Hour)) },
		"extra":  func(r *trcv1.HourRecord) { r.Counts = append(r.Counts, count("zz", "m", trcv1.TokenType_INPUT, 1)) },
		"signer": func(r *trcv1.HourRecord) { _, k, _ := ed25519.GenerateKey(nil); Sign(k, "member", "device", r) },
	} {
		c := proto.Clone(r).(*trcv1.HourRecord)
		mutate(c)
		if Verify(pub, "member", "device", c) == nil {
			t.Errorf("%s: tampered record verified", name)
		}
	}
	if Verify(pub, "member", "other-device", r) == nil {
		t.Error("record verified for another device")
	}
	if Verify(pub, "other", "device", r) == nil {
		t.Error("record verified for another member")
	}
}

func TestValidate(t *testing.T) {
	ok := sample()
	Normalize(ok)
	if err := Validate(ok); err != nil {
		t.Fatal(err)
	}
	long := make([]byte, MaxNameLen+1)
	for i := range long {
		long[i] = 'a'
	}
	for name, mutate := range map[string]func(r *trcv1.HourRecord){
		"off the hour": func(r *trcv1.HourRecord) { r.HourTime = timestamppb.New(hour.Add(time.Minute)) },
		"no hour":      func(r *trcv1.HourRecord) { r.HourTime = nil },
		"unsorted":     func(r *trcv1.HourRecord) { r.Counts[0], r.Counts[1] = r.Counts[1], r.Counts[0] },
		"duplicate":    func(r *trcv1.HourRecord) { r.Counts[1] = r.Counts[0] },
		"negative":     func(r *trcv1.HourRecord) { r.Counts[0].Count = -1 },
		"zero":         func(r *trcv1.HourRecord) { r.Counts[0].Count = 0 },
		"no type":      func(r *trcv1.HourRecord) { r.Counts[0].TokenType = 0 },
		"unknown type": func(r *trcv1.HourRecord) { r.Counts[0].TokenType = 99 },
		"empty tool":   func(r *trcv1.HourRecord) { r.Counts[0].Tool = "" },
		"long model":   func(r *trcv1.HourRecord) { r.Counts[0].Model = string(long) },
		"bad utf8":     func(r *trcv1.HourRecord) { r.Counts[0].Model = "\xff" },
	} {
		c := proto.Clone(ok).(*trcv1.HourRecord)
		mutate(c)
		if Validate(c) == nil {
			t.Errorf("%s: invalid record accepted", name)
		}
	}
}

func TestCompare(t *testing.T) {
	older := sample()
	Normalize(older)
	cases := map[string]struct {
		mutate func(r *trcv1.HourRecord)
		want   Relation
	}{
		"same":       {func(*trcv1.HourRecord) {}, Same},
		"grew":       {func(r *trcv1.HourRecord) { r.Counts[0].Count++ }, Grew},
		"new model":  {func(r *trcv1.HourRecord) { r.Counts = append(r.Counts, count("zz", "m", 1, 1)) }, Grew},
		"shrank":     {func(r *trcv1.HourRecord) { r.Counts[0].Count-- }, Shrank},
		"lost count": {func(r *trcv1.HourRecord) { r.Counts = r.Counts[1:] }, Shrank},
		"mixed":      {func(r *trcv1.HourRecord) { r.Counts[0].Count++; r.Counts[1].Count-- }, Shrank},
	}
	for name, c := range cases {
		newer := proto.Clone(older).(*trcv1.HourRecord)
		c.mutate(newer)
		if got := Compare(newer, older); got != c.want {
			t.Errorf("%s: Compare = %d, want %d", name, got, c.want)
		}
	}
}
