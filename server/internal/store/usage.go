// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Aren Patel

package store

import (
	"encoding/binary"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	bolt "go.etcd.io/bbolt"
	"google.golang.org/protobuf/proto"

	trcv1 "github.com/aren55555/token-rack-city/protocol/gen/go/trc/v1"
	"github.com/aren55555/token-rack-city/protocol/record"
)

const (
	dayLayout   = "2006-01-02"
	monthLayout = "2006-01"
)

var (
	bucketRecords = []byte("records") // in hourly files
	bucketTotals  = []byte("totals")  // in daily files
)

// MaxFutureSkew is how far ahead of the server's clock a record's hour may
// be.
const MaxFutureSkew = time.Hour

// Device is one install reporting a member's usage.
type Device struct {
	Member         string    `json:"member"`
	ID             string    `json:"id"`
	CreateTime     time.Time `json:"create_time"`
	LastReportTime time.Time `json:"last_report_time"`
}

// ReportResult says what happened to each reported hour.
type ReportResult struct {
	Accepted int
	// Old hours are older than the instance keeps at hourly detail.
	Old []time.Time
	// Rejected hours had a count go down, or were in the future.
	Rejected []time.Time
}

func (s *Store) hourlyPath(day time.Time) string {
	return filepath.Join(s.dir, "hourly", day.Format(dayLayout)+".db")
}

func (s *Store) dailyPath(month time.Time) string {
	return filepath.Join(s.dir, "daily", month.Format(monthLayout)+".db")
}

func dayOf(t time.Time) time.Time {
	y, m, d := t.UTC().Date()
	return time.Date(y, m, d, 0, 0, 0, 0, time.UTC)
}

func monthOf(t time.Time) time.Time {
	y, m, _ := t.UTC().Date()
	return time.Date(y, m, 1, 0, 0, 0, 0, time.UTC)
}

func recordKey(member, device string, hour time.Time) []byte {
	k := []byte(member + "/" + device + "/")
	return binary.BigEndian.AppendUint64(k, uint64(hour.Unix()))
}

// Report stores a device's verified hour records.
func (s *Store) Report(member, device string, recs []*trcv1.HourRecord, now time.Time) (ReportResult, error) {
	var res ReportResult
	s.dataMu.Lock()
	defer s.dataMu.Unlock()
	floor, err := s.hourlyFloor()
	if err != nil {
		return res, err
	}
	byDay := map[time.Time][]*trcv1.HourRecord{}
	for _, r := range recs {
		h := record.Hour(r)
		switch {
		case h.After(now.Add(MaxFutureSkew)):
			res.Rejected = append(res.Rejected, h)
		case dayOf(h).Before(floor):
			res.Old = append(res.Old, h)
		default:
			byDay[dayOf(h)] = append(byDay[dayOf(h)], r)
		}
	}
	for day, rs := range byDay {
		err := s.withData(s.hourlyPath(day), true, func(tx *bolt.Tx) error {
			b, err := tx.CreateBucketIfNotExists(bucketRecords)
			if err != nil {
				return err
			}
			for _, r := range rs {
				key := recordKey(member, device, record.Hour(r))
				if old := b.Get(key); old != nil {
					var prev trcv1.HourRecord
					if err := proto.Unmarshal(old, &prev); err != nil {
						return err
					}
					switch record.Compare(r, &prev) {
					case record.Same:
						res.Accepted++
						continue
					case record.Shrank:
						res.Rejected = append(res.Rejected, record.Hour(r))
						continue
					}
				}
				data, err := proto.Marshal(r)
				if err != nil {
					return err
				}
				if err := b.Put(key, data); err != nil {
					return err
				}
				res.Accepted++
			}
			return nil
		})
		if err != nil {
			return res, err
		}
	}
	err = s.meta.Update(func(tx *bolt.Tx) error {
		devices := tx.Bucket(bucketDevices)
		key := []byte(member + "/" + device)
		d := Device{Member: member, ID: device, CreateTime: now.UTC()}
		if err := getJSON(devices, key, &d); err != nil && !errors.Is(err, ErrNotFound) {
			return err
		}
		d.LastReportTime = now.UTC()
		if err := putJSON(devices, key, d); err != nil {
			return err
		}
		var m Member
		if err := getJSON(tx.Bucket(bucketMembers), []byte(member), &m); err != nil {
			return err
		}
		m.LastReportTime = now.UTC()
		return putJSON(tx.Bucket(bucketMembers), []byte(member), m)
	})
	return res, err
}

// withData opens a data file for one transaction. Callers hold dataMu.
func (s *Store) withData(path string, write bool, fn func(*bolt.Tx) error) error {
	if !write {
		if _, err := os.Stat(path); err != nil {
			return nil // nothing stored for this period
		}
	}
	db, err := bolt.Open(path, 0o600, boltOptions())
	if err != nil {
		return err
	}
	if write {
		err = db.Update(fn)
	} else {
		err = db.View(fn)
	}
	return errors.Join(err, db.Close())
}

// Device returns a device.
func (s *Store) Device(member, device string) (*Device, error) {
	var d Device
	err := s.meta.View(func(tx *bolt.Tx) error {
		return getJSON(tx.Bucket(bucketDevices), []byte(member+"/"+device), &d)
	})
	if err != nil {
		return nil, err
	}
	return &d, nil
}

// Devices returns a member's devices.
func (s *Store) Devices(member string) ([]Device, error) {
	var out []Device
	err := s.meta.View(func(tx *bolt.Tx) error {
		c := tx.Bucket(bucketDevices).Cursor()
		prefix := []byte(member + "/")
		for k, v := c.Seek(prefix); k != nil && strings.HasPrefix(string(k), string(prefix)); k, v = c.Next() {
			var d Device
			if err := jsonUnmarshal(v, &d); err != nil {
				return err
			}
			out = append(out, d)
		}
		return nil
	})
	return out, err
}

// TotalKey groups usage totals.
type TotalKey struct {
	Member, Tool, Model string
	Type                trcv1.TokenType
}

// Point is one count from Scan.
type Point struct {
	Member, Tool, Model string
	Type                trcv1.TokenType
	// Time is the hour, or for downsampled data the day (UTC midnight).
	Time  time.Time
	Daily bool
	Count int64
}

// Scan calls fn for every count in [from, to), one call per device, hour
// (or day), tool, model and token type. Hours count while
// they're kept at hourly detail; downsampled days count whole if they
// start in the range.
func (s *Store) Scan(from, to time.Time, fn func(Point)) error {
	s.dataMu.Lock()
	defer s.dataMu.Unlock()
	days, err := s.periods("hourly", dayLayout)
	if err != nil {
		return err
	}
	for _, day := range days {
		if !day.Before(to) || !day.Add(24*time.Hour).After(from) {
			continue
		}
		err := s.withData(s.hourlyPath(day), false, func(tx *bolt.Tx) error {
			b := tx.Bucket(bucketRecords)
			if b == nil {
				return nil
			}
			return b.ForEach(func(k, v []byte) error {
				member, _, _ := strings.Cut(string(k), "/")
				var r trcv1.HourRecord
				if err := proto.Unmarshal(v, &r); err != nil {
					return err
				}
				h := record.Hour(&r)
				if h.Before(from) || !h.Before(to) {
					return nil
				}
				for _, c := range r.GetCounts() {
					fn(Point{Member: member, Tool: c.GetTool(), Model: c.GetModel(), Type: c.GetTokenType(), Time: h, Count: c.GetCount()})
				}
				return nil
			})
		})
		if err != nil {
			return err
		}
	}
	months, err := s.periods("daily", monthLayout)
	if err != nil {
		return err
	}
	for _, month := range months {
		if !month.Before(to) || !month.AddDate(0, 1, 0).After(from) {
			continue
		}
		err := s.withData(s.dailyPath(month), false, func(tx *bolt.Tx) error {
			b := tx.Bucket(bucketTotals)
			if b == nil {
				return nil
			}
			return b.ForEach(func(k, v []byte) error {
				dk, err := parseDailyKey(k)
				if err != nil {
					return err
				}
				if dk.day.Before(from) || !dk.day.Before(to) {
					return nil
				}
				fn(Point{Member: dk.member, Tool: dk.tool, Model: dk.model, Type: dk.typ, Time: dk.day, Daily: true, Count: int64(binary.BigEndian.Uint64(v))})
				return nil
			})
		})
		if err != nil {
			return err
		}
	}
	return nil
}

// Totals sums every device's usage in [from, to), as Scan counts it.
func (s *Store) Totals(from, to time.Time) (map[TotalKey]int64, error) {
	out := map[TotalKey]int64{}
	err := s.Scan(from, to, func(p Point) { out[TotalKey{p.Member, p.Tool, p.Model, p.Type}] += p.Count })
	if err != nil {
		return nil, err
	}
	return out, nil
}

// periods lists the data files in sub, oldest first.
func (s *Store) periods(sub, layout string) ([]time.Time, error) {
	entries, err := os.ReadDir(filepath.Join(s.dir, sub))
	if err != nil {
		return nil, err
	}
	var out []time.Time
	for _, e := range entries {
		name, ok := strings.CutSuffix(e.Name(), ".db")
		if !ok {
			continue
		}
		if t, err := time.Parse(layout, name); err == nil {
			out = append(out, t)
		}
	}
	slices.SortFunc(out, time.Time.Compare)
	return out, nil
}

// dailyKey is a key in a daily file:
//
//	member/device/YYYY-MM-DD/tool \x00 model \x00 type
type dailyKey struct {
	member, device, tool, model string
	day                         time.Time
	typ                         trcv1.TokenType
}

func (k dailyKey) bytes() []byte {
	return []byte(k.member + "/" + k.device + "/" + k.day.Format(dayLayout) + "/" + k.tool + "\x00" + k.model + "\x00" + string(rune('0'+k.typ)))
}

func parseDailyKey(b []byte) (dailyKey, error) {
	var k dailyKey
	parts := strings.SplitN(string(b), "/", 4)
	if len(parts) != 4 {
		return k, errors.New("corrupt daily key")
	}
	day, err := time.Parse(dayLayout, parts[2])
	if err != nil {
		return k, err
	}
	rest := strings.Split(parts[3], "\x00")
	if len(rest) != 3 || len(rest[2]) != 1 {
		return k, errors.New("corrupt daily key")
	}
	return dailyKey{parts[0], parts[1], rest[0], rest[1], day, trcv1.TokenType(rest[2][0] - '0')}, nil
}

// deleteUsage deletes a member's records from every data file.
func (s *Store) deleteUsage(member string) error {
	s.dataMu.Lock()
	defer s.dataMu.Unlock()
	prefix := []byte(member + "/")
	for _, sub := range []struct {
		dir, layout string
		path        func(time.Time) string
		bucket      []byte
	}{
		{"hourly", dayLayout, s.hourlyPath, bucketRecords},
		{"daily", monthLayout, s.dailyPath, bucketTotals},
	} {
		periods, err := s.periods(sub.dir, sub.layout)
		if err != nil {
			return err
		}
		for _, p := range periods {
			err := s.withData(sub.path(p), true, func(tx *bolt.Tx) error {
				if b := tx.Bucket(sub.bucket); b != nil {
					return deletePrefix(b, prefix)
				}
				return nil
			})
			if err != nil {
				return err
			}
		}
	}
	return nil
}
