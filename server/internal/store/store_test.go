// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Aren Patel

package store

import (
	"crypto/ed25519"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"google.golang.org/protobuf/types/known/timestamppb"

	trcv1 "github.com/aren55555/token-rack-city/protocol/gen/go/trc/v1"
	"github.com/aren55555/token-rack-city/protocol/identity"
	"github.com/aren55555/token-rack-city/protocol/record"
)

var now = time.Date(2026, 11, 27, 15, 30, 0, 0, time.UTC)

func testConfig(policy LeavePolicy) Config {
	return Config{DisplayName: "Test", WebURL: "https://board.example", LeavePolicy: policy, DiskBudget: MinDiskBudget, CreateTime: now}
}

func open(t *testing.T, policy LeavePolicy) (*Store, string) {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "data")
	if err := Init(dir, testConfig(policy)); err != nil {
		t.Fatal(err)
	}
	s, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s, dir
}

func chain(t *testing.T) identity.Chain {
	t.Helper()
	_, k, _ := ed25519.GenerateKey(nil)
	return identity.Start(k, now)
}

// join creates an invite and joins with it.
func join(t *testing.T, s *Store, owner bool) *Member {
	t.Helper()
	_, code, err := s.CreateInvite(1, now.Add(time.Hour), owner, now)
	if err != nil {
		t.Fatal(err)
	}
	m, created, err := s.Join(code, chain(t), "name", now)
	if err != nil || !created {
		t.Fatalf("join: %v (created %v)", err, created)
	}
	return m
}

func TestInitOpen(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "data")
	if _, err := Open(dir); err == nil || !strings.Contains(err.Error(), "trc-server init") {
		t.Errorf("Open of an empty dir = %v", err)
	}
	bad := testConfig(DeleteData)
	bad.DiskBudget = 1 << 20
	if Init(dir, bad) == nil {
		t.Error("Init accepted a 1 MB budget")
	}
	if err := Init(dir, testConfig(DeleteData)); err != nil {
		t.Fatal(err)
	}
	if Init(dir, testConfig(DeleteData)) == nil {
		t.Error("Init overwrote an instance")
	}
	s, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if s.Config().DisplayName != "Test" {
		t.Errorf("config = %+v", s.Config())
	}
}

func TestJoin(t *testing.T) {
	s, _ := open(t, DeleteData)
	inv, code, err := s.CreateInvite(2, now.Add(time.Hour), false, now)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(code, "-") || len(code) != 14 {
		t.Errorf("code %q isn't XXXX-XXXX-XXXX", code)
	}
	if _, _, err := s.Join("AAAA-BBBB-CCCC", chain(t), "x", now); !errors.Is(err, ErrBadInvite) {
		t.Errorf("wrong code: %v", err)
	}
	if _, _, err := s.Join(code, chain(t), "late", now.Add(2*time.Hour)); !errors.Is(err, ErrBadInvite) {
		t.Errorf("expired code: %v", err)
	}

	alice := chain(t)
	m, created, err := s.Join(strings.ToLower(code), alice, "Alice", now)
	if err != nil || !created || m.ID != alice.ID() || m.Owner {
		t.Fatalf("join = %+v, %v, %v", m, created, err)
	}
	// An existing member gets its member back without a code or a use.
	again, created, err := s.Join("", alice, "ignored", now)
	if err != nil || created || again.DisplayName != "Alice" {
		t.Errorf("rejoin = %+v, %v, %v", again, created, err)
	}
	if _, _, err := s.Join(code, chain(t), "Bob", now); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.Join(code, chain(t), "Carol", now); !errors.Is(err, ErrBadInvite) {
		t.Errorf("third use of a 2-use invite: %v", err)
	}
	got, _ := s.Invite(inv.ID)
	if got.UseCount != 2 {
		t.Errorf("use count = %d", got.UseCount)
	}
	if list, _ := s.Invites(now); len(list) != 0 {
		t.Errorf("used-up invite still listed: %v", list)
	}
	if by, err := s.MemberByKey(identity.Fingerprint(alice.Current().PublicKey)); err != nil || by.ID != alice.ID() {
		t.Errorf("MemberByKey = %v, %v", by, err)
	}
}

func TestSingleOwner(t *testing.T) {
	s, _ := open(t, DeleteData)
	_, code1, _ := s.CreateInvite(1, now.Add(time.Hour), true, now)
	_, code2, _ := s.CreateInvite(1, now.Add(time.Hour), true, now)
	m, _, err := s.Join(code1, chain(t), "Owner", now)
	if err != nil || !m.Owner {
		t.Fatalf("owner join: %+v %v", m, err)
	}
	if _, _, err := s.Join(code2, chain(t), "Usurper", now); !errors.Is(err, ErrOwnerExists) {
		t.Errorf("second owner join: %v", err)
	}
	if _, _, err := s.CreateInvite(1, now.Add(time.Hour), true, now); !errors.Is(err, ErrOwnerExists) {
		t.Errorf("owner invite after the owner joined: %v", err)
	}
	if o, err := s.Owner(); err != nil || o.ID != m.ID {
		t.Errorf("Owner = %v, %v", o, err)
	}
	if s.RemoveMember(m.ID) == nil {
		t.Error("removed the owner")
	}
}

func TestRotateKey(t *testing.T) {
	s, _ := open(t, DeleteData)
	_, k, _ := ed25519.GenerateKey(nil)
	c := identity.Start(k, now)
	_, code, _ := s.CreateInvite(1, now.Add(time.Hour), false, now)
	s.Join(code, c, "A", now)
	_, k2, _ := ed25519.GenerateKey(nil)
	c2, _ := c.Rotate(k, k2, now)
	if _, err := s.RotateKey(c.ID(), c2); err != nil {
		t.Fatal(err)
	}
	m, _ := s.MemberByKey(identity.Fingerprint(c2.Current().PublicKey))
	if m == nil || len(m.Chain) != 2 {
		t.Fatalf("new key not found: %+v", m)
	}
	if _, err := s.RotateKey(c.ID(), chain(t)); err == nil {
		t.Error("accepted a chain that doesn't continue the stored one")
	}
	// A stale, shorter chain leaves the longer one in place.
	if m, _ := s.RotateKey(c.ID(), c); len(m.Chain) != 2 {
		t.Error("shorter chain replaced the longer one")
	}
}

func rec(hour time.Time, counts ...int64) *trcv1.HourRecord {
	r := &trcv1.HourRecord{HourTime: timestamppb.New(hour)}
	for i, n := range counts {
		r.Counts = append(r.Counts, &trcv1.HourRecord_Count{Tool: "claude-code", Model: "m", TokenType: trcv1.TokenType(i + 1), Count: n})
	}
	record.Normalize(r)
	return r
}

func output(t *testing.T, s *Store, member string, from, to time.Time) int64 {
	t.Helper()
	tot, err := s.Totals(from, to)
	if err != nil {
		t.Fatal(err)
	}
	return tot[TotalKey{member, "claude-code", "m", trcv1.TokenType_OUTPUT}]
}

func TestReportMerges(t *testing.T) {
	s, _ := open(t, DeleteData)
	m := join(t, s, false)
	h := now.Truncate(time.Hour)
	all := func() int64 { return output(t, s, m.ID, time.Time{}, now.Add(24*time.Hour)) }

	res, err := s.Report(m.ID, "laptop", []*trcv1.HourRecord{rec(h, 1, 10), rec(h.Add(-time.Hour), 1, 5)}, now)
	if err != nil || res.Accepted != 2 {
		t.Fatalf("report: %+v %v", res, err)
	}
	s.Report(m.ID, "desktop", []*trcv1.HourRecord{rec(h, 1, 100)}, now)
	if got := all(); got != 115 {
		t.Errorf("output across devices = %d, want 115", got)
	}
	// A retry and a growth are fine; a shrink and the future are refused.
	res, _ = s.Report(m.ID, "laptop", []*trcv1.HourRecord{
		rec(h, 1, 10),
		rec(h.Add(-time.Hour), 1, 7),
		rec(h.Add(-2*time.Hour), 1, 3),
	}, now)
	if res.Accepted != 3 {
		t.Errorf("accepted %d of 3", res.Accepted)
	}
	res, _ = s.Report(m.ID, "laptop", []*trcv1.HourRecord{rec(h, 1, 9), rec(h.Add(3*time.Hour), 1, 1)}, now)
	if res.Accepted != 0 || len(res.Rejected) != 2 {
		t.Errorf("shrink and future: %+v", res)
	}
	if got := all(); got != 120 {
		t.Errorf("output = %d, want 120 (10+7+3 laptop, 100 desktop)", got)
	}
	if got := output(t, s, m.ID, h, h.Add(time.Hour)); got != 110 {
		t.Errorf("one hour = %d, want 110", got)
	}
	devs, _ := s.Devices(m.ID)
	if len(devs) != 2 {
		t.Errorf("devices = %v", devs)
	}
	if got, _ := s.Member(m.ID); !got.LastReportTime.Equal(now) {
		t.Errorf("last report time = %v", got.LastReportTime)
	}
}

func TestRemoveDeletesData(t *testing.T) {
	s, _ := open(t, DeleteData)
	join(t, s, true)
	m := join(t, s, false)
	s.Report(m.ID, "laptop", []*trcv1.HourRecord{rec(now.Truncate(time.Hour), 1, 10)}, now)
	if err := s.RemoveMember(m.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Member(m.ID); !errors.Is(err, ErrNotFound) {
		t.Errorf("member still there: %v", err)
	}
	if _, err := s.MemberByKey(identity.Fingerprint(m.Chain.Current().PublicKey)); !errors.Is(err, ErrNotFound) {
		t.Errorf("key still mapped: %v", err)
	}
	if got := output(t, s, m.ID, time.Time{}, now.Add(time.Hour)); got != 0 {
		t.Errorf("usage survived removal: %d", got)
	}
}

func TestRemoveKeepsInactive(t *testing.T) {
	s, _ := open(t, KeepInactive)
	m := join(t, s, false)
	s.Report(m.ID, "laptop", []*trcv1.HourRecord{rec(now.Truncate(time.Hour), 1, 10)}, now)
	if err := s.RemoveMember(m.ID); err != nil {
		t.Fatal(err)
	}
	got, _ := s.Member(m.ID)
	if !got.Inactive {
		t.Error("member not inactive")
	}
	if ms, _ := s.Members(); len(ms) != 0 {
		t.Errorf("inactive member listed: %v", ms)
	}
	if output(t, s, m.ID, time.Time{}, now.Add(time.Hour)) != 10 {
		t.Error("usage was deleted under the keep policy")
	}
	if _, _, err := s.Join("", m.Chain, "back", now); !errors.Is(err, ErrBadInvite) {
		t.Errorf("inactive member rejoined without an invite: %v", err)
	}
	_, code, _ := s.CreateInvite(1, now.Add(time.Hour), false, now)
	back, created, err := s.Join(code, m.Chain, "Back", now)
	if err != nil || !created || back.Inactive || back.DisplayName != "Back" {
		t.Errorf("rejoin with invite: %+v %v %v", back, created, err)
	}
}

func TestDownsample(t *testing.T) {
	s, dir := open(t, DeleteData)
	m := join(t, s, false)
	old := time.Date(2026, 10, 1, 9, 0, 0, 0, time.UTC)
	s.Report(m.ID, "laptop", []*trcv1.HourRecord{rec(old, 1, 10), rec(old.Add(time.Hour), 1, 5)}, now)
	s.Report(m.ID, "desktop", []*trcv1.HourRecord{rec(old, 1, 100)}, now)
	s.Report(m.ID, "laptop", []*trcv1.HourRecord{rec(now.Truncate(time.Hour), 1, 1)}, now)
	all := func() int64 { return output(t, s, m.ID, time.Time{}, now.Add(time.Hour)) }
	before := all()

	s.dataMu.Lock()
	err := s.downsample(dayOf(old))
	s.dataMu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	if got := all(); got != before {
		t.Errorf("total after downsampling = %d, want %d", got, before)
	}
	if _, err := os.Stat(s.hourlyPath(dayOf(old))); !os.IsNotExist(err) {
		t.Error("hourly file kept after downsampling")
	}
	res, _ := s.Report(m.ID, "laptop", []*trcv1.HourRecord{rec(old, 1, 20)}, now)
	if len(res.Old) != 1 || res.Accepted != 0 {
		t.Errorf("report into a downsampled day: %+v", res)
	}
	// Repeating an interrupted downsample doesn't double count.
	s.dataMu.Lock()
	s.downsample(dayOf(old))
	s.dataMu.Unlock()
	if got := all(); got != before {
		t.Errorf("total after repeating the downsample = %d, want %d", got, before)
	}

	// A crash between the floor update and the delete leaves the file; Open
	// removes it.
	s.Close()
	stale := filepath.Join(dir, "hourly", dayOf(old).Format(dayLayout)+".db")
	os.WriteFile(stale, nil, 0o600)
	s2, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer s2.Close()
	if _, err := os.Stat(stale); !os.IsNotExist(err) {
		t.Error("leftover hourly file below the floor survived Open")
	}
	hour, day, _ := s2.Retention()
	if !hour.Equal(dayOf(now)) || !day.Equal(monthOf(old)) {
		t.Errorf("retention = %v, %v", hour, day)
	}
}

func TestEnforceOrder(t *testing.T) {
	s, _ := open(t, DeleteData)
	m := join(t, s, false)
	ancient := time.Date(2026, 9, 1, 9, 0, 0, 0, time.UTC)  // older than KeepHourly
	recent := time.Date(2026, 11, 20, 9, 0, 0, 0, time.UTC) // within KeepHourly
	for _, h := range []time.Time{ancient, recent, now.Truncate(time.Hour)} {
		s.Report(m.ID, "laptop", []*trcv1.HourRecord{rec(h, 1, 10)}, now)
	}
	s.cfg.DiskBudget = 1 // nothing fits
	did, err := s.Enforce(now)
	want := []string{"downsampled 2026-09-01", "deleted daily totals for 2026-09", "downsampled 2026-11-20"}
	if strings.Join(did, "; ") != strings.Join(want, "; ") {
		t.Errorf("Enforce did\n  %q\nwant\n  %q", did, want)
	}
	if err == nil || !strings.Contains(err.Error(), "raise the budget") {
		t.Errorf("Enforce over budget with only today left: %v", err)
	}
	if got := output(t, s, m.ID, time.Time{}, now.Add(time.Hour)); got != 20 {
		t.Errorf("output after enforcing = %d, want 20 (recent, now daily, plus today)", got)
	}

	s.cfg.DiskBudget = 1 << 30
	if did, err := s.Enforce(now); err != nil || len(did) != 0 {
		t.Errorf("Enforce within budget: %v %v", did, err)
	}
}

func TestDailyKeyRoundTrip(t *testing.T) {
	k := dailyKey{"member", "device", "tool/with/slashes", "model", dayOf(now), trcv1.TokenType_REASONING}
	got, err := parseDailyKey(k.bytes())
	if err != nil || got != k {
		t.Errorf("round trip = %+v, %v", got, err)
	}
}

func TestSessions(t *testing.T) {
	s, _ := open(t, DeleteData)
	m := join(t, s, false)
	token, err := s.CreateSession(m.ID, time.Hour, now)
	if err != nil {
		t.Fatal(err)
	}
	if ss, err := s.Session(token, now.Add(time.Minute)); err != nil || ss.Member != m.ID {
		t.Fatalf("Session = %+v, %v", ss, err)
	}
	if _, err := s.Session(token, now.Add(time.Hour)); !errors.Is(err, ErrNotFound) {
		t.Errorf("expired session: %v", err)
	}
	if _, err := s.Session("nope", now); !errors.Is(err, ErrNotFound) {
		t.Errorf("unknown session: %v", err)
	}
	if err := s.DeleteSession(token); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Session(token, now); !errors.Is(err, ErrNotFound) {
		t.Errorf("deleted session: %v", err)
	}
}

func TestPasskeysAndRemoval(t *testing.T) {
	for _, policy := range []LeavePolicy{DeleteData, KeepInactive} {
		s, _ := open(t, policy)
		join(t, s, true)
		m := join(t, s, false)
		other := join(t, s, false)
		for i, who := range []string{m.ID, m.ID, other.ID} {
			if err := s.PutPasskey(Passkey{ID: []byte{byte(i)}, Member: who, CreateTime: now.Add(time.Duration(i) * time.Minute)}); err != nil {
				t.Fatal(err)
			}
		}
		ps, err := s.Passkeys(m.ID)
		if err != nil || len(ps) != 2 || ps[0].ID[0] != 0 {
			t.Fatalf("Passkeys = %+v, %v", ps, err)
		}
		if err := s.DeletePasskey(m.ID, []byte{2}); !errors.Is(err, ErrNotFound) {
			t.Errorf("deleted another member's passkey: %v", err)
		}
		token, _ := s.CreateSession(m.ID, time.Hour, now)
		keep, _ := s.CreateSession(other.ID, time.Hour, now)

		if err := s.RemoveMember(m.ID); err != nil {
			t.Fatal(err)
		}
		if ps, _ := s.Passkeys(m.ID); len(ps) != 0 {
			t.Errorf("%s: removed member keeps passkeys", policy)
		}
		if _, err := s.Session(token, now); !errors.Is(err, ErrNotFound) {
			t.Errorf("%s: removed member stays signed in", policy)
		}
		if _, err := s.Session(keep, now); err != nil {
			t.Errorf("%s: another member was signed out", policy)
		}
		if p, err := s.Passkey([]byte{2}); err != nil || p.Member != other.ID {
			t.Errorf("%s: another member's passkey: %v", policy, err)
		}
		all, _ := s.AllMembers()
		active, _ := s.Members()
		if want := map[LeavePolicy]int{DeleteData: 2, KeepInactive: 3}[policy]; len(all) != want || len(active) != 2 {
			t.Errorf("%s: %d members, %d active", policy, len(all), len(active))
		}
	}
}

func TestScan(t *testing.T) {
	s, _ := open(t, DeleteData)
	m := join(t, s, false)
	h := now.Truncate(time.Hour)
	if _, err := s.Report(m.ID, "d1", []*trcv1.HourRecord{rec(h, 1, 2), rec(h.Add(-time.Hour), 3)}, now); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Report(m.ID, "d2", []*trcv1.HourRecord{rec(h, 10)}, now); err != nil {
		t.Fatal(err)
	}
	var got []Point
	if err := s.Scan(h, h.Add(time.Hour), func(p Point) { got = append(got, p) }); err != nil {
		t.Fatal(err)
	}
	var sum int64
	for _, p := range got {
		if !p.Time.Equal(h) || p.Daily || p.Member != m.ID {
			t.Errorf("point %+v", p)
		}
		sum += p.Count
	}
	if len(got) != 3 || sum != 13 {
		t.Errorf("scan = %+v", got)
	}
}
