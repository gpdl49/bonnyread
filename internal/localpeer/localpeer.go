// Package localpeer serves HTTP over an OS-authenticated local connection.
package localpeer

import (
	"context"
	"errors"
	"net"
	"net/http"
	"time"
)

var ErrUnsupported = errors.New("local pairing has no peer credential implementation on this platform")

// Peer identifies the OS account that opened the connection.
type Peer struct {
	Subject    string
	Privileged bool // Root or the equivalent system identity; never linked.
	Allowed    bool
}

type peerKey struct{}

func FromContext(ctx context.Context) Peer {
	peer, _ := ctx.Value(peerKey{}).(Peer)
	return peer
}

type Endpoint struct {
	listener net.Listener
	server   *http.Server
}

func Listen(path, group string, principals []string, handler http.Handler) (*Endpoint, error) {
	listener, identify, err := listen(path, group, principals)
	if err != nil {
		return nil, err
	}
	return newEndpoint(listener, identify, handler), nil
}

func newEndpoint(listener net.Listener, identify func(net.Conn) Peer, handler http.Handler) *Endpoint {
	return &Endpoint{listener: listener, server: &http.Server{
		Handler:           handler,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       15 * time.Second,
		WriteTimeout:      30 * time.Second,
		IdleTimeout:       30 * time.Second,
		MaxHeaderBytes:    8192,
		ConnContext: func(ctx context.Context, conn net.Conn) context.Context {
			return context.WithValue(ctx, peerKey{}, identify(conn))
		},
	}}
}

func (e *Endpoint) Serve() error {
	err := e.server.Serve(e.listener)
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}

func (e *Endpoint) Close() error {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	shutdownErr := e.server.Shutdown(ctx)
	if shutdownErr != nil {
		shutdownErr = errors.Join(shutdownErr, e.server.Close())
	}
	// Shutdown does not close a listener if Serve was never reached.
	err := e.listener.Close()
	if errors.Is(err, net.ErrClosed) {
		err = nil
	}
	return errors.Join(shutdownErr, err)
}
