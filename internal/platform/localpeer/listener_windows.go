package localpeer

import (
	"errors"
	"fmt"
	"net"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

// Supported reports that the named-pipe transport is enabled. Native evidence:
// the Windows local pairing transport workflow (DACL, first-instance name,
// client token identity, administrator policy) and the Service workflow, which
// reaches the pipe of a core running as NT SERVICE\bonnyread.
const Supported = true

const pipePrefix = `\\.\pipe\`

// Clients use specific access bits. FILE_GENERIC_WRITE would also grant
// FILE_CREATE_PIPE_INSTANCE, whose bit is shared with FILE_APPEND_DATA.
const pipeClientAccess = windows.FILE_READ_DATA | windows.FILE_WRITE_DATA |
	windows.FILE_READ_ATTRIBUTES | windows.READ_CONTROL | windows.SYNCHRONIZE

func listen(path, _ string, principals []string) (net.Listener, func(net.Conn) Peer, error) {
	namespace, err := windowsNamespace()
	if err != nil {
		return nil, nil, err
	}
	return listenWindows(path, namespace, principals)
}

func listenWindows(path, namespace string, principals []string) (net.Listener, func(net.Conn) Peer, error) {
	name, err := localPipeName(path)
	if err != nil {
		return nil, nil, err
	}
	if err := impersonateNamedPipeClient.Find(); err != nil {
		return nil, nil, fmt.Errorf("resolve Windows pipe impersonation: %w", err)
	}
	identity, err := newPipeIdentity(namespace, principals)
	if err != nil {
		return nil, nil, err
	}

	// A protected DACL gives only the service SID instance-creation rights.
	// Set the owner explicitly so membership in Administrators does not
	// transfer ownership of the endpoint.
	sddl := "O:" + identity.service.String() + "D:P(A;;GA;;;" + identity.service.String() + ")"
	sddl += fmt.Sprintf("(A;;0x%x;;;%s)", pipeClientAccess, identity.admins)
	for _, sid := range identity.granted {
		sddl += fmt.Sprintf("(A;;0x%x;;;%s)", pipeClientAccess, sid)
	}
	sd, err := windows.SecurityDescriptorFromString(sddl)
	if err != nil {
		return nil, nil, fmt.Errorf("build local pipe security descriptor: %w", err)
	}
	listener := &pipeListener{addr: pipeAddr(path), name: name, security: sd, identity: identity}
	listener.pending, err = listener.create(windows.FILE_FLAG_FIRST_PIPE_INSTANCE)
	if err != nil {
		return nil, nil, err
	}
	return listener, listener.identify, nil
}

func localPipeName(path string) (*uint16, error) {
	if len(path) > len(pipePrefix) && len(path) <= 256 && strings.EqualFold(path[:len(pipePrefix)], pipePrefix) {
		for _, r := range path[len(pipePrefix):] {
			if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' || r == '_' || r == '.') {
				return nil, errors.New("invalid local pairing pipe name")
			}
		}
		return windows.UTF16PtrFromString(path)
	}
	return nil, errors.New("local pairing requires an explicit local Windows named pipe path")
}

type pipeAddr string

func (a pipeAddr) String() string  { return string(a) }
func (a pipeAddr) Network() string { return "npipe" }

type pipeListener struct {
	addr     pipeAddr
	name     *uint16
	security *windows.SECURITY_DESCRIPTOR
	identity pipeIdentity

	acceptMu sync.Mutex // Only one caller may issue ConnectNamedPipe.
	mu       sync.Mutex // Protects pending, including while issuing ConnectNamedPipe.
	pending  windows.Handle
}

func (l *pipeListener) Addr() net.Addr { return l.addr }

func (l *pipeListener) create(flags uint32) (windows.Handle, error) {
	sa := windows.SecurityAttributes{Length: uint32(unsafe.Sizeof(windows.SecurityAttributes{})), SecurityDescriptor: l.security}
	handle, err := windows.CreateNamedPipe(l.name, windows.PIPE_ACCESS_DUPLEX|windows.FILE_FLAG_OVERLAPPED|flags,
		windows.PIPE_TYPE_BYTE|windows.PIPE_READMODE_BYTE|windows.PIPE_WAIT|windows.PIPE_REJECT_REMOTE_CLIENTS,
		windows.PIPE_UNLIMITED_INSTANCES, 4096, 4096, 0, &sa)
	if err != nil {
		return 0, fmt.Errorf("create local pairing pipe: %w", err)
	}
	return handle, nil
}

func (l *pipeListener) Accept() (net.Conn, error) {
	l.acceptMu.Lock()
	defer l.acceptMu.Unlock()

	event, err := windows.CreateEvent(nil, 1, 0, nil)
	if err != nil {
		return nil, err
	}
	defer windows.CloseHandle(event)
	operation := windows.Overlapped{HEvent: event}

	l.mu.Lock()
	handle := l.pending
	if handle == 0 {
		l.mu.Unlock()
		return nil, net.ErrClosed
	}
	err = windows.ConnectNamedPipe(handle, &operation)
	l.mu.Unlock()
	if errors.Is(err, windows.ERROR_IO_PENDING) {
		var n uint32
		err = windows.GetOverlappedResult(handle, &operation, &n, true)
	}

	l.mu.Lock()
	defer l.mu.Unlock()
	if l.pending == 0 {
		return nil, net.ErrClosed
	}
	if err != nil && !errors.Is(err, windows.ERROR_PIPE_CONNECTED) && !errors.Is(err, windows.ERROR_NO_DATA) {
		return nil, fmt.Errorf("accept local pairing pipe: %w", err)
	}

	// Keep at least one server instance open while listening, even if the
	// client closed before Accept. This keeps ownership of the pipe name.
	next, createErr := l.create(0)
	if createErr != nil {
		return nil, createErr
	}
	l.pending = next
	if errors.Is(err, windows.ERROR_NO_DATA) {
		_ = windows.CloseHandle(handle)
		return nil, disconnectedPipeClient{}
	}

	file := os.NewFile(uintptr(handle), l.addr.String())
	if err := file.SetDeadline(time.Time{}); err != nil {
		_ = file.Close()
		return nil, fmt.Errorf("enable local pairing pipe deadlines: %w", err)
	}
	return &pipeConn{File: file, listener: l}, nil
}

type disconnectedPipeClient struct{}

func (disconnectedPipeClient) Error() string {
	return "local pairing pipe client disconnected before accept"
}
func (disconnectedPipeClient) Timeout() bool   { return false }
func (disconnectedPipeClient) Temporary() bool { return true }

func (l *pipeListener) Close() error {
	l.mu.Lock()
	handle := l.pending
	l.pending = 0
	if handle == 0 {
		l.mu.Unlock()
		return net.ErrClosed
	}
	// ERROR_NOT_FOUND means there is no outstanding connect to cancel.
	err := windows.CancelIoEx(handle, nil)
	l.mu.Unlock()
	if errors.Is(err, windows.ERROR_NOT_FOUND) {
		err = nil
	}

	// Accept must drain the overlapped operation before we close its handle.
	l.acceptMu.Lock()
	defer l.acceptMu.Unlock()
	return errors.Join(err, windows.CloseHandle(handle))
}

func (l *pipeListener) identify(conn net.Conn) Peer {
	pipe, ok := conn.(*pipeConn)
	if ok && pipe.listener == l {
		if peer := pipe.peer.Load(); peer != nil {
			return *peer
		}
	}
	return Peer{}
}

type pipeConn struct {
	*os.File
	listener *pipeListener
	readMu   sync.Mutex
	peer     atomic.Pointer[Peer]
}

func (c *pipeConn) LocalAddr() net.Addr  { return c.listener.addr }
func (c *pipeConn) RemoteAddr() net.Addr { return pipeAddr("local") }

func (c *pipeConn) Read(data []byte) (int, error) {
	c.readMu.Lock()
	defer c.readMu.Unlock()
	n, err := c.File.Read(data)
	if n > 0 && c.peer.Load() == nil {
		// Windows impersonates the sender of the last data read. Capture
		// that token before returning the first bytes to HTTP or reading
		// again. Bind the result for the life of this connection.
		var peer Peer
		if raw, err := c.File.SyscallConn(); err == nil {
			if err := raw.Control(func(handle uintptr) {
				peer = c.listener.identity.peer(windows.Handle(handle))
			}); err != nil {
				peer = Peer{}
			}
		}
		c.peer.Store(&peer)
	}
	return n, err
}
