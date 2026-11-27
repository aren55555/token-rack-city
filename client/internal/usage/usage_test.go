// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Aren Patel

package usage

import (
	"testing"
	"time"
)

func TestSubClampsAndMax(t *testing.T) {
	a := Tokens{Input: 5, Output: 10, CacheRead: 1}
	b := Tokens{Input: 7, Output: 4, Reasoning: 2}
	if got, want := a.Sub(b), (Tokens{Output: 6, CacheRead: 1}); got != want {
		t.Errorf("Sub = %+v, want %+v", got, want)
	}
	if got, want := a.Max(b), (Tokens{Input: 7, Output: 10, CacheRead: 1, Reasoning: 2}); got != want {
		t.Errorf("Max = %+v, want %+v", got, want)
	}
}

func TestAddAndSum(t *testing.T) {
	tt := Totals{}
	t0 := time.Date(2026, 11, 1, 10, 59, 0, 0, time.FixedZone("x", 3600))
	tt.Add(Delta{Tool: "t", Model: "m", Time: t0, Tokens: Tokens{Output: 3, Input: 1}})
	tt.Add(Delta{Tool: "t", Model: "m", Time: t0.Add(time.Minute), Tokens: Tokens{Output: 4}})
	if len(tt) != 3 {
		t.Fatalf("expected 3 counters (two hours of output, one of input), got %v", tt)
	}
	h := time.Date(2026, 11, 1, 9, 0, 0, 0, time.UTC).Unix() // 10:59+01:00 is 09:59 UTC
	if tt[Key{"t", "m", Output, h}] != 3 {
		t.Errorf("hour bucketing is not UTC: %v", tt)
	}
	all := tt.Sum(time.Time{})[Series{"t", "m"}]
	if all.Output != 7 || all.Input != 1 {
		t.Errorf("Sum(all) = %+v", all)
	}
	recent := tt.Sum(t0.Add(time.Minute))[Series{"t", "m"}]
	if recent.Output != 4 || recent.Input != 0 {
		t.Errorf("Sum(recent) = %+v", recent)
	}
}
