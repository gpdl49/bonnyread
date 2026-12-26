package localpeer

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"runtime"
	"strings"
	"testing"
	"time"
	"unsafe"

	"github.com/google/uuid"
	"golang.org/x/sys/windows"
)

const testPipeNamespace = "windows:machine:localpeer-test:"

func testPipe(t *testing.T, grants ...string) (*pipeListener, func(net.Conn) Peer) {
	t.Helper()
	listener, identify, err := listenWindows(pipePrefix+"bonnyread-test-"+uuid.NewString(), testPipeNamespace, grants)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	return listener.(*pipeListener), identify
}

func testPipeClient(t *testing.T, listener *pipeListener, sqos uint32) *os.File {
	t.Helper()
	handle, err := windows.CreateFile(listener.name, pipeClientAccess, 0, nil, windows.OPEN_EXISTING,
		windows.FILE_FLAG_OVERLAPPED|windows.SECURITY_SQOS_PRESENT|sqos, 0)
	if err != nil {
		t.Fatal(err)
	}
	client := os.NewFile(uintptr(handle), listener.addr.String())
	t.Cleanup(func() { _ = client.Close() })
	if err := client.SetDeadline(time.Now().Add(5 * time.Second)); err != nil {
		t.Fatal(err)
	}
	// The endpoint belongs to this isolated test process. Confirm the
	// server PID before putting any HTTP bytes on the pipe.
	var pid uint32
	if err := windows.GetNamedPipeServerProcessId(handle, &pid); err != nil || pid != uint32(os.Getpid()) {
		t.Fatalf("the test process does not own the pipe: %v", err)
	}
	return client
}

func TestWindowsPipeRejectsUnsupportedConfiguration(t *testing.T) {
	for _, path := range []string{"", "default", "localhost:7979", "bonnyread", `\\server\pipe\bonnyread`,
		`\\?\pipe\bonnyread`, pipePrefix, pipePrefix + "a\\b", pipePrefix + "a\x00b",
		pipePrefix + strings.Repeat("a", 256)} {
		if listener, _, err := listenWindows(path, testPipeNamespace, nil); err == nil {
			listener.Close()
			t.Errorf("invalid endpoint accepted: %q", path)
		}
	}

	for _, grant := range []string{"S-1-1-0", "S-1-5-19", "S-1-5-32-544", "S-invalid"} {
		path := pipePrefix + "bonnyread-test-" + uuid.NewString()
		listener, _, err := listenWindows(path, testPipeNamespace, []string{grant})
		if err == nil {
			listener.Close()
			t.Fatalf("invalid user grant accepted: %q", grant)
		}
		// Refusing the grant leaves the endpoint name available.
		listener, _, err = listenWindows(path, testPipeNamespace, nil)
		if err != nil {
			t.Fatal(err)
		}
		listener.Close()
	}
	if Supported {
		t.Fatal("Windows application startup was enabled without native validation")
	}
}

func TestWindowsPipeDACLAndExclusiveName(t *testing.T) {
	grant := testGuestSID(t)
	listener, _ := testPipe(t, grant.String(), grant.String())
	checkSecurity := func(handle windows.Handle) {
		t.Helper()
		sd, err := windows.GetSecurityInfo(handle, windows.SE_FILE_OBJECT, windows.OWNER_SECURITY_INFORMATION|windows.DACL_SECURITY_INFORMATION)
		if err != nil {
			t.Fatal(err)
		}
		owner, _, err := sd.Owner()
		if err != nil || owner == nil || !listener.identity.service.Equals(owner) {
			t.Fatalf("pipe not owned by the service: %v", err)
		}
		control, _, err := sd.Control()
		if err != nil || control&windows.SE_DACL_PROTECTED == 0 {
			t.Fatalf("pipe DACL is not protected: control=%#x err=%v", control, err)
		}
		dacl, _, err := sd.DACL()
		if err != nil || dacl == nil || dacl.AceCount != 3 {
			t.Fatalf("unexpected pipe DACL: %v", err)
		}
		for index, want := range []*windows.SID{listener.identity.service, listener.identity.admins, grant} {
			var ace *windows.ACCESS_ALLOWED_ACE
			if err := windows.GetAce(dacl, uint32(index), &ace); err != nil {
				t.Fatal(err)
			}
			sid := (*windows.SID)(unsafe.Pointer(&ace.SidStart))
			if ace.Header.AceType != windows.ACCESS_ALLOWED_ACE_TYPE || !sid.Equals(want) {
				t.Fatal("unexpected pipe access entry")
			}
			if index == 0 && ace.Mask&(windows.GENERIC_ALL|windows.FILE_APPEND_DATA) == 0 {
				t.Fatalf("service ACE lacks instance creation: %#x", ace.Mask)
			}
			if index > 0 && (ace.Mask != pipeClientAccess || ace.Mask&windows.FILE_APPEND_DATA != 0) {
				t.Fatalf("unexpected client access mask: %#x", ace.Mask)
			}
		}
	}
	checkSecurity(listener.pending)
	client := testPipeClient(t, listener, windows.SECURITY_IDENTIFICATION)
	conn, err := listener.Accept()
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	client.Close()
	conn.Close()

	// The listener holds its name even between active connections.
	other, _, err := listenWindows(listener.addr.String(), testPipeNamespace, nil)
	if other != nil {
		other.Close()
	}
	if !errors.Is(err, windows.ERROR_ACCESS_DENIED) {
		t.Fatalf("duplicate first instance: got %v, want access denied", err)
	}
	checkSecurity(listener.pending)
}

func TestWindowsPipeHTTPPeer(t *testing.T) {
	for _, tc := range []struct {
		name string
		sqos uint32
		want bool
	}{
		{"identification", windows.SECURITY_IDENTIFICATION, true},
		{"impersonation", windows.SECURITY_IMPERSONATION, true},
		{"anonymous", windows.SECURITY_ANONYMOUS, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			listener, identify := testPipe(t)
			client := testPipeClient(t, listener, tc.sqos)
			want := Peer{}
			if tc.want {
				sid := listener.identity.service
				want = Peer{Subject: testPipeNamespace + sid.String(), Allowed: true, BreakGlass: true, Privileged: sid.IsWellKnown(windows.WinLocalSystemSid)}
			}
			endpoint := newEndpoint(listener, identify, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				peer := FromContext(r.Context())
				if peer != want {
					t.Errorf("HTTP peer = %+v, want %+v", peer, want)
				}
				if peer.Allowed {
					w.WriteHeader(http.StatusNoContent)
				} else {
					w.WriteHeader(http.StatusForbidden)
				}
			}))
			done := make(chan error, 1)
			go func() { done <- endpoint.Serve() }()
			defer func() {
				_ = client.Close()
				if err := endpoint.Close(); err != nil {
					t.Error(err)
				}
				if err := <-done; err != nil {
					t.Error(err)
				}
			}()
			reader := bufio.NewReader(client)
			for range 2 {
				if _, err := fmt.Fprint(client, "GET /api/v1/meta HTTP/1.1\r\nHost: local\r\nX-Forwarded-User: SYSTEM\r\n\r\n"); err != nil {
					t.Fatal(err)
				}
				response, err := http.ReadResponse(reader, nil)
				if err != nil {
					t.Fatal(err)
				}
				response.Body.Close()
				if tc.want && response.StatusCode != http.StatusNoContent || !tc.want && response.StatusCode != http.StatusForbidden {
					t.Fatalf("HTTP status %d", response.StatusCode)
				}
			}
		})
	}
}

func TestWindowsPipeExplicitGrantMatchesTokenUser(t *testing.T) {
	// Keep the test process on the DACL so it can connect. Select which
	// captured SIDs may pass the token policy independently of the DACL.
	other, err := windows.CreateWellKnownSid(windows.WinNullSid)
	if err != nil {
		t.Fatal(err)
	}
	for _, granted := range []bool{true, false} {
		t.Run(fmt.Sprintf("granted=%t", granted), func(t *testing.T) {
			listener, identify := testPipe(t)
			service := listener.identity.service
			listener.identity.service = other
			listener.identity.admins = other
			if granted {
				listener.identity.granted = []*windows.SID{service}
			}

			client := testPipeClient(t, listener, windows.SECURITY_IDENTIFICATION)
			conn, err := listener.Accept()
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close()
			if err := conn.SetReadDeadline(time.Now().Add(5 * time.Second)); err != nil {
				t.Fatal(err)
			}
			if _, err := client.Write([]byte("x")); err != nil {
				t.Fatal(err)
			}
			if _, err := io.ReadFull(conn, make([]byte, 1)); err != nil {
				t.Fatal(err)
			}
			peer := identify(conn)
			if peer.Allowed != granted || peer.Subject != testPipeNamespace+service.String() {
				t.Fatalf("unexpected Windows SID policy: %+v", peer)
			}
		})
	}
}

func TestWindowsPipeAcceptCloseAndReadDeadline(t *testing.T) {
	listener, identify := testPipe(t)
	client := testPipeClient(t, listener, windows.SECURITY_IDENTIFICATION)
	conn, err := listener.Accept()
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if err := conn.SetReadDeadline(time.Now().Add(50 * time.Millisecond)); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Read(make([]byte, 1)); !errors.Is(err, os.ErrDeadlineExceeded) {
		t.Fatalf("idle pipe read returned %v", err)
	}
	left, right := net.Pipe()
	defer left.Close()
	defer right.Close()
	if identify(left) != (Peer{}) || identify(conn) != (Peer{}) {
		t.Fatal("identified a connection without pipe client credentials")
	}

	started := make(chan struct{})
	done := make(chan error, 1)
	go func() {
		close(started)
		accepted, err := listener.Accept()
		if accepted != nil {
			accepted.Close()
		}
		done <- err
	}()
	<-started
	if err := listener.Close(); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if !errors.Is(err, net.ErrClosed) {
			t.Fatalf("closed accept returned %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("close did not release Accept")
	}
	_ = client.Close()
	if err := conn.SetReadDeadline(time.Now().Add(5 * time.Second)); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Read(make([]byte, 1)); !errors.Is(err, io.EOF) {
		t.Fatalf("disconnected pipe read returned %v", err)
	}
}

// A restricting SID adds a second access check to the runner's own token.
// This exercises the kernel DACL without creating users or storing passwords.
func TestWindowsPipeRestrictedClientAccess(t *testing.T) {
	grant := testGuestSID(t)
	token := testRestrictedToken(t, nil, grant)
	ungranted, _ := testPipe(t)
	granted, identify := testPipe(t, grant.String())

	open := func(listener *pipeListener) (windows.Handle, error) {
		return windows.CreateFile(listener.name, pipeClientAccess, 0, nil, windows.OPEN_EXISTING,
			windows.FILE_FLAG_OVERLAPPED|windows.SECURITY_SQOS_PRESENT|windows.SECURITY_IMPERSONATION, 0)
	}
	err := testWithThreadToken(t, token, func() error {
		handle, err := open(ungranted)
		if err == nil {
			windows.CloseHandle(handle)
		}
		return err
	})
	if !errors.Is(err, windows.ERROR_ACCESS_DENIED) {
		t.Fatalf("open pipe without a matching restricting SID: got %v, want access denied", err)
	}

	// FILE_APPEND_DATA shares its bit with FILE_CREATE_PIPE_INSTANCE. Check
	// instance creation by opening the server end with the same parameters
	// under both tokens.
	createInstance := func() error {
		handle, err := windows.CreateNamedPipe(granted.name, windows.PIPE_ACCESS_DUPLEX|windows.FILE_FLAG_OVERLAPPED,
			windows.PIPE_REJECT_REMOTE_CLIENTS, windows.PIPE_UNLIMITED_INSTANCES, 4096, 4096, 0, nil)
		if err == nil {
			return windows.CloseHandle(handle)
		}
		return err
	}
	if err := createInstance(); err != nil {
		t.Fatalf("create server instance as service: %v", err)
	}
	if err := testWithThreadToken(t, token, createInstance); !errors.Is(err, windows.ERROR_ACCESS_DENIED) {
		t.Fatalf("create server instance as granted client: got %v, want access denied", err)
	}

	var handle windows.Handle
	err = testWithThreadToken(t, token, func() error {
		var err error
		handle, err = open(granted)
		return err
	})
	if err != nil {
		t.Fatalf("open pipe with matching restricting SID: %v", err)
	}
	client := os.NewFile(uintptr(handle), granted.addr.String())
	defer client.Close()
	if err := client.SetWriteDeadline(time.Now().Add(5 * time.Second)); err != nil {
		t.Fatal(err)
	}
	conn, err := granted.Accept()
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if err := conn.SetReadDeadline(time.Now().Add(5 * time.Second)); err != nil {
		t.Fatal(err)
	}
	if _, err := client.Write([]byte("x")); err != nil {
		t.Fatal(err)
	}
	if _, err := io.ReadFull(conn, make([]byte, 1)); err != nil {
		t.Fatal(err)
	}
	// Restricting SIDs affect access checks, but do not replace the token user.
	sid := granted.identity.service
	want := Peer{Subject: testPipeNamespace + sid.String(), Allowed: true, BreakGlass: true, Privileged: sid.IsWellKnown(windows.WinLocalSystemSid)}
	if got := identify(conn); got != want {
		t.Fatalf("restricted client's peer = %+v, want %+v", got, want)
	}
}

func TestWindowsPipeAdministratorTokenPolicy(t *testing.T) {
	identity, err := newPipeIdentity(testPipeNamespace, nil)
	if err != nil {
		t.Fatal(err)
	}
	user := identity.service
	identity.service = testSID(t, windows.WinNullSid)

	var process windows.Token
	if err := windows.OpenProcessToken(windows.CurrentProcess(), windows.TOKEN_DUPLICATE, &process); err != nil {
		t.Fatal(err)
	}
	defer process.Close()
	effective := testImpersonationToken(t, process)
	admin, err := effective.IsMember(identity.admins)
	if err != nil {
		t.Fatal(err)
	}
	withoutAdmin := testRestrictedToken(t, identity.admins, nil)
	for _, tc := range []struct {
		name    string
		token   windows.Token
		allowed bool
	}{
		{"effective", effective, admin && effective.IsElevated()},
		{"admin_disabled", withoutAdmin, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var got Peer
			if err := testWithThreadToken(t, tc.token, func() error {
				got = identity.threadPeer()
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			system := user.IsWellKnown(windows.WinLocalSystemSid)
			want := Peer{Subject: testPipeNamespace + user.String(), Allowed: tc.allowed, BreakGlass: tc.allowed || system, Privileged: system}
			if got != want {
				t.Fatalf("peer = %+v, want %+v", got, want)
			}
		})
	}
}

func testGuestSID(t *testing.T) *windows.SID {
	t.Helper()
	// USER_MODALS_INFO_2 supplies the local SAM domain SID so the built-in
	// Guest SID can be found even if the account was renamed or localized.
	// The tests only use its SID; the account can remain disabled.
	type userModalsInfo2 struct {
		domainName *uint16
		domainSID  *windows.SID
	}
	var info *userModalsInfo2
	const domainInfoLevel = 2
	get := windows.NewLazySystemDLL("netapi32.dll").NewProc("NetUserModalsGet")
	status, _, _ := get.Call(0, domainInfoLevel, uintptr(unsafe.Pointer(&info)))
	if status != 0 {
		t.Fatalf("get local SAM domain: %v", windows.Errno(status))
	}
	defer windows.NetApiBufferFree((*byte)(unsafe.Pointer(info)))
	sid, err := windows.CreateWellKnownDomainSid(windows.WinAccountGuestSid, info.domainSID)
	if err != nil {
		t.Fatal(err)
	}
	return sid
}

func testSID(t *testing.T, kind windows.WELL_KNOWN_SID_TYPE) *windows.SID {
	t.Helper()
	sid, err := windows.CreateWellKnownSid(kind)
	if err != nil {
		t.Fatal(err)
	}
	return sid
}

func testRestrictedToken(t *testing.T, disabled, restricting *windows.SID) windows.Token {
	t.Helper()
	var process windows.Token
	if err := windows.OpenProcessToken(windows.CurrentProcess(), windows.TOKEN_DUPLICATE, &process); err != nil {
		t.Fatal(err)
	}
	defer process.Close()

	var disabledCount, restrictingCount uintptr
	var disabledEntry, restrictingEntry windows.SIDAndAttributes
	if disabled != nil {
		disabledCount = 1
		disabledEntry.Sid = disabled
	}
	if restricting != nil {
		restrictingCount = 1
		restrictingEntry.Sid = restricting
	}
	var restricted windows.Token
	create := windows.NewLazySystemDLL("advapi32.dll").NewProc("CreateRestrictedToken")
	ok, _, err := create.Call(uintptr(process), 0, disabledCount, uintptr(unsafe.Pointer(&disabledEntry)), 0, 0,
		restrictingCount, uintptr(unsafe.Pointer(&restrictingEntry)), uintptr(unsafe.Pointer(&restricted)))
	if ok == 0 {
		t.Fatalf("create restricted test token: %v", err)
	}
	defer restricted.Close()
	return testImpersonationToken(t, restricted)
}

func testImpersonationToken(t *testing.T, source windows.Token) windows.Token {
	t.Helper()
	var token windows.Token
	if err := windows.DuplicateTokenEx(source, windows.TOKEN_IMPERSONATE|windows.TOKEN_QUERY, nil,
		windows.SecurityImpersonation, windows.TokenImpersonation, &token); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = token.Close() })
	return token
}

func testWithThreadToken(t *testing.T, token windows.Token, operation func() error) error {
	t.Helper()
	// Keep impersonation on a separate thread and retire it if reverting fails.
	type result struct {
		operationErr error
		tokenErr     error
	}
	done := make(chan result, 1)
	go func() {
		runtime.LockOSThread()
		if err := windows.SetThreadToken(nil, token); err != nil {
			runtime.UnlockOSThread()
			done <- result{tokenErr: err}
			return
		}
		operationErr := operation()
		err := windows.RevertToSelf()
		if err == nil {
			runtime.UnlockOSThread()
		}
		done <- result{operationErr: operationErr, tokenErr: err}
	}()
	out := <-done
	if out.tokenErr != nil {
		t.Fatalf("set or revert test thread token: %v", out.tokenErr)
	}
	return out.operationErr
}
