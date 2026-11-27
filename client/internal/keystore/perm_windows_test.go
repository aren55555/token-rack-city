// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Aren Patel

//go:build windows

package keystore

import (
	"path/filepath"
	"testing"

	"golang.org/x/sys/windows"
)

// The saved identity keeps exactly the access list makePrivate set, after
// the rename from its temporary name.
func TestSavedFileIsPrivate(t *testing.T) {
	path := filepath.Join(t.TempDir(), "identity.json")
	if err := Save(path, generate(t)); err != nil {
		t.Fatal(err)
	}
	sd, err := windows.GetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		t.Fatal(err)
	}
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		t.Fatal(err)
	}
	if got, want := sd.String(), privateSDDL(user.User.Sid.String()); got != want {
		t.Errorf("access list = %s, want %s", got, want)
	}
}
