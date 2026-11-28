// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Aren Patel

// Package keystore keeps this machine's copy of the user's identity: the
// current private key and the key chain that links it to the identity ID.
package keystore

import (
	"bytes"
	"crypto/ed25519"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"time"

	"github.com/aren55555/token-rack-city/protocol/identity"
)

// RotationReminder is how old a key gets before trc suggests rotating it.
const RotationReminder = 365 * 24 * time.Hour

const fileVersion = 1

// ErrNoIdentity reports that this machine has no identity yet.
var ErrNoIdentity = errors.New("no identity on this machine; run \"trc init\"")

// Identity is a private key and the chain that names it.
type Identity struct {
	Key   ed25519.PrivateKey
	Chain identity.Chain
}

// file is the on-disk and exported form of an Identity.
type file struct {
	Version    int            `json:"version"`
	PrivateKey []byte         `json:"private_key"` // PKCS #8, DER
	Chain      identity.Chain `json:"chain"`
}

// Generate creates a new identity with a fresh key.
func Generate(now time.Time) (*Identity, error) {
	_, k, err := ed25519.GenerateKey(nil)
	if err != nil {
		return nil, err
	}
	return FromKey(k, now), nil
}

// FromKey starts an identity whose first key is k.
func FromKey(k ed25519.PrivateKey, now time.Time) *Identity {
	return &Identity{Key: k, Chain: identity.Start(k, now)}
}

// ID is the identity's stable ID.
func (id *Identity) ID() string { return id.Chain.ID() }

// KeyID is the fingerprint of the current key.
func (id *Identity) KeyID() string { return identity.Fingerprint(id.Chain.Current().PublicKey) }

// KeyAge is how long the current key has been in use.
func (id *Identity) KeyAge(now time.Time) time.Duration {
	return now.Sub(id.Chain.Current().CreateTime)
}

// Rotate returns the identity with a new current key.
func (id *Identity) Rotate(now time.Time) (*Identity, error) {
	_, next, err := ed25519.GenerateKey(nil)
	if err != nil {
		return nil, err
	}
	c, err := id.Chain.Rotate(id.Key, next, now)
	if err != nil {
		return nil, err
	}
	return &Identity{Key: next, Chain: c}, nil
}

func (id *Identity) validate() error {
	if err := id.Chain.Verify(); err != nil {
		return err
	}
	if !bytes.Equal(id.Key.Public().(ed25519.PublicKey), id.Chain.Current().PublicKey) {
		return errors.New("private key is not the chain's current key")
	}
	return nil
}

func (id *Identity) marshal() ([]byte, error) {
	der, err := x509.MarshalPKCS8PrivateKey(id.Key)
	if err != nil {
		return nil, err
	}
	return json.MarshalIndent(file{Version: fileVersion, PrivateKey: der, Chain: id.Chain}, "", "  ")
}

func unmarshal(b []byte) (*Identity, error) {
	var f file
	if err := json.Unmarshal(b, &f); err != nil {
		return nil, fmt.Errorf("reading identity: %w", err)
	}
	if f.Version != fileVersion {
		return nil, fmt.Errorf("identity file version %d isn't supported by this trc", f.Version)
	}
	parsed, err := x509.ParsePKCS8PrivateKey(f.PrivateKey)
	if err != nil {
		return nil, fmt.Errorf("reading private key: %w", err)
	}
	k, ok := parsed.(ed25519.PrivateKey)
	if !ok {
		return nil, fmt.Errorf("private key is %T, not Ed25519", parsed)
	}
	id := &Identity{Key: k, Chain: f.Chain}
	if err := id.validate(); err != nil {
		return nil, fmt.Errorf("identity is invalid: %w", err)
	}
	return id, nil
}

// Load reads the identity at path. It returns an error wrapping
// ErrNoIdentity if there is none, and refuses a file that other users can
// read.
func Load(path string) (*Identity, error) {
	b, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, ErrNoIdentity
	}
	if err != nil {
		return nil, err
	}
	if err := checkPrivate(path); err != nil {
		return nil, err
	}
	id, err := unmarshal(b)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return id, nil
}

// Save writes id to path atomically, readable only by the current user.
func Save(path string, id *Identity) error {
	if err := id.validate(); err != nil {
		return err
	}
	b, err := id.marshal()
	if err != nil {
		return err
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".identity-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name()) // no-op once renamed
	if err := makePrivate(tmp); err != nil {
		tmp.Close()
		return fmt.Errorf("restricting %s: %w", tmp.Name(), err)
	}
	if _, err := tmp.Write(b); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}

// Encode returns the identity file's contents, for sealing into a key
// transfer. It holds the private key.
func (id *Identity) Encode() ([]byte, error) { return id.marshal() }
