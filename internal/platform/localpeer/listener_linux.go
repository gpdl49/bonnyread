package localpeer

import (
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"os"
	"slices"
	"strconv"
	"strings"
	"unsafe"

	"golang.org/x/sys/unix"
)

const (
	platform                = "linux"
	supportsPrincipalGrants = true
)

var errPrincipalGrants error // Linux grants principals with a POSIX ACL.

func machineNamespace() string {
	if data, err := os.ReadFile("/etc/machine-id"); err == nil {
		if machine, err := hex.DecodeString(strings.TrimSpace(string(data))); err == nil && len(machine) == 16 {
			return "linux:machine:" + hex.EncodeToString(machine) + ":"
		}
	}
	return ""
}

func grantAccess(path string, granted []uint32, owner, group uint16) error {
	const acl = "system.posix_acl_access"
	if len(granted) == 0 {
		err := unix.Removexattr(path, acl)
		if errors.Is(err, unix.ENODATA) || errors.Is(err, unix.EOPNOTSUPP) {
			return nil
		}
		return err
	}
	// Linux's POSIX ACL representation has a version header followed by
	// ordered tag, permission and uid/gid entries (linux/posix_acl_xattr.h).
	data := binary.LittleEndian.AppendUint32(nil, 2)
	entry := func(tag, perm uint16, id uint32) {
		data = binary.LittleEndian.AppendUint16(data, tag)
		data = binary.LittleEndian.AppendUint16(data, perm)
		data = binary.LittleEndian.AppendUint32(data, id)
	}
	const undefinedID = ^uint32(0)
	entry(0x01, owner, undefinedID) // ACL_USER_OBJ
	for _, uid := range granted {
		entry(0x02, group, uid) // ACL_USER
	}
	entry(0x04, group, undefinedID) // ACL_GROUP_OBJ
	entry(0x10, group, undefinedID) // ACL_MASK
	entry(0x20, 0, undefinedID)     // ACL_OTHER
	if err := unix.Setxattr(path, acl, data, 0); err != nil {
		return fmt.Errorf("grant local endpoint ACL: %w", err)
	}
	return nil
}

func identify(conn net.Conn, namespace string, serviceUID, gid uint32, granted []uint32) Peer {
	return identifyLinux(conn, namespace, serviceUID, gid, granted)
}

func identifyLinux(conn net.Conn, namespace string, serviceUID, gid uint32, granted []uint32) Peer {
	var peer Peer
	if !unixPeerFD(conn, func(fd int) {
		cred, err := unix.GetsockoptUcred(fd, unix.SOL_SOCKET, unix.SO_PEERCRED)
		if err != nil || cred.Uid == ^uint32(0) {
			return
		}
		peer.Subject = namespace + strconv.FormatUint(uint64(cred.Uid), 10)
		peer.Privileged = cred.Uid == 0
		peer.BreakGlass = cred.Uid == 0 || cred.Uid == serviceUID
		peer.Allowed = allowedPeer(cred.Uid, serviceUID, granted, func() bool {
			return cred.Gid == gid || supplementaryGroup(uintptr(fd), gid)
		})
	}) {
		return Peer{}
	}
	return peer
}

func supplementaryGroup(fd uintptr, gid uint32) bool {
	// SO_PEERGROUPS reads the connecting process's kernel credentials
	// captured on connect, including supplementary groups.
	var groups [64]uint32
	size := uint32(len(groups) * 4)
	_, _, errno := unix.Syscall6(unix.SYS_GETSOCKOPT, fd, unix.SOL_SOCKET, unix.SO_PEERGROUPS,
		uintptr(unsafe.Pointer(&groups[0])), uintptr(unsafe.Pointer(&size)), 0)
	if errno == 0 && size <= uint32(len(groups)*4) && size%4 == 0 {
		return slices.Contains(groups[:size/4], gid)
	}
	// Any peer whose groups cannot be verified is denied this grant.
	return false
}
