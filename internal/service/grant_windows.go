//go:build windows

package service

import (
	"fmt"
	"io/fs"
	"path/filepath"

	"golang.org/x/sys/windows"
)

// %ProgramData% lets every local user read, and the data directory holds the
// database, secrets and the logged setup URL (DEP-033). The directory gets a
// protected DACL: SYSTEM and Administrators full control, the service's
// virtual account modify rights, all inherited by everything below it.
const (
	dataDirOwner = "BA"
	dataDirBase  = "(A;OICI;FA;;;SY)(A;OICI;FA;;;BA)"
	modifyRights = "0x1301bf"
)

// grantDataDir runs before the service exists: it already locks the
// directory down to SYSTEM and Administrators.
func grantDataDir(dir, account string) error {
	if account == "" {
		return nil
	}
	return restrictDataDir(dir, nil)
}

// grantAfterInstall adds the service's virtual account, which exists only
// once the service is registered.
func grantAfterInstall(dir, account string) error {
	if account == "" {
		return nil
	}
	sid, _, _, err := windows.LookupSID("", account)
	if err != nil {
		return fmt.Errorf("look up %s: %w", account, err)
	}
	return restrictDataDir(dir, sid)
}

// restrictDataDir replaces the directory's owner and DACL, then resets
// everything below it to inherit only, like `icacls /reset /T`, so grants
// left by whoever created the files do not survive.
func restrictDataDir(dir string, service *windows.SID) error {
	sddl := "O:" + dataDirOwner + "D:P" + dataDirBase
	if service != nil {
		sddl += "(A;OICI;" + modifyRights + ";;;" + service.String() + ")"
	}
	sd, err := windows.SecurityDescriptorFromString(sddl)
	if err != nil {
		return err
	}
	owner, _, err := sd.Owner()
	if err != nil {
		return err
	}
	dacl, _, err := sd.DACL()
	if err != nil {
		return err
	}
	if err := windows.SetNamedSecurityInfo(dir, windows.SE_FILE_OBJECT,
		windows.OWNER_SECURITY_INFORMATION|windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION,
		owner, nil, dacl, nil); err != nil {
		return fmt.Errorf("set the ACL of %s: %w", dir, err)
	}
	// An empty, not a NULL, DACL: a NULL DACL would grant everyone access.
	empty, err := windows.SecurityDescriptorFromString("D:")
	if err != nil {
		return err
	}
	inheritOnly, _, err := empty.DACL()
	if err != nil {
		return err
	}
	return filepath.WalkDir(dir, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if path == dir {
			return nil
		}
		if entry.Type()&fs.ModeSymlink != 0 || entry.Type()&fs.ModeIrregular != 0 {
			// SetNamedSecurityInfo would change the reparse target, which
			// may lie outside the tree; WalkDir does not descend into it.
			return nil
		}
		if err := windows.SetNamedSecurityInfo(path, windows.SE_FILE_OBJECT,
			windows.OWNER_SECURITY_INFORMATION|windows.DACL_SECURITY_INFORMATION|windows.UNPROTECTED_DACL_SECURITY_INFORMATION,
			owner, nil, inheritOnly, nil); err != nil {
			return fmt.Errorf("reset the ACL of %s: %w", path, err)
		}
		return nil
	})
}

// CurrentUserPrincipal resolves --grant-pairing current-user to the SID of
// the user running the installer (DEP-031, 11-api F1). A deployment tool
// that installs as SYSTEM has no such user: the grant is skipped.
func CurrentUserPrincipal() (string, error) {
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return "", err
	}
	if user.User.Sid.IsWellKnown(windows.WinLocalSystemSid) {
		return "", nil
	}
	return user.User.Sid.String(), nil
}
