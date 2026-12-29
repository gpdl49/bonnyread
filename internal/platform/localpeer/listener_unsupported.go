//go:build !linux && !darwin && !windows

package localpeer

import "net"

// Supported reports whether this platform has a kernel peer credential
// implementation for the local endpoint.
const Supported = false

func listen(string, string, []string) (net.Listener, func(net.Conn) Peer, error) {
	return nil, nil, ErrUnsupported
}
