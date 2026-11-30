// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Aren Patel

// Package store keeps an instance's data on disk, within a disk budget.
//
// The data directory holds:
//
//	instance.db         members, invites, devices and settings
//	hourly/YYYY-MM-DD.db  signed hour records for one UTC day
//	daily/YYYY-MM.db      daily totals for one month, made by downsampling
//
// Data files are whole bbolt databases per period, so deleting the oldest
// period frees its space at once.
package store

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sync"
	"time"

	bolt "go.etcd.io/bbolt"
)

// LeavePolicy decides what happens to a member's usage when they leave.
type LeavePolicy string

const (
	DeleteData   LeavePolicy = "delete"
	KeepInactive LeavePolicy = "keep"
)

// Config is an instance's settings.
type Config struct {
	DisplayName string      `json:"display_name"`
	WebURL      string      `json:"web_url"` // e.g. https://board.example.com
	LeavePolicy LeavePolicy `json:"leave_policy"`
	DiskBudget  int64       `json:"disk_budget"` // bytes
	CreateTime  time.Time   `json:"create_time"`
}

// Validate checks c before it is saved.
func (c Config) Validate() error {
	switch {
	case c.DisplayName == "":
		return errors.New("instance needs a display name")
	case c.WebURL == "":
		return errors.New("instance needs a web URL")
	case c.LeavePolicy != DeleteData && c.LeavePolicy != KeepInactive:
		return fmt.Errorf("leave policy must be %q or %q", DeleteData, KeepInactive)
	case c.DiskBudget < MinDiskBudget:
		return fmt.Errorf("disk budget must be at least %d MB", MinDiskBudget>>20)
	}
	return nil
}

// MinDiskBudget is the smallest disk budget an instance accepts.
const MinDiskBudget = 10 << 20

// Bucket names in instance.db.
var (
	bucketConfig      = []byte("config")
	bucketMembers     = []byte("members")
	bucketKeys        = []byte("keys")
	bucketInvites     = []byte("invites")
	bucketInviteCodes = []byte("invite_codes")
	bucketDevices     = []byte("devices")
)

var keyConfig = []byte("config")
var keyHourlyFloor = []byte("hourly_floor")

// ErrNotFound reports a missing member, invite or device.
var ErrNotFound = errors.New("not found")

// Store is an open data directory.
type Store struct {
	dir  string
	meta *bolt.DB
	cfg  Config

	// dataMu serializes access to the hourly and daily files, which are
	// opened per operation.
	dataMu sync.Mutex
}

const metaFile = "instance.db"

func boltOptions() *bolt.Options { return &bolt.Options{Timeout: 2 * time.Second} }

// Init creates a data directory for a new instance. It fails if dir
// already holds one.
func Init(dir string, cfg Config) error {
	if err := cfg.Validate(); err != nil {
		return err
	}
	path := filepath.Join(dir, metaFile)
	if _, err := os.Stat(path); err == nil {
		return fmt.Errorf("%s already holds an instance", dir)
	}
	for _, d := range []string{dir, filepath.Join(dir, "hourly"), filepath.Join(dir, "daily")} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			return err
		}
	}
	db, err := bolt.Open(path, 0o600, boltOptions())
	if err != nil {
		return err
	}
	defer db.Close()
	return db.Update(func(tx *bolt.Tx) error {
		for _, name := range [][]byte{bucketConfig, bucketMembers, bucketKeys, bucketInvites, bucketInviteCodes, bucketDevices, bucketSessions, bucketPasskeys} {
			if _, err := tx.CreateBucket(name); err != nil {
				return err
			}
		}
		b, _ := json.Marshal(cfg)
		return tx.Bucket(bucketConfig).Put(keyConfig, b)
	})
}

// Open opens an initialized data directory and removes leftovers of an
// interrupted downsampling.
func Open(dir string) (*Store, error) {
	path := filepath.Join(dir, metaFile)
	if _, err := os.Stat(path); errors.Is(err, fs.ErrNotExist) {
		return nil, fmt.Errorf("%s has no instance; run \"trc-server init\" first", dir)
	}
	db, err := bolt.Open(path, 0o600, boltOptions())
	if err != nil {
		return nil, fmt.Errorf("opening %s: %w", path, err)
	}
	s := &Store{dir: dir, meta: db}
	err = db.View(func(tx *bolt.Tx) error {
		return json.Unmarshal(tx.Bucket(bucketConfig).Get(keyConfig), &s.cfg)
	})
	if err != nil {
		db.Close()
		return nil, fmt.Errorf("reading instance settings: %w", err)
	}
	// Buckets added after an instance was made.
	err = db.Update(func(tx *bolt.Tx) error {
		for _, name := range [][]byte{bucketSessions, bucketPasskeys} {
			if _, err := tx.CreateBucketIfNotExists(name); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		db.Close()
		return nil, err
	}
	if err := s.removeDownsampled(); err != nil {
		db.Close()
		return nil, err
	}
	return s, nil
}

// Close closes the store.
func (s *Store) Close() error { return s.meta.Close() }

// Config returns the instance's settings.
func (s *Store) Config() Config { return s.cfg }

func getJSON(b *bolt.Bucket, key []byte, v any) error {
	data := b.Get(key)
	if data == nil {
		return ErrNotFound
	}
	return json.Unmarshal(data, v)
}

func putJSON(b *bolt.Bucket, key []byte, v any) error {
	data, err := json.Marshal(v)
	if err != nil {
		return err
	}
	return b.Put(key, data)
}
