// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Aren Patel

package store

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"slices"
	"time"

	bolt "go.etcd.io/bbolt"
)

// Buckets for the web UI, in instance.db. Open creates them in instances
// made before they existed.
var (
	bucketSessions = []byte("sessions") // SHA-256 of token -> Session
	bucketPasskeys = []byte("passkeys") // credential ID -> Passkey
)

// Session is a signed-in browser. Only a hash of its token is stored.
type Session struct {
	Member     string    `json:"member"`
	CreateTime time.Time `json:"create_time"`
	ExpireTime time.Time `json:"expire_time"`
}

func sessionKey(token string) []byte {
	h := sha256.Sum256([]byte("token-rack-city/v1/session\x00" + token))
	return h[:]
}

// CreateSession signs a browser in as member until now+ttl and returns the
// token for its cookie. It also forgets expired sessions.
func (s *Store) CreateSession(member string, ttl time.Duration, now time.Time) (string, error) {
	b := make([]byte, 32)
	rand.Read(b)
	token := base64.RawURLEncoding.EncodeToString(b)
	err := s.meta.Update(func(tx *bolt.Tx) error {
		sessions := tx.Bucket(bucketSessions)
		var stale [][]byte
		sessions.ForEach(func(k, v []byte) error {
			var ss Session
			if json.Unmarshal(v, &ss) != nil || !now.Before(ss.ExpireTime) {
				stale = append(stale, k)
			}
			return nil
		})
		for _, k := range stale {
			if err := sessions.Delete(k); err != nil {
				return err
			}
		}
		return putJSON(sessions, sessionKey(token), Session{Member: member, CreateTime: now.UTC(), ExpireTime: now.Add(ttl).UTC()})
	})
	return token, err
}

// Session returns the session for a cookie's token, or ErrNotFound if
// there's none or it expired.
func (s *Store) Session(token string, now time.Time) (*Session, error) {
	var ss Session
	err := s.meta.View(func(tx *bolt.Tx) error { return getJSON(tx.Bucket(bucketSessions), sessionKey(token), &ss) })
	if err != nil {
		return nil, err
	}
	if !now.Before(ss.ExpireTime) {
		return nil, ErrNotFound
	}
	return &ss, nil
}

// DeleteSession signs a browser out.
func (s *Store) DeleteSession(token string) error {
	return s.meta.Update(func(tx *bolt.Tx) error { return tx.Bucket(bucketSessions).Delete(sessionKey(token)) })
}

// Passkey is a member's WebAuthn credential. Credential is the web
// package's encoding of it; the store doesn't look inside.
type Passkey struct {
	ID          []byte          `json:"id"`
	Member      string          `json:"member"`
	Name        string          `json:"name"` // e.g. "Safari on macOS"
	Credential  json.RawMessage `json:"credential"`
	CreateTime  time.Time       `json:"create_time"`
	LastUseTime time.Time       `json:"last_use_time,omitzero"`
}

// PutPasskey adds or updates a passkey.
func (s *Store) PutPasskey(p Passkey) error {
	return s.meta.Update(func(tx *bolt.Tx) error { return putJSON(tx.Bucket(bucketPasskeys), p.ID, p) })
}

// Passkey returns a passkey by credential ID.
func (s *Store) Passkey(id []byte) (*Passkey, error) {
	var p Passkey
	err := s.meta.View(func(tx *bolt.Tx) error { return getJSON(tx.Bucket(bucketPasskeys), id, &p) })
	if err != nil {
		return nil, err
	}
	return &p, nil
}

// Passkeys returns a member's passkeys, oldest first.
func (s *Store) Passkeys(member string) ([]Passkey, error) {
	var out []Passkey
	err := s.meta.View(func(tx *bolt.Tx) error {
		return tx.Bucket(bucketPasskeys).ForEach(func(_, v []byte) error {
			var p Passkey
			if err := jsonUnmarshal(v, &p); err != nil {
				return err
			}
			if p.Member == member {
				out = append(out, p)
			}
			return nil
		})
	})
	slices.SortFunc(out, func(a, b Passkey) int { return a.CreateTime.Compare(b.CreateTime) })
	return out, err
}

// DeletePasskey deletes one of member's passkeys.
func (s *Store) DeletePasskey(member string, id []byte) error {
	return s.meta.Update(func(tx *bolt.Tx) error {
		var p Passkey
		if err := getJSON(tx.Bucket(bucketPasskeys), id, &p); err != nil {
			return err
		}
		if p.Member != member {
			return ErrNotFound
		}
		return tx.Bucket(bucketPasskeys).Delete(id)
	})
}

// signOut deletes a member's sessions and passkeys, when they leave or are
// removed.
func signOut(tx *bolt.Tx, member string) error {
	for _, name := range [][]byte{bucketSessions, bucketPasskeys} {
		b := tx.Bucket(name)
		var keys [][]byte
		b.ForEach(func(k, v []byte) error {
			var who struct{ Member string }
			if json.Unmarshal(v, &who) == nil && who.Member == member {
				keys = append(keys, bytes.Clone(k))
			}
			return nil
		})
		for _, k := range keys {
			if err := b.Delete(k); err != nil {
				return err
			}
		}
	}
	return nil
}
