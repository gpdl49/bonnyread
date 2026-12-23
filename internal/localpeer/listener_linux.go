package localpeer

import (
	"crypto/rand"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"os"
	"os/user"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"unsafe"

	"golang.org/x/sys/unix"
)

func listen(path, group string, principals []string) (net.Listener, func(net.Conn) Peer, error) {
	accountGroup, err := user.LookupGroup(group)
	if err != nil {
		return nil, nil, fmt.Errorf("resolve local pairing group: %w", err)
	}
	gid, err := strconv.ParseUint(accountGroup.Gid, 10, 32)
	if err != nil {
		return nil, nil, err
	}
	granted, err := grantedUIDs(principals)
	if err != nil {
		return nil, nil, err
	}
	serviceUID := uint32(os.Geteuid())
	path, err = filepath.Abs(path)
	if err != nil {
		return nil, nil, err
	}
	dir := filepath.Dir(path)
	if err := secureSocketDirectory(dir, serviceUID, int(gid), granted); err != nil {
		return nil, nil, err
	}

	namespace, err := localNamespace(dir)
	if err != nil {
		return nil, nil, err
	}

	// ListenUnix fails on an existing file. In particular, do not remove an
	// endpoint belonging to another running service.
	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		return nil, nil, fmt.Errorf("listen on local endpoint: %w", err)
	}
	if err := configureSocketAccess(path, int(gid), granted); err != nil {
		_ = listener.Close()
		return nil, nil, err
	}
	return listener, func(conn net.Conn) Peer {
		return identifyLinux(conn, namespace, serviceUID, uint32(gid), granted)
	}, nil
}

// Prefer a machine identity. Minimal installations without one use a
// persistent public namespace beside the socket, outside database backups.
// Neither value is an authorization secret.
func localNamespace(dir string) (string, error) {
	if data, err := os.ReadFile("/etc/machine-id"); err == nil {
		if machine, err := hex.DecodeString(strings.TrimSpace(string(data))); err == nil && len(machine) == 16 {
			return "linux:machine:" + hex.EncodeToString(machine) + ":", nil
		}
	}
	path := filepath.Join(dir, "pairing-namespace")
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		var id [16]byte
		if _, err := rand.Read(id[:]); err != nil {
			return "", err
		}
		file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
		if err != nil {
			return "", err
		}
		data = []byte(hex.EncodeToString(id[:]))
		_, err = file.Write(data)
		if err := errors.Join(err, file.Close()); err != nil {
			return "", err
		}
	} else if err != nil {
		return "", err
	}
	id, err := hex.DecodeString(string(data))
	if err != nil || len(id) != 16 {
		return "", errors.New("invalid public local pairing namespace")
	}
	return "linux:installation:" + hex.EncodeToString(id) + ":", nil
}

func grantedUIDs(principals []string) ([]uint32, error) {
	var ids []uint32
	for _, name := range principals {
		account, err := user.Lookup(name)
		if err != nil {
			return nil, fmt.Errorf("resolve granted local pairing user %q: %w", name, err)
		}
		id, err := strconv.ParseUint(account.Uid, 10, 32)
		if err != nil {
			return nil, err
		}
		if id != 0 && id != uint64(os.Geteuid()) {
			ids = append(ids, uint32(id))
		}
	}
	slices.Sort(ids)
	return slices.Compact(ids), nil
}

func secureSocketDirectory(dir string, serviceUID uint32, gid int, granted []uint32) error {
	// A local user must not be able to replace a path component between the
	// ownership check, bind and chmod. Allow root-owned sticky ancestors
	// such as /tmp, but require a service-owned private endpoint directory.
	for ancestor := filepath.Dir(dir); ; ancestor = filepath.Dir(ancestor) {
		info, err := os.Lstat(ancestor)
		if err != nil {
			return err
		}
		if !info.IsDir() {
			return fmt.Errorf("local endpoint ancestor %s is not a directory", ancestor)
		}
		stat := info.Sys().(*syscall.Stat_t)
		if (stat.Uid != 0 && stat.Uid != serviceUID) ||
			(info.Mode().Perm()&0022 != 0 && !(stat.Uid == 0 && info.Mode()&os.ModeSticky != 0)) {
			return fmt.Errorf("local endpoint ancestor %s is writable by other users", ancestor)
		}
		if ancestor == filepath.Dir(ancestor) {
			break
		}
	}
	created := os.Mkdir(dir, 0700)
	if created != nil && !errors.Is(created, os.ErrExist) {
		return created
	}
	info, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	if !info.IsDir() || info.Mode().Perm()&0022 != 0 || info.Sys().(*syscall.Stat_t).Uid != serviceUID {
		return errors.New("local endpoint directory must be service-owned and writable only by the service")
	}
	if err := os.Chown(dir, -1, gid); err != nil {
		return err
	}
	if err := os.Chmod(dir, 0750); err != nil {
		return err
	}
	return grantAccess(dir, granted, 7, 5)
}

func configureSocketAccess(path string, gid int, granted []uint32) error {
	if err := os.Chown(path, -1, gid); err != nil {
		return err
	}
	if err := os.Chmod(path, 0660); err != nil {
		return err
	}
	return grantAccess(path, granted, 6, 6)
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

func identifyLinux(conn net.Conn, namespace string, serviceUID, gid uint32, granted []uint32) Peer {
	socket, ok := conn.(*net.UnixConn)
	if !ok {
		return Peer{}
	}
	raw, err := socket.SyscallConn()
	if err != nil {
		return Peer{}
	}
	var peer Peer
	if err := raw.Control(func(fd uintptr) {
		cred, err := unix.GetsockoptUcred(int(fd), unix.SOL_SOCKET, unix.SO_PEERCRED)
		if err != nil || cred.Uid == ^uint32(0) {
			return
		}
		peer.Subject = namespace + strconv.FormatUint(uint64(cred.Uid), 10)
		peer.Privileged = cred.Uid == 0
		peer.Allowed = peer.Privileged || cred.Uid == serviceUID || cred.Gid == gid ||
			slices.Contains(granted, cred.Uid) || supplementaryGroup(fd, gid)
	}); err != nil {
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
