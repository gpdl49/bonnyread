//go:build windows

package service

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"golang.org/x/sys/windows"
)

// The data directory ends up with a protected DACL for SYSTEM,
// Administrators and the service account, and nothing below it keeps an
// explicit grant (DEP-033). The runner is elevated, as the installer is.
func TestRestrictDataDir(t *testing.T) {
	dir := t.TempDir()
	child := filepath.Join(dir, "state", "bonnyread.sqlite3")
	if err := os.MkdirAll(filepath.Dir(child), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(child, []byte("x"), 0o640); err != nil {
		t.Fatal(err)
	}
	// An explicit grant to Everyone that the reset must remove.
	everyone, err := windows.SecurityDescriptorFromString("D:(A;;FA;;;WD)")
	if err != nil {
		t.Fatal(err)
	}
	dacl, _, _ := everyone.DACL()
	if err := windows.SetNamedSecurityInfo(child, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION, nil, nil, dacl, nil); err != nil {
		t.Fatal(err)
	}

	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		t.Fatal(err)
	}
	service := user.User.Sid
	if err := restrictDataDir(dir, service); err != nil {
		t.Fatal(err)
	}

	sddl := func(path string) string {
		sd, err := windows.GetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.OWNER_SECURITY_INFORMATION|windows.DACL_SECURITY_INFORMATION)
		if err != nil {
			t.Fatal(err)
		}
		return sd.String()
	}
	root := sddl(dir)
	if !strings.HasPrefix(root, "O:BAD:P") {
		t.Errorf("root %s: want owner Administrators and a protected DACL", root)
	}
	// SDDL abbreviates well-known SIDs (the runner may be the built-in
	// Administrator, "LA"), so format the expected ACE the same way.
	want, err := windows.SecurityDescriptorFromString("D:(A;OICI;" + modifyRights + ";;;" + service.String() + ")")
	if err != nil {
		t.Fatal(err)
	}
	serviceACE := strings.TrimPrefix(want.String(), "D:")
	aces := regexp.MustCompile(`\([^)]*\)`).FindAllString(root, -1)
	if len(aces) != 3 || !strings.Contains(root, "(A;OICI;FA;;;SY)") || !strings.Contains(root, "(A;OICI;FA;;;BA)") ||
		!strings.Contains(root, serviceACE) {
		t.Errorf("root DACL %s", root)
	}
	for _, path := range []string{filepath.Dir(child), child} {
		got := sddl(path)
		if strings.Contains(got, ";;;WD)") {
			t.Errorf("%s keeps the Everyone grant: %s", path, got)
		}
		for _, ace := range regexp.MustCompile(`\(([^)]*)\)`).FindAllStringSubmatch(got, -1) {
			if !strings.Contains(strings.Split(ace[1], ";")[1], "ID") {
				t.Errorf("%s has an explicit ACE %s", path, ace[0])
			}
		}
	}
}

func TestCurrentUserPrincipal(t *testing.T) {
	sid, err := CurrentUserPrincipal()
	if err != nil || !strings.HasPrefix(sid, "S-1-5-") {
		t.Fatalf("CurrentUserPrincipal = %q, %v", sid, err)
	}
}
