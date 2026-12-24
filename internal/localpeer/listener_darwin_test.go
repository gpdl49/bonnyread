package localpeer

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/unix"
)

func TestDarwinRefusesPrincipalGrantsBeforeTouchingFilesystem(t *testing.T) {
	base := socketTempDir(t, "br-grant-")
	path := filepath.Join(base, "run", "br.sock")
	// root and the service account are filtered out; any other account is a
	// grant macOS cannot express on the socket.
	other := "nobody"
	listener, _, err := listen(path, ownGroup(t).Name, []string{other})
	if listener != nil || !errors.Is(err, errPrincipalGrants) {
		t.Fatalf("principal grant accepted on macOS: %v", err)
	}
	if _, err := os.Lstat(filepath.Dir(path)); !os.IsNotExist(err) {
		t.Fatal("endpoint directory created for a refused configuration")
	}
	if listener, _, err := listen(path, ownGroup(t).Name, []string{"root"}); err != nil {
		t.Fatalf("root is always allowed and needs no grant: %v", err)
	} else {
		listener.Close()
	}
}

func TestDarwinRejectsMalformedKernelCredentials(t *testing.T) {
	valid := unix.Xucred{Version: 0, Uid: 501, Ngroups: 2, Groups: [16]uint32{20, 701}}
	if groups, ok := xucredGroups(&valid); !ok || len(groups) != 2 || groups[1] != 701 {
		t.Fatalf("valid credentials rejected: %v %v", groups, ok)
	}
	for name, cred := range map[string]unix.Xucred{
		"version":    {Version: 1, Uid: 501, Ngroups: 1},
		"no groups":  {Uid: 501},
		"negative":   {Uid: 501, Ngroups: -1},
		"too many":   {Uid: 501, Ngroups: 17},
		"nobody uid": {Uid: ^uint32(0), Ngroups: 1},
	} {
		if _, ok := xucredGroups(&cred); ok {
			t.Errorf("%s: malformed credentials accepted", name)
		}
	}
	if _, ok := xucredGroups(nil); ok {
		t.Error("missing credentials accepted")
	}
}

func TestDarwinInstallationNamespace(t *testing.T) {
	dir := socketTempDir(t, "br-ns-")
	namespace, err := localNamespace(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(namespace) != len("darwin:installation:")+32+1 || namespace[:20] != "darwin:installation:" {
		t.Fatalf("unexpected macOS namespace %q", namespace)
	}
	info, err := os.Lstat(filepath.Join(dir, "pairing-namespace"))
	if err != nil || info.Mode().Perm() != 0600 {
		t.Fatalf("namespace file not private: %v %v", info, err)
	}
}
