// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Aren Patel

// Package transfer moves an identity to a new machine through an instance
// that only sees ciphertext.
//
// The receiver makes a temporary X25519 key pair, creates a transfer with
// the public half, and shows the user a code: the transfer ID plus the first
// 64 bits of the public key's SHA-256 hash. The user types the code on the
// sending machine, which fetches the transfer, checks the receiver's key
// against the hash (so the instance can't substitute its own key), and seals
// the identity to it. A malicious instance would need a second preimage of a
// 64-bit hash within the transfer's 10 minutes.
package transfer

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/ecdh"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base32"
	"errors"
	"fmt"
	"strings"
)

const (
	// KeySize is the size of an X25519 public key.
	KeySize = 32
	// IDBytes is the size of a transfer ID before encoding.
	IDBytes = 8
	// hashBytes is how much of the key's hash the code holds.
	hashBytes = 8
)

const info = "token-rack-city/v1/key-transfer"

var encoding = base32.NewEncoding("abcdefghijklmnopqrstuvwxyz234567").WithPadding(base32.NoPadding)

func keyHash(pub []byte) []byte {
	h := sha256.Sum256(append([]byte(info+"\x00"), pub...))
	return h[:hashBytes]
}

// Code returns the code to show the user for the transfer with this
// resource name (keyTransfers/{id}) and receiver key.
func Code(name string, receiver *ecdh.PublicKey) (string, error) {
	id, ok := strings.CutPrefix(name, "keyTransfers/")
	if !ok || id == "" {
		return "", fmt.Errorf("%q is not a key transfer name", name)
	}
	return id + "-" + encoding.EncodeToString(keyHash(receiver.Bytes())), nil
}

// ParseCode splits a code into the transfer's resource name and the
// receiver key hash.
func ParseCode(code string) (name string, hash []byte, err error) {
	code = strings.ToLower(strings.TrimSpace(code))
	id, h, ok := strings.Cut(code, "-")
	if !ok || id == "" {
		return "", nil, errors.New("not a key transfer code; it looks like xxxxxxxxxxxxx-xxxxxxxxxxxxx")
	}
	hash, err = encoding.DecodeString(h)
	if err != nil || len(hash) != hashBytes {
		return "", nil, errors.New("key transfer code is mistyped")
	}
	return "keyTransfers/" + id, hash, nil
}

// NewReceiver makes the receiver's temporary key pair.
func NewReceiver() (*ecdh.PrivateKey, error) { return ecdh.X25519().GenerateKey(rand.Reader) }

func sealKey(shared, receiver, sender []byte) ([]byte, error) {
	salt := append(bytes.Clone(receiver), sender...)
	return hkdf.Key(sha256.New, shared, salt, info, 32)
}

func gcm(key []byte) (cipher.AEAD, error) {
	b, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(b)
}

// Seal checks receiverPub against the code's hash and encrypts plaintext to
// it. It returns the sender's temporary public key and the ciphertext
// (nonce first). name is bound into the ciphertext.
func Seal(name string, hash, receiverPub, plaintext []byte) (senderPub, sealed []byte, err error) {
	if !bytes.Equal(keyHash(receiverPub), hash) {
		return nil, nil, errors.New("the receiving machine's key doesn't match the code; check the code, and don't continue if it's right")
	}
	recv, err := ecdh.X25519().NewPublicKey(receiverPub)
	if err != nil {
		return nil, nil, err
	}
	eph, err := ecdh.X25519().GenerateKey(rand.Reader)
	if err != nil {
		return nil, nil, err
	}
	shared, err := eph.ECDH(recv)
	if err != nil {
		return nil, nil, err
	}
	key, err := sealKey(shared, receiverPub, eph.PublicKey().Bytes())
	if err != nil {
		return nil, nil, err
	}
	aead, err := gcm(key)
	if err != nil {
		return nil, nil, err
	}
	nonce := make([]byte, aead.NonceSize())
	rand.Read(nonce)
	return eph.PublicKey().Bytes(), aead.Seal(nonce, nonce, plaintext, []byte(name)), nil
}

// Open decrypts a sealed transfer with the receiver's private key.
func Open(name string, receiver *ecdh.PrivateKey, senderPub, sealed []byte) ([]byte, error) {
	send, err := ecdh.X25519().NewPublicKey(senderPub)
	if err != nil {
		return nil, err
	}
	shared, err := receiver.ECDH(send)
	if err != nil {
		return nil, err
	}
	key, err := sealKey(shared, receiver.PublicKey().Bytes(), senderPub)
	if err != nil {
		return nil, err
	}
	aead, err := gcm(key)
	if err != nil {
		return nil, err
	}
	if len(sealed) < aead.NonceSize() {
		return nil, errors.New("sealed identity is too short")
	}
	plain, err := aead.Open(nil, sealed[:aead.NonceSize()], sealed[aead.NonceSize():], []byte(name))
	if err != nil {
		return nil, errors.New("couldn't decrypt the transfer")
	}
	return plain, nil
}
