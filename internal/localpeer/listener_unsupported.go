//go:build !linux

package localpeer

import "net"

func listen(string, string, []string) (net.Listener, func(net.Conn) Peer, error) {
	return nil, nil, ErrUnsupported
}
