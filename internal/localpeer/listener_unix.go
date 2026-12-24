//go:build linux || darwin

package localpeer

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"os"
	"os/user"
	"path/filepath"
	"slices"
	"strconv"
	"syscall"
)

// Supported reports whether this platform has a kernel peer credential
// implementation for the local endpoint.
const Supported = true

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
	if len(granted) > 0 && !supportsPrincipalGrants {
		return nil, nil, errPrincipalGrants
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
		return identify(conn, namespace, serviceUID, uint32(gid), granted)
	}, nil
}

// Prefer a machine identity. Minimal installations without one use a
// persistent public namespace beside the socket, outside database backups.
// Neither value is an authorization secret.
func localNamespace(dir string) (string, error) {
	if machine := machineNamespace(); machine != "" {
		return machine, nil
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
	return platform + ":installation:" + hex.EncodeToString(id) + ":", nil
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

// allowedPeer applies API-093 to kernel-reported credentials. The caller
// supplies inGroup so that each platform reports group membership from the
// credentials captured by its kernel when the peer connected.
func allowedPeer(uid, serviceUID uint32, granted []uint32, inGroup func() bool) bool {
	return uid == 0 || uid == serviceUID || slices.Contains(granted, uid) || inGroup()
}

func unixPeerFD(conn net.Conn, read func(fd int)) bool {
	socket, ok := conn.(*net.UnixConn)
	if !ok {
		return false
	}
	raw, err := socket.SyscallConn()
	if err != nil {
		return false
	}
	return raw.Control(func(fd uintptr) { read(int(fd)) }) == nil
}
