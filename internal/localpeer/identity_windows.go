package localpeer

import (
	"errors"
	"fmt"
	"runtime"
	"strings"
	"unsafe"

	"github.com/google/uuid"
	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

var impersonateNamedPipeClient = windows.NewLazySystemDLL("advapi32.dll").NewProc("ImpersonateNamedPipeClient")

type pipeIdentity struct {
	namespace string
	service   *windows.SID
	admins    *windows.SID
	granted   []*windows.SID
}

func windowsNamespace() (string, error) {
	key, err := registry.OpenKey(registry.LOCAL_MACHINE, `SOFTWARE\Microsoft\Cryptography`, registry.QUERY_VALUE|registry.WOW64_64KEY)
	if err != nil {
		return "", fmt.Errorf("open Windows machine identity: %w", err)
	}
	defer key.Close()
	value, valueType, err := key.GetStringValue("MachineGuid")
	if err != nil {
		return "", fmt.Errorf("read Windows machine identity: %w", err)
	}
	id, err := uuid.Parse(value)
	if err != nil || id == uuid.Nil || valueType != registry.SZ || !strings.EqualFold(value, id.String()) {
		return "", errors.New("invalid Windows machine identity")
	}
	return "windows:machine:" + id.String() + ":", nil
}

func newPipeIdentity(namespace string, principals []string) (pipeIdentity, error) {
	service, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return pipeIdentity{}, fmt.Errorf("read local pairing service SID: %w", err)
	}
	admins, err := windows.CreateWellKnownSid(windows.WinBuiltinAdministratorsSid)
	if err != nil {
		return pipeIdentity{}, err
	}
	identity := pipeIdentity{namespace: namespace, service: service.User.Sid, admins: admins}
	for _, principal := range principals {
		sid, err := pairingUserSID(principal)
		if err != nil {
			return pipeIdentity{}, fmt.Errorf("resolve local pairing user %q: %w", principal, err)
		}
		if !sid.Equals(identity.service) && !identity.hasGrant(sid) {
			identity.granted = append(identity.granted, sid)
		}
	}
	return identity, nil
}

func pairingUserSID(principal string) (*windows.SID, error) {
	// Accept the SID that the installer will supply or resolve a Windows
	// account name once, before creating the endpoint.
	var sid *windows.SID
	var accountType uint32
	var err error
	if strings.HasPrefix(strings.ToUpper(principal), "S-") {
		sid, err = windows.StringToSid(principal)
		if err == nil {
			_, _, accountType, err = sid.LookupAccount("")
		}
	} else {
		sid, _, accountType, err = windows.LookupSID("", principal)
	}
	if err != nil {
		return nil, err
	}
	if accountType != windows.SidTypeUser || sid.IsWellKnown(windows.WinAnonymousSid) {
		return nil, errors.New("grant must name an individual Windows user")
	}
	return sid, nil
}

func (i pipeIdentity) hasGrant(sid *windows.SID) bool {
	for _, granted := range i.granted {
		if granted.Equals(sid) {
			return true
		}
	}
	return false
}

func (i pipeIdentity) peer(handle windows.Handle) Peer {
	// Keep impersonation on a disposable OS thread. If reverting fails,
	// the goroutine exits while locked, and Go terminates that OS thread.
	result := make(chan Peer, 1)
	go func() {
		runtime.LockOSThread()
		ok, _, _ := impersonateNamedPipeClient.Call(uintptr(handle))
		if ok == 0 {
			runtime.UnlockOSThread()
			result <- Peer{}
			return
		}
		peer := i.threadPeer()
		if err := windows.RevertToSelf(); err != nil {
			result <- Peer{}
			return
		}
		runtime.UnlockOSThread()
		result <- peer
	}()
	return <-result
}

func (i pipeIdentity) threadPeer() Peer {
	var token windows.Token
	if err := windows.OpenThreadToken(windows.CurrentThread(), windows.TOKEN_QUERY, true, &token); err != nil {
		return Peer{}
	}
	defer token.Close()

	var level, size uint32
	err := windows.GetTokenInformation(token, windows.TokenImpersonationLevel, (*byte)(unsafe.Pointer(&level)), 4, &size)
	if err != nil || size != 4 || level < windows.SecurityIdentification || level > windows.SecurityDelegation {
		return Peer{}
	}
	user, err := token.GetTokenUser()
	if err != nil || user.User.Sid == nil || !user.User.Sid.IsValid() || user.User.Sid.IsWellKnown(windows.WinAnonymousSid) {
		return Peer{}
	}

	sid := user.User.Sid
	// Enabled membership uses the effective token, so a UAC-filtered
	// Administrators SID does not grant access.
	member, err := token.IsMember(i.admins)
	elevated := err == nil && member && token.IsElevated()
	system := sid.IsWellKnown(windows.WinLocalSystemSid)
	return Peer{
		Subject:    i.namespace + sid.String(),
		Privileged: system,
		Allowed:    sid.Equals(i.service) || i.hasGrant(sid) || elevated,
		BreakGlass: sid.Equals(i.service) || system || elevated,
	}
}
