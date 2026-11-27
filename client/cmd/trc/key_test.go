// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Aren Patel

package main

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/aren55555/token-rack-city/client/internal/keystore"
)

func runTRCIn(t *testing.T, stdin io.Reader, args ...string) (string, string, error) {
	t.Helper()
	var out, errOut bytes.Buffer
	err := run(context.Background(), args, stdin, &out, &errOut)
	return out.String(), errOut.String(), err
}

// machine points trc at a fresh home directory, like a new computer.
func machine(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("TRC_HOME", home)
	return home
}

var idLine = regexp.MustCompile(`Identity: +([a-z2-7]{32})`)
var keyLine = regexp.MustCompile(`Key: +([a-z2-7]{32})`)

func identityOf(t *testing.T) (id, key string) {
	t.Helper()
	out, errOut, err := runTRC(t, "key", "show")
	if err != nil {
		t.Fatalf("key show: %v\n%s", err, errOut)
	}
	return idLine.FindStringSubmatch(out)[1], keyLine.FindStringSubmatch(out)[1]
}

func passFile(t *testing.T, pass string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "pass")
	if err := os.WriteFile(p, []byte(pass+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestInitCreatesOnce(t *testing.T) {
	home := machine(t)
	if _, _, err := runTRC(t, "key", "show"); !errors.Is(err, keystore.ErrNoIdentity) {
		t.Fatalf("key show before init = %v, want ErrNoIdentity", err)
	}
	out, _, err := runTRC(t, "init")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "Created your identity") || !strings.Contains(out, "trc key export") {
		t.Errorf("init output:\n%s", out)
	}
	if _, err := os.Stat(filepath.Join(home, "identity.json")); err != nil {
		t.Fatal(err)
	}
	id, _ := identityOf(t)
	out, _, err = runTRC(t, "init")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "already has an identity") || !strings.Contains(out, id) {
		t.Errorf("second init should keep the identity:\n%s", out)
	}
}

func TestStatusShowsIdentity(t *testing.T) {
	fixtureEnv(t)
	out, _, err := runTRC(t, "status")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, `Run "trc init"`) {
		t.Errorf("status without an identity should suggest init:\n%s", out)
	}
	runTRC(t, "init")
	id, key := identityOf(t)
	out, _, _ = runTRC(t, "status")
	if !strings.Contains(out, "Identity "+id+", key "+key) {
		t.Errorf("status lacks the identity:\n%s", out)
	}
}

func TestRotationReminder(t *testing.T) {
	machine(t)
	runTRC(t, "init")
	defer func(f func() time.Time) { now = f }(now)
	now = func() time.Time { return time.Now().Add(keystore.RotationReminder + 24*time.Hour) }
	out, _, _ := runTRC(t, "key", "show")
	if !strings.Contains(out, "Consider rotating it: trc key rotate") {
		t.Errorf("no reminder for a year-old key:\n%s", out)
	}
	runTRC(t, "key", "rotate")
	out, _, _ = runTRC(t, "key", "show")
	if strings.Contains(out, "Consider rotating") || !strings.Contains(out, "rotated 1 time)") {
		t.Errorf("after rotating:\n%s", out)
	}
}

// Rotating, exporting and importing on a second machine keeps one identity.
func TestMoveIdentityBetweenMachines(t *testing.T) {
	const pass = "a long enough passphrase"
	pf := passFile(t, pass)

	machine(t)
	runTRC(t, "init")
	id, key1 := identityOf(t)
	if _, errOut, err := runTRC(t, "key", "rotate"); err != nil {
		t.Fatalf("rotate: %v\n%s", err, errOut)
	}
	gotID, key2 := identityOf(t)
	if gotID != id || key2 == key1 {
		t.Fatalf("rotation: identity %s→%s, key %s→%s", id, gotID, key1, key2)
	}
	export := filepath.Join(t.TempDir(), "id.pem")
	if _, errOut, err := runTRC(t, "key", "export", "-o", export, "--passphrase-file", pf); err != nil {
		t.Fatalf("export: %v\n%s", err, errOut)
	}
	if _, _, err := runTRC(t, "key", "export", "-o", export, "--passphrase-file", pf); err == nil {
		t.Error("export overwrote an existing file")
	}

	machine(t)
	out, errOut, err := runTRC(t, "init", "--import", export, "--passphrase-file", pf)
	if err != nil {
		t.Fatalf("init --import: %v\n%s", err, errOut)
	}
	if !strings.Contains(out, "Imported") {
		t.Errorf("init --import output:\n%s", out)
	}
	if gotID, gotKey := identityOf(t); gotID != id || gotKey != key2 {
		t.Errorf("second machine has %s/%s, want %s/%s", gotID, gotKey, id, key2)
	}
	out, _, err = runTRC(t, "key", "import", "--passphrase-file", pf, export)
	if err != nil || !strings.Contains(out, "Nothing changed") {
		t.Errorf("re-import: %v\n%s", err, out)
	}
}

// A backup from before a rotation must not roll the key back.
func TestImportRefusesOlderKey(t *testing.T) {
	pf := passFile(t, "a long enough passphrase")
	old := filepath.Join(t.TempDir(), "old.pem")
	machine(t)
	runTRC(t, "init")
	runTRC(t, "key", "export", "-o", old, "--passphrase-file", pf)
	runTRC(t, "key", "rotate")
	_, key := identityOf(t)

	if _, _, err := runTRC(t, "key", "import", "--passphrase-file", pf, old); err == nil || !strings.Contains(err.Error(), "older key") {
		t.Errorf("importing a pre-rotation export = %v, want an older-key error", err)
	}
	if _, got := identityOf(t); got != key {
		t.Error("refused import still changed the key")
	}
}

func TestImportReplace(t *testing.T) {
	pf := passFile(t, "a long enough passphrase")
	theirs := filepath.Join(t.TempDir(), "theirs.pem")
	machine(t)
	runTRC(t, "init")
	theirID, _ := identityOf(t)
	runTRC(t, "key", "export", "-o", theirs, "--passphrase-file", pf)

	machine(t)
	runTRC(t, "init")
	mine, _ := identityOf(t)
	if _, _, err := runTRC(t, "key", "import", "--passphrase-file", pf, theirs); err == nil || !strings.Contains(err.Error(), "--replace") {
		t.Errorf("import over a different identity = %v, want a --replace hint", err)
	}
	if got, _ := identityOf(t); got != mine {
		t.Fatal("refused import still changed the identity")
	}
	if _, errOut, err := runTRC(t, "key", "import", "--replace", "--passphrase-file", pf, theirs); err != nil {
		t.Fatalf("import --replace: %v\n%s", err, errOut)
	}
	if got, _ := identityOf(t); got != theirID {
		t.Errorf("after --replace identity = %s, want %s", got, theirID)
	}
}

// A key kept in a password manager: op read "op://…/private key" | trc key import
func TestImportBareKeyFromStdin(t *testing.T) {
	_, k, _ := ed25519.GenerateKey(nil)
	der, _ := x509.MarshalPKCS8PrivateKey(k)
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})

	var ids []string
	for range 2 {
		machine(t)
		if _, errOut, err := runTRCIn(t, bytes.NewReader(keyPEM), "key", "import"); err != nil {
			t.Fatalf("import: %v\n%s", err, errOut)
		}
		id, _ := identityOf(t)
		ids = append(ids, id)
	}
	if ids[0] != ids[1] {
		t.Errorf("one key imported on two machines gave identities %v", ids)
	}
}
