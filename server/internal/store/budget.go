// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Aren Patel

package store

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	bolt "go.etcd.io/bbolt"
	"google.golang.org/protobuf/proto"

	trcv1 "github.com/aren55555/token-rack-city/protocol/gen/go/trc/v1"
)

// KeepHourly is how long hourly detail survives budget pressure before
// older daily totals are deleted. It covers the web UI's 30-day views.
const KeepHourly = 35 * 24 * time.Hour

// DiskUsage returns the bytes used by the data directory.
func (s *Store) DiskUsage() (int64, error) {
	var total int64
	err := filepath.WalkDir(s.dir, func(_ string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		fi, err := d.Info()
		if err != nil {
			return err
		}
		total += fi.Size()
		return nil
	})
	return total, err
}

// Enforce frees space until the data fits the disk budget. In order, it:
//
//  1. downsamples hourly days older than KeepHourly into daily totals,
//  2. deletes the oldest month of daily totals, except the current month,
//  3. downsamples any hourly day before today.
//
// It returns what it did. If none of that is enough, it returns an error;
// the instance keeps running over budget.
func (s *Store) Enforce(now time.Time) ([]string, error) {
	s.dataMu.Lock()
	defer s.dataMu.Unlock()
	var did []string
	for {
		used, err := s.DiskUsage()
		if err != nil {
			return did, err
		}
		if used <= s.cfg.DiskBudget {
			return did, nil
		}
		days, err := s.periods("hourly", dayLayout)
		if err != nil {
			return did, err
		}
		months, err := s.periods("daily", monthLayout)
		if err != nil {
			return did, err
		}
		switch {
		case len(days) > 0 && days[0].Before(dayOf(now.Add(-KeepHourly))):
			if err := s.downsample(days[0]); err != nil {
				return did, err
			}
			did = append(did, "downsampled "+days[0].Format(dayLayout))
		case len(months) > 0 && months[0].Before(monthOf(now)):
			if err := os.Remove(s.dailyPath(months[0])); err != nil {
				return did, err
			}
			did = append(did, "deleted daily totals for "+months[0].Format(monthLayout))
		case len(days) > 0 && days[0].Before(dayOf(now)):
			if err := s.downsample(days[0]); err != nil {
				return did, err
			}
			did = append(did, "downsampled "+days[0].Format(dayLayout))
		default:
			return did, fmt.Errorf("data uses %d MB, over the %d MB disk budget, and only today's data is left; raise the budget",
				used>>20, s.cfg.DiskBudget>>20)
		}
	}
}

// downsample sums one hourly day into its month's daily totals, then
// deletes the hourly file. Each total is written, not added, so repeating
// an interrupted downsample is harmless. Callers hold dataMu.
func (s *Store) downsample(day time.Time) error {
	sums := map[string]int64{}
	err := s.withData(s.hourlyPath(day), false, func(tx *bolt.Tx) error {
		b := tx.Bucket(bucketRecords)
		if b == nil {
			return nil
		}
		return b.ForEach(func(k, v []byte) error {
			parts := strings.SplitN(string(k), "/", 3)
			if len(parts) != 3 {
				return errors.New("corrupt record key")
			}
			var r trcv1.HourRecord
			if err := proto.Unmarshal(v, &r); err != nil {
				return err
			}
			for _, c := range r.GetCounts() {
				k := dailyKey{parts[0], parts[1], c.GetTool(), c.GetModel(), day, c.GetTokenType()}
				sums[string(k.bytes())] += c.GetCount()
			}
			return nil
		})
	})
	if err != nil {
		return fmt.Errorf("reading %s: %w", day.Format(dayLayout), err)
	}
	err = s.withData(s.dailyPath(monthOf(day)), true, func(tx *bolt.Tx) error {
		b, err := tx.CreateBucketIfNotExists(bucketTotals)
		if err != nil {
			return err
		}
		for k, n := range sums {
			if err := b.Put([]byte(k), binary.BigEndian.AppendUint64(nil, uint64(n))); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	if err := s.setHourlyFloor(day.AddDate(0, 0, 1)); err != nil {
		return err
	}
	return os.Remove(s.hourlyPath(day))
}

// hourlyFloor is the first day still kept at hourly detail. Records for
// earlier days are refused, since their day was already summed.
func (s *Store) hourlyFloor() (time.Time, error) {
	var floor time.Time
	err := s.meta.View(func(tx *bolt.Tx) error {
		if b := tx.Bucket(bucketConfig).Get(keyHourlyFloor); b != nil {
			return floor.UnmarshalText(b)
		}
		return nil
	})
	return floor, err
}

func (s *Store) setHourlyFloor(day time.Time) error {
	return s.meta.Update(func(tx *bolt.Tx) error {
		var cur time.Time
		if b := tx.Bucket(bucketConfig).Get(keyHourlyFloor); b != nil {
			if err := cur.UnmarshalText(b); err != nil {
				return err
			}
		}
		if !day.After(cur) {
			return nil
		}
		b, _ := day.MarshalText()
		return tx.Bucket(bucketConfig).Put(keyHourlyFloor, b)
	})
}

// removeDownsampled deletes hourly files below the floor, left by a
// downsample interrupted before its delete.
func (s *Store) removeDownsampled() error {
	floor, err := s.hourlyFloor()
	if err != nil {
		return err
	}
	days, err := s.periods("hourly", dayLayout)
	if err != nil {
		return err
	}
	for _, d := range days {
		if d.Before(floor) {
			if err := os.Remove(s.hourlyPath(d)); err != nil {
				return err
			}
		}
	}
	return nil
}

// Retention reports the oldest data the instance still holds at each level
// of detail. A zero time means there is none.
func (s *Store) Retention() (oldestHour, oldestDay time.Time, err error) {
	s.dataMu.Lock()
	defer s.dataMu.Unlock()
	days, err := s.periods("hourly", dayLayout)
	if err != nil {
		return
	}
	if len(days) > 0 {
		oldestHour = days[0]
	}
	months, err := s.periods("daily", monthLayout)
	if err != nil {
		return
	}
	if len(months) > 0 {
		oldestDay = months[0]
	}
	return
}
