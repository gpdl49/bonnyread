package localpeer

import (
	"net"
	"os"
	"os/user"
	"path/filepath"
	"strconv"
	"testing"

	"golang.org/x/sys/unix"
)

func TestLinuxKernelPeerAndSocketPermissions(t *testing.T) {
	// Keep the pathname short enough for sockaddr_un independently of the
	// path used by the Go test runner.
	base, err := os.MkdirTemp("/dev/shm", "br-peer-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(base) })
	path := filepath.Join(base, "run", "br.sock")
	group, err := user.LookupGroupId(strconv.Itoa(os.Getegid()))
	if err != nil {
		t.Fatal(err)
	}
	listener, identify, err := listen(path, group.Name, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	info, err := os.Lstat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0660 || info.Mode()&os.ModeSocket == 0 {
		t.Fatalf("unexpected socket mode %v", info.Mode())
	}
	client, err := net.Dial("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	conn, err := listener.Accept()
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	uid := uint32(os.Geteuid())
	peer := identify(conn)
	if !peer.Allowed || peer.Subject == "" || peer.Privileged != (uid == 0) {
		t.Fatalf("unexpected OS peer policy result: allowed=%t privileged=%t", peer.Allowed, peer.Privileged)
	}

	if uid != 0 {
		const nonexistent = ^uint32(0)
		denied := identifyLinux(conn, "test:", nonexistent, nonexistent, nil)
		if denied.Subject != "test:"+strconv.FormatUint(uint64(uid), 10) || denied.Allowed {
			t.Fatal("unexpected UID or unauthorized kernel peer admitted")
		}
		if peer := identifyLinux(conn, "test:", nonexistent, nonexistent, []uint32{uid}); !peer.Allowed {
			t.Fatal("explicitly granted kernel peer denied")
		}
		if peer := identifyLinux(conn, "test:", nonexistent, uint32(os.Getegid()), nil); !peer.Allowed {
			t.Fatal("kernel primary group grant denied")
		}
		groups, err := unix.Getgroups()
		if err != nil {
			t.Fatal(err)
		}
		for _, gid := range groups {
			if gid != os.Getegid() {
				if peer := identifyLinux(conn, "test:", nonexistent, uint32(gid), nil); !peer.Allowed {
					t.Fatal("kernel supplementary group grant denied")
				}
				break
			}
		}
	}

	occupied := filepath.Join(base, "run", "existing")
	if err := os.WriteFile(occupied, []byte("keep"), 0600); err != nil {
		t.Fatal(err)
	}
	if other, _, err := listen(occupied, group.Name, nil); err == nil {
		other.Close()
		t.Fatal("an existing pathname was replaced")
	}
	if body, err := os.ReadFile(occupied); err != nil || string(body) != "keep" {
		t.Fatal("an existing pathname was modified")
	}
}
