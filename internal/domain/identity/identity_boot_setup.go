package app

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/gpdl49/bonnyread/internal/domain/identity"
	"github.com/gpdl49/bonnyread/internal/domain/identity/access"

	"github.com/google/uuid"

	httpapi "github.com/gpdl49/bonnyread/internal/api"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/auditevent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/user"
)

// A pending installation (no Owner yet, set up through the local endpoint or
// the setup URL) has its stable server ID but no legacy password. These sentinel bytes also distinguish it from a sanitised import.
const localBootstrapName = "local-bootstrap"

func pendingLocalServer(server *ent.Server) bool {
	return server.OwnerName == localBootstrapName && len(server.OwnerSalt) == 1 && len(server.OwnerHash) == identity.ArgonKeyLen
}

// setupOwner creates the first Owner from BOOTSTRAP_OWNER_USERNAME and
// BOOTSTRAP_OWNER_PASSWORD_FILE, or, when neither is set, leaves Owner setup
// to the local endpoint (API-096) and the setup URL (API-100). No other path
// creates the first Owner (IAM-002).
func (app *App) setupOwner(ctx context.Context, name, passwordFile string) error {
	// BOOTSTRAP_OWNER_OIDC_GROUP replaces the setup URL (API-101).
	app.setupURLs.enabled = name == "" && passwordFile == "" && !app.federation.OIDCOwnerBootstrap()
	return app.auditTransact(ctx, func(tx *store.Tx, log *identity.AuditSink) error {
		server, err := tx.Catalog.Server.Query().Only(ctx)
		if err != nil && !ent.IsNotFound(err) {
			return err
		}
		hasUsers, err := tx.Catalog.User.Query().Exist(ctx)
		if err != nil {
			return err
		}
		if server != nil {
			app.server = server
			if hasUsers {
				return nil
			}
			if !pendingLocalServer(server) {
				// Upgrade a catalog predating the users table. Its legacy
				// Owner columns are no longer used for sign-in after this.
				phc := identity.EncodePHC(server.OwnerSalt, server.OwnerHash, identity.ArgonMemory, identity.ArgonTime, identity.ArgonThreads)
				_, err := createBootstrapOwner(ctx, tx, log, server.OwnerName, phc)
				return err
			}
		}
		if name == "" && passwordFile == "" {
			if server == nil {
				var unusableVerifier [identity.ArgonKeyLen]byte
				if _, err := rand.Read(unusableVerifier[:]); err != nil {
					return err
				}
				app.server, err = createServer(ctx, tx, localBootstrapName, []byte{0}, unusableVerifier[:])
				return err
			}
			return nil
		}
		if name == "" || passwordFile == "" {
			return errors.New("initial Owner requires BOOTSTRAP_OWNER_USERNAME and BOOTSTRAP_OWNER_PASSWORD_FILE")
		}
		data, err := os.ReadFile(passwordFile)
		if err != nil {
			return errors.New("could not read initial Owner password file")
		}
		password := strings.TrimSuffix(strings.TrimSuffix(string(data), "\n"), "\r")
		if len(name) > 128 {
			return errors.New("invalid initial Owner identity")
		}
		if err := identity.CheckOfflinePasswordPolicy(password); err != nil {
			return fmt.Errorf("initial Owner: %w", err)
		}
		salt := make([]byte, 16)
		if _, err := rand.Read(salt); err != nil {
			return err
		}
		hash := identity.HashPassword(password, salt)
		if server == nil {
			app.server, err = createServer(ctx, tx, name, salt, hash)
			if err != nil {
				return err
			}
		}
		// A catalog can already have users when the server identity is
		// initialized. Preserve its accounts just as the legacy path did.
		if hasUsers {
			return nil
		}
		_, err = createBootstrapOwner(ctx, tx, log, name, identity.EncodePHC(salt, hash, identity.ArgonMemory, identity.ArgonTime, identity.ArgonThreads))
		return err
	})
}

func createServer(ctx context.Context, tx *store.Tx, name string, salt, hash []byte) (*ent.Server, error) {
	id, err := uuid.NewV7()
	if err != nil {
		return nil, err
	}
	return tx.Catalog.Server.Create().SetInstanceID(id.String()).SetOwnerName(name).
		SetOwnerSalt(salt).SetOwnerHash(hash).Save(ctx)
}

func createBootstrapOwner(ctx context.Context, tx *store.Tx, log *identity.AuditSink, name, phc string) (*ent.User, error) {
	id, err := uuid.NewV7()
	if err != nil {
		return nil, err
	}
	owner, err := tx.Catalog.User.Create().SetID(id.String()).SetKind(user.KindHuman).
		SetUsername(name).SetUsernameFolded(identity.FoldUsername(name)).SetRole(user.RoleOwner).SetPasswordHash(phc).Save(ctx)
	if err != nil {
		return nil, err
	}
	if _, err := identity.CreateAssignment(ctx, log, owner, identity.DefaultAssignment(user.RoleOwner), "", false); err != nil {
		return nil, err
	}
	record := identity.UserTarget(owner)
	record.Action, record.Outcome, record.System = "user.created", auditevent.OutcomeOk, "bootstrap"
	record.Diff = map[string]any{"after": map[string]any{"kind": "human", "role": "owner"}}
	return owner, log.Record(record)
}

// Authenticate resolves a session cookie or an API key to its principal
// (F4 steps 1–3). The credential must carry the user's current
// principal_version (IAM-016).
func (app *App) Authenticate(ctx context.Context, kind access.CredentialKind, secret string) (access.Principal, error) {
	switch kind {
	case access.CredentialSession:
		return httpapi.IdentityPrincipalResult(app.credentials.AuthenticateSession(ctx, secret))
	case access.CredentialDevice:
		return app.authenticateDevice(ctx, secret)
	case access.CredentialAPIKey:
		return httpapi.IdentityPrincipalResult(app.credentials.AuthenticateAPIKey(ctx, secret))
	}
	return access.Principal{}, nil
}
