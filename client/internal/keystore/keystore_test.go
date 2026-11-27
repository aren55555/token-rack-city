// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Aren Patel

package keystore

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
)

var t0 = time.Date(2026, 11, 1, 10, 0, 0, 0, time.UTC)

func TestMain(m *testing.M) {
	exportIterations = minIterations // keep the suite fast
	os.Exit(m.Run())
}

func generate(t *testing.T) *Identity {
	t.Helper()
	id, err := Generate(t0)
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func same(a, b *Identity) bool {
	return a.ID() == b.ID() && a.Key.Equal(b.Key) && len(a.Chain) == len(b.Chain)
}

func TestSaveLoad(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sub", "identity.json")
	if _, err := Load(path); !errors.Is(err, ErrNoIdentity) {
		t.Fatalf("Load of a missing file = %v, want ErrNoIdentity", err)
	}
	id := generate(t)
	if err := Save(path, id); err != nil {
		t.Fatal(err)
	}
	back, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if !same(id, back) {
		t.Error("loaded identity differs from saved one")
	}
	if runtime.GOOS != "windows" {
		fi, _ := os.Stat(path)
		if perm := fi.Mode().Perm(); perm != 0o600 {
			t.Errorf("identity file mode = %04o, want 0600", perm)
		}
		dir, _ := os.Stat(filepath.Dir(path))
		if perm := dir.Mode().Perm(); perm != 0o700 {
			t.Errorf("identity directory mode = %04o, want 0700", perm)
		}
	}
	left, _ := filepath.Glob(filepath.Join(filepath.Dir(path), ".identity-*"))
	if len(left) > 0 {
		t.Errorf("temporary files left behind: %v", left)
	}
}

func TestLoadRefusesOpenPermissions(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Unix permissions")
	}
	path := filepath.Join(t.TempDir(), "identity.json")
	if err := Save(path, generate(t)); err != nil {
		t.Fatal(err)
	}
	os.Chmod(path, 0o644)
	if _, err := Load(path); err == nil || !strings.Contains(err.Error(), "chmod 600") {
		t.Errorf("Load of a 0644 key = %v, want a chmod hint", err)
	}
}

func TestLoadRejectsMismatchedKey(t *testing.T) {
	path := filepath.Join(t.TempDir(), "identity.json")
	a, b := generate(t), generate(t)
	a.Key = b.Key
	if err := Save(path, a); err == nil {
		t.Error("saved an identity whose key isn't in its chain")
	}
}

func TestRotate(t *testing.T) {
	id := generate(t)
	next, err := id.Rotate(t0.Add(400 * 24 * time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if next.ID() != id.ID() {
		t.Error("rotation changed the identity ID")
	}
	if next.KeyID() == id.KeyID() {
		t.Error("rotation kept the same key")
	}
	if got := next.KeyAge(t0.Add(401 * 24 * time.Hour)); got != 24*time.Hour {
		t.Errorf("key age after rotation = %v, want 24h", got)
	}
	if got := id.KeyAge(t0.Add(400 * 24 * time.Hour)); got <= RotationReminder {
		t.Errorf("old key age %v should exceed the reminder", got)
	}
}

func noPassphrase(string) (string, error) {
	return "", errors.New("unexpected passphrase prompt")
}

func passphrase(p string) Passphrase {
	return func(string) (string, error) { return p, nil }
}

func TestExportImport(t *testing.T) {
	id, err := generate(t).Rotate(t0.Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	const pass = "correct horse battery"
	out, err := Export(id, pass)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(out, id.Key.Seed()) || !bytes.HasPrefix(out, []byte("-----BEGIN TRC ENCRYPTED IDENTITY-----")) {
		t.Fatalf("unexpected export:\n%s", out)
	}
	back, err := Parse(out, passphrase(pass), t0)
	if err != nil {
		t.Fatal(err)
	}
	if !same(id, back) {
		t.Error("imported identity differs; a rotated chain must survive export")
	}
	if _, err := Parse(out, passphrase("wrong horse battery"), t0); !errors.Is(err, ErrWrongPassphrase) {
		t.Errorf("wrong passphrase: %v", err)
	}
	if _, err := Export(id, "short"); err == nil {
		t.Error("exported with a 5-character passphrase")
	}
}

func TestImportRejectsTamperedExport(t *testing.T) {
	const pass = "correct horse battery"
	out, err := Export(generate(t), pass)
	if err != nil {
		t.Fatal(err)
	}
	block, _ := pem.Decode(out)
	for name, mutate := range map[string]func(b *pem.Block){
		"ciphertext":   func(b *pem.Block) { b.Bytes[3] ^= 1 },
		"weak KDF":     func(b *pem.Block) { b.Headers["Iterations"] = "1000" },
		"slow KDF":     func(b *pem.Block) { b.Headers["Iterations"] = "2000000000" },
		"other cipher": func(b *pem.Block) { b.Headers["Cipher"] = "none" },
		"short nonce":  func(b *pem.Block) { b.Headers["Nonce"] = "AAAA" },
	} {
		t.Run(name, func(t *testing.T) {
			b := &pem.Block{Type: block.Type, Headers: map[string]string{}, Bytes: bytes.Clone(block.Bytes)}
			for k, v := range block.Headers {
				b.Headers[k] = v
			}
			mutate(b)
			if _, err := Parse(pem.EncodeToMemory(b), passphrase(pass), t0); err == nil {
				t.Error("tampered export imported")
			}
		})
	}
}

func TestImportIdentityFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "identity.json")
	id := generate(t)
	if err := Save(path, id); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(path)
	back, err := Parse(b, noPassphrase, t0)
	if err != nil {
		t.Fatal(err)
	}
	if !same(id, back) {
		t.Error("identity file import differs")
	}
}

// 1Password's "op read" returns SSH keys as PKCS #8 PEM by default.
func TestImportPKCS8(t *testing.T) {
	_, k, _ := ed25519.GenerateKey(nil)
	der, _ := x509.MarshalPKCS8PrivateKey(k)
	data := pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})
	a, err := Parse(data, noPassphrase, t0)
	if err != nil {
		t.Fatal(err)
	}
	b, err := Parse(append([]byte("\n  "), data...), noPassphrase, t0.Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if a.ID() != b.ID() {
		t.Error("the same key imported twice gave two identities")
	}
	if !a.Key.Equal(k) {
		t.Error("imported key differs")
	}
}

func TestImportOpenSSH(t *testing.T) {
	_, k, _ := ed25519.GenerateKey(nil)
	plain, err := ssh.MarshalPrivateKey(k, "")
	if err != nil {
		t.Fatal(err)
	}
	id, err := Parse(pem.EncodeToMemory(plain), noPassphrase, t0)
	if err != nil {
		t.Fatal(err)
	}
	if !id.Key.Equal(k) {
		t.Error("imported key differs")
	}

	enc, err := ssh.MarshalPrivateKeyWithPassphrase(k, "", []byte("ssh pass"))
	if err != nil {
		t.Fatal(err)
	}
	id, err = Parse(pem.EncodeToMemory(enc), passphrase("ssh pass"), t0)
	if err != nil {
		t.Fatal(err)
	}
	if !id.Key.Equal(k) {
		t.Error("imported passphrase-protected key differs")
	}
}

func TestImportRejects(t *testing.T) {
	ec, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	ecDER, _ := x509.MarshalPKCS8PrivateKey(ec)
	ecdsaPEM := pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: ecDER})
	for name, data := range map[string][]byte{
		"garbage":          []byte("hello"),
		"empty":            nil,
		"ECDSA key":        ecdsaPEM,
		"encrypted PKCS8":  pem.EncodeToMemory(&pem.Block{Type: "ENCRYPTED PRIVATE KEY", Bytes: []byte{1}}),
		"certificate":      pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: []byte{1}}),
		"bad identity doc": []byte(`{"version": 1, "chain": []}`),
	} {
		if _, err := Parse(data, noPassphrase, t0); err == nil {
			t.Errorf("%s: imported", name)
		}
	}
}
