// Package localpeer serves HTTP over an OS-authenticated local connection.
package localpeer

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"sync"
	"time"
)

var ErrUnsupported = errors.New("local pairing startup is unavailable on this platform")

// Peer identifies the OS account that opened the connection.
type Peer struct {
	Subject    string
	Privileged bool // Root or the equivalent system identity; never linked.
	// BreakGlass marks the service account, root/SYSTEM or an elevated
	// Administrator, who may run CLI break-glass commands (API-094).
	BreakGlass bool
	Allowed    bool
}

type peerKey struct{}

func FromContext(ctx context.Context) Peer {
	if identify, ok := ctx.Value(peerKey{}).(func() Peer); ok {
		return identify()
	}
	return Peer{}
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
		ErrorLog:          slog.NewLogLogger(slog.Default().Handler(), slog.LevelError),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       15 * time.Second,
		WriteTimeout:      30 * time.Second,
		IdleTimeout:       30 * time.Second,
		MaxHeaderBytes:    8192,
		ConnContext: func(ctx context.Context, conn net.Conn) context.Context {
			// Windows can identify the client only after reading from the pipe.
			return context.WithValue(ctx, peerKey{}, sync.OnceValue(func() Peer { return identify(conn) }))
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
