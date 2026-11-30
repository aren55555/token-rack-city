// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Aren Patel

package store

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base32"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	bolt "go.etcd.io/bbolt"

	"github.com/aren55555/token-rack-city/protocol/identity"
)

// Member is one identity's membership.
type Member struct {
	ID             string         `json:"id"` // the identity ID
	DisplayName    string         `json:"display_name"`
	Chain          identity.Chain `json:"chain"`
	Owner          bool           `json:"owner,omitempty"`
	CreateTime     time.Time      `json:"create_time"`
	LastReportTime time.Time      `json:"last_report_time,omitzero"`
	// Inactive members left or were removed under the keep policy: their
	// usage stays, but their keys are refused.
	Inactive bool `json:"inactive,omitempty"`
}

// Invite is an invitation to join. Only a hash of its code is stored.
type Invite struct {
	ID         string    `json:"id"`
	CodeHash   []byte    `json:"code_hash"`
	MaxUses    int       `json:"max_uses"`
	UseCount   int       `json:"use_count"`
	ExpireTime time.Time `json:"expire_time"`
	CreateTime time.Time `json:"create_time"`
	Owner      bool      `json:"owner,omitempty"`
}

// Usable reports whether the invite can still be used at now.
func (i Invite) Usable(now time.Time) bool {
	return i.UseCount < i.MaxUses && now.Before(i.ExpireTime)
}

// Errors from Join.
var (
	ErrBadInvite   = errors.New("invite code is wrong, used up or expired")
	ErrOwnerExists = errors.New("the instance already has an owner")
)

// Member returns a member by identity ID.
func (s *Store) Member(id string) (*Member, error) {
	var m Member
	err := s.meta.View(func(tx *bolt.Tx) error { return getJSON(tx.Bucket(bucketMembers), []byte(id), &m) })
	if err != nil {
		return nil, err
	}
	return &m, nil
}

// MemberByKey returns the member whose chain holds the key with this ID.
func (s *Store) MemberByKey(keyID string) (*Member, error) {
	var m Member
	err := s.meta.View(func(tx *bolt.Tx) error {
		id := tx.Bucket(bucketKeys).Get([]byte(keyID))
		if id == nil {
			return ErrNotFound
		}
		return getJSON(tx.Bucket(bucketMembers), id, &m)
	})
	if err != nil {
		return nil, err
	}
	return &m, nil
}

// Members returns active members ordered by ID.
func (s *Store) Members() ([]Member, error) {
	all, err := s.AllMembers()
	return slices.DeleteFunc(all, func(m Member) bool { return m.Inactive }), err
}

// AllMembers returns active and inactive members ordered by ID. Inactive
// members left under the keep policy; their usage still counts.
func (s *Store) AllMembers() ([]Member, error) {
	var ms []Member
	err := s.meta.View(func(tx *bolt.Tx) error {
		return tx.Bucket(bucketMembers).ForEach(func(_, v []byte) error {
			var m Member
			if err := jsonUnmarshal(v, &m); err != nil {
				return err
			}
			ms = append(ms, m)
			return nil
		})
	})
	return ms, err
}

// Owner returns the owner, or ErrNotFound if the owner hasn't joined.
func (s *Store) Owner() (*Member, error) {
	ms, err := s.Members()
	if err != nil {
		return nil, err
	}
	for _, m := range ms {
		if m.Owner {
			return &m, nil
		}
	}
	return nil, ErrNotFound
}

// Join adds the identity with chain as a member, using an invite code. An
// identity that is already a member gets its member back, and needs no
// code. A member kept as inactive after leaving can rejoin with a new
// invite, and keeps its usage. The chain must already be verified.
func (s *Store) Join(code string, chain identity.Chain, displayName string, now time.Time) (m *Member, created bool, err error) {
	id := chain.ID()
	err = s.meta.Update(func(tx *bolt.Tx) error {
		members := tx.Bucket(bucketMembers)
		var existing Member
		switch err := getJSON(members, []byte(id), &existing); {
		case err == nil && !existing.Inactive:
			m = &existing
			return nil
		case err != nil && !errors.Is(err, ErrNotFound):
			return err
		}

		invID := tx.Bucket(bucketInviteCodes).Get(HashCode(code))
		if invID == nil {
			return ErrBadInvite
		}
		var inv Invite
		if err := getJSON(tx.Bucket(bucketInvites), invID, &inv); err != nil {
			return err
		}
		if !inv.Usable(now) {
			return ErrBadInvite
		}
		if inv.Owner {
			if err := tx.Bucket(bucketMembers).ForEach(func(_, v []byte) error {
				var o Member
				if jsonUnmarshal(v, &o) == nil && o.Owner {
					return ErrOwnerExists
				}
				return nil
			}); err != nil {
				return err
			}
		}
		inv.UseCount++
		if err := putJSON(tx.Bucket(bucketInvites), invID, inv); err != nil {
			return err
		}
		if existing.Inactive {
			existing.Inactive = false
			existing.DisplayName = displayName
			if chain.HasPrefix(existing.Chain) {
				existing.Chain = chain
			}
			m = &existing
		} else {
			m = &Member{ID: id, DisplayName: displayName, Chain: chain, Owner: inv.Owner, CreateTime: now.UTC()}
		}
		created = true
		return s.putMember(tx, m)
	})
	return m, created, err
}

func (s *Store) putMember(tx *bolt.Tx, m *Member) error {
	keys := tx.Bucket(bucketKeys)
	for _, l := range m.Chain {
		if err := keys.Put([]byte(identity.Fingerprint(l.PublicKey)), []byte(m.ID)); err != nil {
			return err
		}
	}
	return putJSON(tx.Bucket(bucketMembers), []byte(m.ID), m)
}

// RotateKey replaces a member's chain with a longer, verified chain that
// starts with the stored one.
func (s *Store) RotateKey(id string, chain identity.Chain) (*Member, error) {
	var m Member
	err := s.meta.Update(func(tx *bolt.Tx) error {
		if err := getJSON(tx.Bucket(bucketMembers), []byte(id), &m); err != nil {
			return err
		}
		switch {
		case m.Chain.HasPrefix(chain):
			return nil // same or older chain: keep the stored one
		case !chain.HasPrefix(m.Chain):
			return errors.New("the new key chain doesn't continue the stored one")
		}
		m.Chain = chain
		return s.putMember(tx, &m)
	})
	if err != nil {
		return nil, err
	}
	return &m, nil
}

// RemoveMember removes a member. Under the delete policy its usage is
// deleted too; otherwise the member is kept as inactive.
func (s *Store) RemoveMember(id string) error {
	err := s.meta.Update(func(tx *bolt.Tx) error {
		var m Member
		if err := getJSON(tx.Bucket(bucketMembers), []byte(id), &m); err != nil {
			return err
		}
		if m.Owner {
			return errors.New("the owner can't be removed")
		}
		if err := signOut(tx, id); err != nil {
			return err
		}
		if s.cfg.LeavePolicy == KeepInactive {
			m.Inactive = true
			return putJSON(tx.Bucket(bucketMembers), []byte(id), m)
		}
		for _, l := range m.Chain {
			if err := tx.Bucket(bucketKeys).Delete([]byte(identity.Fingerprint(l.PublicKey))); err != nil {
				return err
			}
		}
		if err := deletePrefix(tx.Bucket(bucketDevices), []byte(id+"/")); err != nil {
			return err
		}
		return tx.Bucket(bucketMembers).Delete([]byte(id))
	})
	if err != nil || s.cfg.LeavePolicy == KeepInactive {
		return err
	}
	return s.deleteUsage(id)
}

func deletePrefix(b *bolt.Bucket, prefix []byte) error {
	c := b.Cursor()
	for k, _ := c.Seek(prefix); k != nil && strings.HasPrefix(string(k), string(prefix)); k, _ = c.Seek(prefix) {
		if err := c.Delete(); err != nil {
			return err
		}
	}
	return nil
}

// Invite codes are 12 Crockford base32 characters (60 bits), shown as
// XXXX-XXXX-XXXX.
const codeAlphabet = "0123456789ABCDEFGHJKMNPQRSTVWXYZ"

func newCode() string {
	b := make([]byte, 12)
	rand.Read(b)
	for i := range b {
		b[i] = codeAlphabet[b[i]&31]
	}
	return string(b[0:4]) + "-" + string(b[4:8]) + "-" + string(b[8:12])
}

// NormalizeCode uppercases a code, drops separators and maps the letters
// Crockford base32 treats as digits.
func NormalizeCode(code string) string {
	var b strings.Builder
	for _, r := range strings.ToUpper(code) {
		switch r {
		case '-', ' ':
			continue
		case 'O':
			r = '0'
		case 'I', 'L':
			r = '1'
		}
		b.WriteRune(r)
	}
	return b.String()
}

// HashCode returns the stored hash of an invite code.
func HashCode(code string) []byte {
	h := sha256.Sum256([]byte("token-rack-city/v1/invite\x00" + NormalizeCode(code)))
	return h[:]
}

var idEncoding = base32.NewEncoding("abcdefghijklmnopqrstuvwxyz234567").WithPadding(base32.NoPadding)

func newID() string {
	b := make([]byte, 5)
	rand.Read(b)
	return idEncoding.EncodeToString(b)
}

// CreateInvite stores a new invite and returns it with its code.
func (s *Store) CreateInvite(maxUses int, expire time.Time, owner bool, now time.Time) (Invite, string, error) {
	if maxUses < 1 {
		return Invite{}, "", errors.New("an invite needs at least one use")
	}
	if !expire.After(now) {
		return Invite{}, "", errors.New("invite would already be expired")
	}
	code := newCode()
	inv := Invite{ID: newID(), CodeHash: HashCode(code), MaxUses: maxUses, ExpireTime: expire.UTC(), CreateTime: now.UTC(), Owner: owner}
	err := s.meta.Update(func(tx *bolt.Tx) error {
		if owner {
			if err := tx.Bucket(bucketMembers).ForEach(func(_, v []byte) error {
				var o Member
				if jsonUnmarshal(v, &o) == nil && o.Owner {
					return ErrOwnerExists
				}
				return nil
			}); err != nil {
				return err
			}
		}
		if err := tx.Bucket(bucketInviteCodes).Put(inv.CodeHash, []byte(inv.ID)); err != nil {
			return err
		}
		return putJSON(tx.Bucket(bucketInvites), []byte(inv.ID), inv)
	})
	return inv, code, err
}

// Invite returns an invite by ID.
func (s *Store) Invite(id string) (*Invite, error) {
	var inv Invite
	err := s.meta.View(func(tx *bolt.Tx) error { return getJSON(tx.Bucket(bucketInvites), []byte(id), &inv) })
	if err != nil {
		return nil, err
	}
	return &inv, nil
}

// InviteByCode returns the invite with this code.
func (s *Store) InviteByCode(code string) (*Invite, error) {
	var inv Invite
	err := s.meta.View(func(tx *bolt.Tx) error {
		id := tx.Bucket(bucketInviteCodes).Get(HashCode(code))
		if id == nil {
			return ErrNotFound
		}
		return getJSON(tx.Bucket(bucketInvites), id, &inv)
	})
	if err != nil {
		return nil, err
	}
	return &inv, nil
}

// Invites returns usable invites, newest first, and deletes the rest.
func (s *Store) Invites(now time.Time) ([]Invite, error) {
	var out []Invite
	err := s.meta.Update(func(tx *bolt.Tx) error {
		var stale []Invite
		if err := tx.Bucket(bucketInvites).ForEach(func(_, v []byte) error {
			var inv Invite
			if err := jsonUnmarshal(v, &inv); err != nil {
				return err
			}
			if inv.Usable(now) {
				out = append(out, inv)
			} else {
				stale = append(stale, inv)
			}
			return nil
		}); err != nil {
			return err
		}
		for _, inv := range stale {
			if err := deleteInvite(tx, inv); err != nil {
				return err
			}
		}
		return nil
	})
	slices.SortFunc(out, func(a, b Invite) int { return b.CreateTime.Compare(a.CreateTime) })
	return out, err
}

// DeleteInvite revokes an invite.
func (s *Store) DeleteInvite(id string) error {
	return s.meta.Update(func(tx *bolt.Tx) error {
		var inv Invite
		if err := getJSON(tx.Bucket(bucketInvites), []byte(id), &inv); err != nil {
			return err
		}
		return deleteInvite(tx, inv)
	})
}

func deleteInvite(tx *bolt.Tx, inv Invite) error {
	if err := tx.Bucket(bucketInviteCodes).Delete(inv.CodeHash); err != nil {
		return err
	}
	return tx.Bucket(bucketInvites).Delete([]byte(inv.ID))
}

func jsonUnmarshal(b []byte, v any) error {
	if err := json.Unmarshal(b, v); err != nil {
		return fmt.Errorf("corrupt record: %w", err)
	}
	return nil
}
