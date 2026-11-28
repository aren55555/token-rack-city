// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Aren Patel

package transfer

import (
	"bytes"
	"strings"
	"testing"
)

func TestRoundTrip(t *testing.T) {
	recv, err := NewReceiver()
	if err != nil {
		t.Fatal(err)
	}
	const name = "keyTransfers/abcdefghijklm"
	code, err := Code(name, recv.PublicKey())
	if err != nil {
		t.Fatal(err)
	}
	gotName, hash, err := ParseCode("  " + strings.ToUpper(code) + "\n")
	if err != nil || gotName != name {
		t.Fatalf("ParseCode = %q, %v", gotName, err)
	}
	secret := []byte(`{"identity":"secret"}`)
	senderPub, sealed, err := Seal(name, hash, recv.PublicKey().Bytes(), secret)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(sealed, secret) {
		t.Fatal("ciphertext contains the plaintext")
	}
	plain, err := Open(name, recv, senderPub, sealed)
	if err != nil || !bytes.Equal(plain, secret) {
		t.Fatalf("Open = %q, %v", plain, err)
	}

	if _, err := Open("keyTransfers/other", recv, senderPub, sealed); err == nil {
		t.Error("opened under another transfer name")
	}
	other, _ := NewReceiver()
	if _, err := Open(name, other, senderPub, sealed); err == nil {
		t.Error("another receiver opened the transfer")
	}
	sealed[len(sealed)-1] ^= 1
	if _, err := Open(name, recv, senderPub, sealed); err == nil {
		t.Error("opened a tampered transfer")
	}
}

// The instance can't swap in its own key: it won't match the code's hash.
func TestSealRefusesSubstitutedKey(t *testing.T) {
	recv, _ := NewReceiver()
	attacker, _ := NewReceiver()
	code, _ := Code("keyTransfers/abcdefghijklm", recv.PublicKey())
	_, hash, _ := ParseCode(code)
	if _, _, err := Seal("keyTransfers/abcdefghijklm", hash, attacker.PublicKey().Bytes(), []byte("x")); err == nil {
		t.Error("sealed to a key that doesn't match the code")
	}
}

func TestParseCodeRejects(t *testing.T) {
	for _, code := range []string{"", "nodash", "-abc", "abc-!!!", "abc-aaaa"} {
		if _, _, err := ParseCode(code); err == nil {
			t.Errorf("ParseCode(%q) succeeded", code)
		}
	}
}
