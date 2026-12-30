package localpeer

import (
	"errors"
	"net"
	"slices"
	"strconv"

	"golang.org/x/sys/unix"
)

const (
	platform = "darwin"
	// macOS has no POSIX ACLs, and its extended ACLs need libSystem calls
	// that x/sys does not wrap. Without them a granted principal outside the
	// group could never reach the socket, so refuse the configuration.
	supportsPrincipalGrants = false
)

var errPrincipalGrants = errors.New("BONNYREAD_LOCAL_PAIRING_PRINCIPALS is not supported on macOS; add the user to the local pairing group")

// macOS exposes no stable machine identity without IOKit, so each
// installation keeps the public namespace file beside the socket.
func machineNamespace() string { return "" }

func grantAccess(path string, granted []uint32, _, _ uint16) error {
	if len(granted) != 0 {
		return errPrincipalGrants
	}
	return nil
}

func identify(conn net.Conn, namespace string, serviceUID, gid uint32, granted []uint32) Peer {
	return identifyDarwin(conn, namespace, serviceUID, gid, granted)
}

func identifyDarwin(conn net.Conn, namespace string, serviceUID, gid uint32, granted []uint32) Peer {
	var peer Peer
	if !unixPeerFD(conn, func(fd int) {
		// LOCAL_PEERCRED returns the credentials the kernel captured when
		// the peer called connect(2): its effective UID and up to 16 groups,
		// the first being its effective GID. getpeereid(3) reads the same.
		cred, err := unix.GetsockoptXucred(fd, unix.SOL_LOCAL, unix.LOCAL_PEERCRED)
		if err != nil {
			return
		}
		groups, ok := xucredGroups(cred)
		if !ok {
			return
		}
		peer.Subject = namespace + strconv.FormatUint(uint64(cred.Uid), 10)
		peer.Privileged = cred.Uid == 0
		peer.BreakGlass = cred.Uid == 0 || cred.Uid == serviceUID
		peer.Allowed = allowedPeer(cred.Uid, serviceUID, granted, func() bool {
			// Groups beyond the 16 the kernel reports cannot be verified and
			// do not grant access.
			return slices.Contains(groups, gid)
		})
	}) {
		return Peer{}
	}
	return peer
}

// xucredGroups validates the structure returned by the kernel.
func xucredGroups(cred *unix.Xucred) ([]uint32, bool) {
	const xucredVersion = 0 // XUCRED_VERSION in sys/ucred.h
	if cred == nil || cred.Version != xucredVersion || cred.Uid == ^uint32(0) ||
		cred.Ngroups < 1 || int(cred.Ngroups) > len(cred.Groups) {
		return nil, false
	}
	return cred.Groups[:cred.Ngroups], true
}
