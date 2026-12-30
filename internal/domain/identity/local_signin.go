package identity

import (
	"context"
	"time"

	"github.com/gpdl49/bonnyread/internal/platform/localpeer"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
)

// LocalSignIn owns pairing and first-Owner operations and device credentials.
type LocalSignIn struct {
	store         *store.Store
	credentials   *Service
	federation    *Federation
	auditTransact AuditTransaction
	metadata      func(context.Context) AuditMeta
	now           func() time.Time
	peer          func(context.Context) localpeer.Peer
	server        func() *ent.Server
	setServer     func(*ent.Server)
	controller    func() LANController
	localHTTPURL  string
	setupEnabled  func() bool
	callContext   func(context.Context) (context.Context, context.CancelFunc)
	localPairing  localPairingState
}

type LocalInputs struct {
	Server       func() *ent.Server
	SetServer    func(*ent.Server)
	Controller   func() LANController
	LocalHTTPURL string
	SetupEnabled func() bool
	Peer         func(context.Context) localpeer.Peer
	CallContext  func(context.Context) (context.Context, context.CancelFunc)
}

func NewLocalSignIn(credentials *Service, federation *Federation, inputs LocalInputs) *LocalSignIn {
	return &LocalSignIn{
		store: credentials.store, credentials: credentials, federation: federation, auditTransact: credentials.auditTransact,
		metadata: credentials.metadata, now: credentials.Now, server: inputs.Server, setServer: inputs.SetServer,
		controller: inputs.Controller, localHTTPURL: inputs.LocalHTTPURL, peer: inputs.Peer, callContext: inputs.CallContext, setupEnabled: inputs.SetupEnabled,
	}
}

type LocalDevice struct{ Name string }

type LocalTOTP struct{ Secret, Code string }

type LocalPairComplete struct {
	PairingID, Username, Password string
	TOTP                          *LocalTOTP
	Device                        LocalDevice
}

type LocalPairResult struct {
	Step, PairingID, DeviceCredential string
	RecoveryCodes                     []string
}

type PairingSecretInput struct{ Cap *[]string }

type PairingClaim struct {
	Code   *string
	Device LocalDevice
	Secret *string
}

type PairingSecret struct {
	Cap       *[]string
	Code      string
	ExpiresAt time.Time
	Secret    string
}

type TOTPEnrolment struct {
	Algorithm  string
	Digits     int
	OtpauthUri string
	Period     int
	Secret     string
}
