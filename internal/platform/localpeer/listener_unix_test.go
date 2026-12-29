//go:build linux || darwin

package localpeer

import (
	"context"
	"net"
	"net/http"
	"os"
	"os/user"
	"path/filepath"
	"runtime"
	"strconv"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// socketTempDir returns a short, symlink-free directory so that socket paths
// fit sockaddr_un and the ancestor ownership check sees real directories.
func socketTempDir(t *testing.T, prefix string) string {
	t.Helper()
	parent := ""
	if runtime.GOOS == "linux" {
		parent = "/dev/shm"
	}
	base, err := os.MkdirTemp(parent, prefix)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(base) })
	resolved, err := filepath.EvalSymlinks(base)
	if err != nil {
		t.Fatal(err)
	}
	return resolved
}

func ownGroup(t *testing.T) *user.Group {
	t.Helper()
	group, err := user.LookupGroupId(strconv.Itoa(os.Getegid()))
	if err != nil {
		t.Fatal(err)
	}
	return group
}

func acceptPair(t *testing.T, listener net.Listener, path string) net.Conn {
	t.Helper()
	client, err := net.Dial("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = client.Close() })
	conn, err := listener.Accept()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	return conn
}

func TestKernelPeerAndSocketPermissions(t *testing.T) {
	base := socketTempDir(t, "br-peer-")
	path := filepath.Join(base, "run", "br.sock")
	group := ownGroup(t)
	listener, identifyPeer, err := listen(path, group.Name, nil)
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
	dir, err := os.Lstat(filepath.Dir(path))
	if err != nil {
		t.Fatal(err)
	}
	if dir.Mode().Perm() != 0750 {
		t.Fatalf("unexpected endpoint directory mode %v", dir.Mode())
	}
	conn := acceptPair(t, listener, path)
	uid := uint32(os.Geteuid())
	peer := identifyPeer(conn)
	if !peer.Allowed || peer.Privileged != (uid == 0) {
		t.Fatalf("unexpected OS peer policy result: allowed=%t privileged=%t", peer.Allowed, peer.Privileged)
	}
	namespace, err := localNamespace(filepath.Dir(path))
	if err != nil {
		t.Fatal(err)
	}
	if want := namespace + strconv.FormatUint(uint64(uid), 10); peer.Subject != want {
		t.Fatalf("subject %q, want %q", peer.Subject, want)
	}
	if again, err := localNamespace(filepath.Dir(path)); err != nil || again != namespace {
		t.Fatal("local pairing namespace is not stable")
	}

	if uid != 0 {
		const nonexistent = ^uint32(0)
		denied := identify(conn, "test:", nonexistent, nonexistent, nil)
		if denied.Subject != "test:"+strconv.FormatUint(uint64(uid), 10) || denied.Allowed || denied.Privileged {
			t.Fatal("unexpected UID or unauthorized kernel peer admitted")
		}
		if peer := identify(conn, "test:", uid, nonexistent, nil); !peer.Allowed {
			t.Fatal("service account peer denied")
		}
		if peer := identify(conn, "test:", nonexistent, nonexistent, []uint32{uid + 1}); peer.Allowed {
			t.Fatal("a grant for another UID admitted the peer")
		}
		if peer := identify(conn, "test:", nonexistent, nonexistent, []uint32{uid}); !peer.Allowed {
			t.Fatal("explicitly granted kernel peer denied")
		}
		if peer := identify(conn, "test:", nonexistent, uint32(os.Getegid()), nil); !peer.Allowed {
			t.Fatal("kernel primary group grant denied")
		}
		groups, err := unix.Getgroups()
		if err != nil {
			t.Fatal(err)
		}
		for _, gid := range groups {
			if gid != os.Getegid() {
				if peer := identify(conn, "test:", nonexistent, uint32(gid), nil); !peer.Allowed {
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
	// A second service must not take over a live endpoint.
	if other, _, err := listen(path, group.Name, nil); err == nil {
		other.Close()
		t.Fatal("a live endpoint was replaced")
	}
}

func TestPeerIdentificationFailsClosed(t *testing.T) {
	uid := uint32(os.Geteuid())
	gid := uint32(os.Getegid())
	// A connection without kernel peer credentials is never identified,
	// even when every grant would match the current process.
	left, right := net.Pipe()
	defer left.Close()
	defer right.Close()
	if peer := identify(left, "test:", uid, gid, []uint32{uid}); peer != (Peer{}) {
		t.Fatalf("non-socket connection identified: %+v", peer)
	}

	base := socketTempDir(t, "br-closed-")
	path := filepath.Join(base, "run", "br.sock")
	listener, identifyPeer, err := listen(path, ownGroup(t).Name, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	conn := acceptPair(t, listener, path)
	_ = conn.Close()
	if peer := identifyPeer(conn); peer != (Peer{}) {
		t.Fatalf("closed connection identified: %+v", peer)
	}

	tcp, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Skipf("loopback TCP unavailable: %v", err)
	}
	defer tcp.Close()
	client, err := net.Dial("tcp", tcp.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	server, err := tcp.Accept()
	if err != nil {
		t.Fatal(err)
	}
	defer server.Close()
	if peer := identify(server, "test:", uid, gid, []uint32{uid}); peer != (Peer{}) {
		t.Fatalf("TCP connection identified: %+v", peer)
	}

}

func TestListenRefusesUnsafeEndpointDirectories(t *testing.T) {
	base := socketTempDir(t, "br-unsafe-")
	group := ownGroup(t).Name
	shared := filepath.Join(base, "shared")
	if err := os.Mkdir(shared, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(shared, 0777); err != nil {
		t.Fatal(err)
	}
	if listener, _, err := listen(filepath.Join(shared, "run", "br.sock"), group, nil); err == nil {
		listener.Close()
		t.Fatal("endpoint created below a directory writable by other users")
	}

	target := filepath.Join(base, "target")
	if err := os.Mkdir(target, 0700); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(base, "link")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	if listener, _, err := listen(filepath.Join(link, "br.sock"), group, nil); err == nil {
		listener.Close()
		t.Fatal("endpoint created through a symlinked endpoint directory")
	}
	if _, err := os.Lstat(filepath.Join(target, "br.sock")); !os.IsNotExist(err) {
		t.Fatal("a socket was created through the symlink")
	}

	if listener, _, err := listen(filepath.Join(base, "run", "br.sock"), "bonnyread-test-missing-group", nil); err == nil {
		listener.Close()
		t.Fatal("endpoint created for a group that does not exist")
	}
}

func TestEndpointCarriesKernelPeerIntoRequests(t *testing.T) {
	uid := uint32(os.Geteuid())
	if uid == 0 {
		t.Skip("root is always an allowed peer")
	}
	base := socketTempDir(t, "br-http-")
	path := filepath.Join(base, "run", "br.sock")
	listener, _, err := listen(path, ownGroup(t).Name, nil)
	if err != nil {
		t.Fatal(err)
	}
	const nonexistent = ^uint32(0)
	// The same kernel credentials under a policy that names another service
	// account and group: the request is identified but not allowed.
	seen := make(chan Peer, 1)
	endpoint := newEndpoint(listener, func(conn net.Conn) Peer {
		return identify(conn, "test:", nonexistent, nonexistent, nil)
	}, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen <- FromContext(r.Context())
		w.WriteHeader(http.StatusNoContent)
	}))
	done := make(chan error, 1)
	go func() { done <- endpoint.Serve() }()
	transport := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", path)
	}}
	defer transport.CloseIdleConnections()
	// Headers cannot assert an identity; only the kernel credentials count.
	req, err := http.NewRequest(http.MethodGet, "http://local/api/v1/meta", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("X-Forwarded-User", "root")
	resp, err := (&http.Client{Transport: transport, Timeout: 10 * time.Second}).Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	peer := <-seen
	if peer.Allowed || peer.Privileged || peer.Subject != "test:"+strconv.FormatUint(uint64(uid), 10) {
		t.Fatalf("unexpected request peer: %+v", peer)
	}
	if err := endpoint.Close(); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}
