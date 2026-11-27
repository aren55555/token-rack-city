// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Aren Patel

//go:build windows

package keystore

import (
	"path/filepath"
	"testing"
	"unsafe"

	"golang.org/x/sys/windows"
)

// fileAllAccess is FILE_ALL_ACCESS, "FA" in SDDL.
const fileAllAccess = 0x1F01FF

// The saved identity, after the rename from its temporary name, has a
// protected access list with one entry: full control for the current user.
// The list is checked field by field because Windows renders it differently
// from the SDDL makePrivate wrote (well-known SIDs as aliases such as "LA",
// plus an auto-inherited "AI" flag).
func TestSavedFileIsPrivate(t *testing.T) {
	path := filepath.Join(t.TempDir(), "identity.json")
	if err := Save(path, generate(t)); err != nil {
		t.Fatal(err)
	}
	sd, err := windows.GetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("access list: %s", sd)
	control, _, err := sd.Control()
	if err != nil {
		t.Fatal(err)
	}
	if control&windows.SE_DACL_PROTECTED == 0 {
		t.Error("access list isn't protected, so it inherits the directory's entries")
	}
	dacl, _, err := sd.DACL()
	if err != nil {
		t.Fatal(err)
	}
	if dacl.AceCount != 1 {
		t.Fatalf("access list has %d entries, want 1", dacl.AceCount)
	}
	var ace *windows.ACCESS_ALLOWED_ACE
	if err := windows.GetAce(dacl, 0, &ace); err != nil {
		t.Fatal(err)
	}
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		t.Fatal(err)
	}
	sid := (*windows.SID)(unsafe.Pointer(&ace.SidStart))
	switch {
	case ace.Header.AceType != windows.ACCESS_ALLOWED_ACE_TYPE:
		t.Errorf("entry type = %d, want access-allowed", ace.Header.AceType)
	case ace.Mask != fileAllAccess:
		t.Errorf("entry grants %#x, want full control %#x", ace.Mask, fileAllAccess)
	case !sid.Equals(user.User.Sid):
		t.Errorf("entry is for %s, want the current user %s", sid, user.User.Sid)
	}
}
