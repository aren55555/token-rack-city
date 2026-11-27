// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Aren Patel

package keystore

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/pem"
	"errors"
	"fmt"
	"strconv"
	"time"
	"unicode/utf8"

	"golang.org/x/crypto/ssh"
)

// exportIterations follows OWASP's 2023 guidance for PBKDF2-HMAC-SHA256. It is
// a variable so tests can use the minimum.
var exportIterations = 600_000

const (
	exportType = "TRC ENCRYPTED IDENTITY"
	exportKDF  = "pbkdf2-sha256"
	exportAEAD = "aes-256-gcm"
	// Import accepts this range, so a crafted file can't be weak or make
	// trc spin for minutes.
	minIterations = 100_000
	maxIterations = 10_000_000

	// MinPassphrase is the shortest export passphrase trc accepts, in
	// characters. An exported file can be attacked offline.
	MinPassphrase = 12
)

// ErrWrongPassphrase reports a passphrase that doesn't decrypt an export.
var ErrWrongPassphrase = errors.New("wrong passphrase, or the file is damaged")

// Export encrypts id with passphrase into a PEM block that is safe to store
// in a password manager or carry to another machine. It includes the key
// chain, so the identity survives earlier rotations.
func Export(id *Identity, passphrase string) ([]byte, error) {
	if n := utf8.RuneCountInString(passphrase); n < MinPassphrase {
		return nil, fmt.Errorf("passphrase must be at least %d characters (got %d)", MinPassphrase, n)
	}
	plain, err := id.marshal()
	if err != nil {
		return nil, err
	}
	salt := make([]byte, 16)
	rand.Read(salt)
	aead, err := exportCipher(passphrase, salt, exportIterations)
	if err != nil {
		return nil, err
	}
	nonce := make([]byte, aead.NonceSize())
	rand.Read(nonce)
	block := &pem.Block{
		Type: exportType,
		Headers: map[string]string{
			"KDF":        exportKDF,
			"Iterations": strconv.Itoa(exportIterations),
			"Salt":       base64.StdEncoding.EncodeToString(salt),
			"Cipher":     exportAEAD,
			"Nonce":      base64.StdEncoding.EncodeToString(nonce),
		},
		Bytes: aead.Seal(nil, nonce, plain, []byte(exportType)),
	}
	return pem.EncodeToMemory(block), nil
}

func exportCipher(passphrase string, salt []byte, iterations int) (cipher.AEAD, error) {
	key, err := pbkdf2.Key(sha256.New, passphrase, salt, iterations, 32)
	if err != nil {
		return nil, err
	}
	b, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(b)
}

func decryptExport(block *pem.Block, passphrase string) (*Identity, error) {
	h := block.Headers
	if h["KDF"] != exportKDF || h["Cipher"] != exportAEAD {
		return nil, fmt.Errorf("unsupported export (KDF %q, cipher %q)", h["KDF"], h["Cipher"])
	}
	iterations, err := strconv.Atoi(h["Iterations"])
	if err != nil || iterations < minIterations || iterations > maxIterations {
		return nil, fmt.Errorf("export has an unsupported iteration count %q", h["Iterations"])
	}
	salt, err1 := base64.StdEncoding.DecodeString(h["Salt"])
	nonce, err2 := base64.StdEncoding.DecodeString(h["Nonce"])
	if err := errors.Join(err1, err2); err != nil || len(salt) < 16 {
		return nil, errors.New("export has a damaged header")
	}
	aead, err := exportCipher(passphrase, salt, iterations)
	if err != nil {
		return nil, err
	}
	if len(nonce) != aead.NonceSize() {
		return nil, errors.New("export has a damaged header")
	}
	plain, err := aead.Open(nil, nonce, block.Bytes, []byte(exportType))
	if err != nil {
		return nil, ErrWrongPassphrase
	}
	return unmarshal(plain)
}

// Passphrase asks the user for a passphrase. prompt says what it's for.
type Passphrase func(prompt string) (string, error)

// Parse reads an identity from any format trc can import:
//
//   - a trc export (asks for its passphrase),
//   - a trc identity file,
//   - an Ed25519 private key in PKCS #8 PEM ("BEGIN PRIVATE KEY"), which is
//     what 1Password's "op read" returns for an SSH key, or
//   - an OpenSSH Ed25519 private key, asking for its passphrase if it has
//     one.
//
// A bare key starts a new identity whose first key is that key, created at
// now. Importing the same key on two machines gives the same identity ID.
func Parse(data []byte, ask Passphrase, now time.Time) (*Identity, error) {
	trimmed := bytes.TrimSpace(data)
	if bytes.HasPrefix(trimmed, []byte("{")) {
		return unmarshal(trimmed)
	}
	block, _ := pem.Decode(trimmed)
	if block == nil {
		return nil, errors.New("not a key: expected a PEM block or a trc identity file")
	}
	switch block.Type {
	case exportType:
		p, err := ask("Passphrase for the exported identity")
		if err != nil {
			return nil, err
		}
		return decryptExport(block, p)
	case "PRIVATE KEY":
		k, err := x509.ParsePKCS8PrivateKey(block.Bytes)
		if err != nil {
			return nil, err
		}
		return fromParsedKey(k, now)
	case "OPENSSH PRIVATE KEY":
		k, err := ssh.ParseRawPrivateKey(trimmed)
		if _, ok := err.(*ssh.PassphraseMissingError); ok {
			var p string
			if p, err = ask("Passphrase for the SSH key"); err != nil {
				return nil, err
			}
			k, err = ssh.ParseRawPrivateKeyWithPassphrase(trimmed, []byte(p))
		}
		if err != nil {
			return nil, err
		}
		return fromParsedKey(k, now)
	case "ENCRYPTED PRIVATE KEY":
		return nil, errors.New("encrypted PKCS #8 keys aren't supported; decrypt it with \"openssl pkey\" and pipe the result to trc")
	}
	return nil, fmt.Errorf("unsupported key type %q; trc uses Ed25519 keys", block.Type)
}

func fromParsedKey(k any, now time.Time) (*Identity, error) {
	switch k := k.(type) {
	case ed25519.PrivateKey:
		return FromKey(k, now), nil
	case *ed25519.PrivateKey:
		return FromKey(*k, now), nil
	}
	kind := "this kind of"
	switch k.(type) {
	case *rsa.PrivateKey:
		kind = "an RSA"
	case *ecdsa.PrivateKey:
		kind = "an ECDSA"
	}
	return nil, fmt.Errorf("this is %s key; trc only accepts Ed25519 keys (create one with: ssh-keygen -t ed25519)", kind)
}
