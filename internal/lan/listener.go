package lan

import (
	"bufio"
	"errors"
	"net"
	"net/netip"
	"sync"
	"time"
)

// sniffTimeout bounds how long a new connection may take to send its first
// byte before it is dropped.
const sniffTimeout = 10 * time.Second

// split accepts connections on one port and hands each to the TLS or the
// plain listener by its first byte (a TLS handshake record starts with
// 0x16). Plain HTTP is accepted only from loopback peers, so the desktop app
// and a local browser keep working at http://127.0.0.1 while other devices
// must use TLS (DEP-003). A plain request from elsewhere gets a short 400
// and is closed.
type split struct {
	raw     net.Listener
	tls     *chanListener
	plain   *chanListener
	closeMu sync.Once
}

func newSplit(raw net.Listener) *split {
	s := &split{raw: raw, tls: newChanListener(raw.Addr()), plain: newChanListener(raw.Addr())}
	go s.run()
	return s
}

func (s *split) run() {
	for {
		conn, err := s.raw.Accept()
		if err != nil {
			var ne net.Error
			if errors.As(err, &ne) && ne.Timeout() {
				time.Sleep(5 * time.Millisecond)
				continue
			}
			s.close()
			return
		}
		go s.route(conn)
	}
}

func (s *split) route(conn net.Conn) {
	_ = conn.SetReadDeadline(time.Now().Add(sniffTimeout))
	reader := bufio.NewReader(conn)
	first, err := reader.Peek(1)
	_ = conn.SetReadDeadline(time.Time{})
	if err != nil {
		conn.Close()
		return
	}
	peeked := &peekedConn{Conn: conn, reader: reader}
	switch {
	case first[0] == 0x16:
		s.tls.deliver(peeked)
	case loopbackPeer(conn.RemoteAddr()):
		s.plain.deliver(peeked)
	default:
		_ = conn.SetWriteDeadline(time.Now().Add(time.Second))
		_, _ = conn.Write([]byte("HTTP/1.1 400 Bad Request\r\nContent-Type: text/plain; charset=utf-8\r\nConnection: close\r\nContent-Length: 46\r\n\r\nThis server accepts only HTTPS from this host\n"))
		conn.Close()
	}
}

func (s *split) close() {
	s.closeMu.Do(func() {
		s.raw.Close()
		s.tls.Close()
		s.plain.Close()
	})
}

func loopbackPeer(addr net.Addr) bool {
	ap, err := netip.ParseAddrPort(addr.String())
	return err == nil && ap.Addr().Unmap().IsLoopback()
}

type peekedConn struct {
	net.Conn
	reader *bufio.Reader
}

func (c *peekedConn) Read(p []byte) (int, error) { return c.reader.Read(p) }

// chanListener is a net.Listener fed by split.
type chanListener struct {
	addr  net.Addr
	conns chan net.Conn
	done  chan struct{}
	once  sync.Once
}

func newChanListener(addr net.Addr) *chanListener {
	return &chanListener{addr: addr, conns: make(chan net.Conn), done: make(chan struct{})}
}

func (l *chanListener) deliver(conn net.Conn) {
	select {
	case l.conns <- conn:
	case <-l.done:
		conn.Close()
	}
}

func (l *chanListener) Accept() (net.Conn, error) {
	select {
	case conn := <-l.conns:
		return conn, nil
	case <-l.done:
		return nil, net.ErrClosed
	}
}

func (l *chanListener) Close() error {
	l.once.Do(func() { close(l.done) })
	return nil
}

func (l *chanListener) Addr() net.Addr { return l.addr }
