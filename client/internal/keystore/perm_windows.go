// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Aren Patel

//go:build windows

package keystore

import (
	"os"

	"golang.org/x/sys/windows"
)

// makePrivate replaces the file's inherited permissions with a protected
// access list that grants only the current user full control. Renaming the
// file within the same volume keeps the list.
func makePrivate(f *os.File) error {
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return err
	}
	sd, err := windows.SecurityDescriptorFromString("D:P(A;;FA;;;" + user.User.Sid.String() + ")")
	if err != nil {
		return err
	}
	dacl, _, err := sd.DACL()
	if err != nil {
		return err
	}
	return windows.SetSecurityInfo(windows.Handle(f.Fd()), windows.SE_FILE_OBJECT,
		windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION,
		nil, nil, dacl, nil)
}

// checkPrivate is a no-op on Windows: trc sets the access list when writing
// the file, and the user's %AppData% is private by default.
func checkPrivate(string) error { return nil }
