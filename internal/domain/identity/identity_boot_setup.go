package identity

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/google/uuid"

	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/auditevent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/user"
)

// A pending installation (no Owner yet, set up through the local endpoint or
// the setup URL) has its stable server ID but no legacy password. These sentinel bytes also distinguish it from a sanitised import.
const localBootstrapName = "local-bootstrap"

func pendingLocalServer(server *ent.Server) bool {
	return server.OwnerName == localBootstrapName && len(server.OwnerSalt) == 1 && len(server.OwnerHash) == ArgonKeyLen
}

// setupOwner creates the first Owner from BONNYREAD_BOOTSTRAP_OWNER_USERNAME and
// BONNYREAD_BOOTSTRAP_OWNER_PASSWORD_FILE, or, when neither is set, leaves Owner setup
// to the local endpoint (API-096) and the setup URL (API-100). No other path
// creates the first Owner (IAM-002).
func (app *LocalSignIn) SetupOwner(ctx context.Context, name, passwordFile string) error {
	return app.auditTransact(ctx, func(tx *store.Tx, log *AuditSink) error {
		server, err := tx.Catalog.Server.Query().Only(ctx)
		if err != nil && !ent.IsNotFound(err) {
			return err
		}
		hasUsers, err := tx.Catalog.User.Query().Exist(ctx)
		if err != nil {
			return err
		}
		if server != nil {
			app.setServer(server)
			if hasUsers {
				return nil
			}
			if !pendingLocalServer(server) {
				// Upgrade a catalog predating the users table. Its legacy
				// Owner columns are no longer used for sign-in after this.
				phc := EncodePHC(server.OwnerSalt, server.OwnerHash, ArgonMemory, ArgonTime, ArgonThreads)
				_, err := createBootstrapOwner(ctx, tx, log, server.OwnerName, phc)
				return err
			}
		}
		if name == "" && passwordFile == "" {
			if server == nil {
				var unusableVerifier [ArgonKeyLen]byte
				if _, err := rand.Read(unusableVerifier[:]); err != nil {
					return err
				}
				server, err := createServer(ctx, tx, localBootstrapName, []byte{0}, unusableVerifier[:])
				app.setServer(server)
				return err
			}
			return nil
		}
		if name == "" || passwordFile == "" {
			return errors.New("initial Owner requires BONNYREAD_BOOTSTRAP_OWNER_USERNAME and BONNYREAD_BOOTSTRAP_OWNER_PASSWORD_FILE")
		}
		data, err := os.ReadFile(passwordFile)
		if err != nil {
			return errors.New("could not read initial Owner password file")
		}
		password := strings.TrimSuffix(strings.TrimSuffix(string(data), "\n"), "\r")
		if len(name) > 128 {
			return errors.New("invalid initial Owner identity")
		}
		if err := CheckOfflinePasswordPolicy(password); err != nil {
			return fmt.Errorf("initial Owner: %w", err)
		}
		salt := make([]byte, 16)
		if _, err := rand.Read(salt); err != nil {
			return err
		}
		hash, phc := app.credentials.passwordHash.hash(password, salt)
		if server == nil {
			server, err := createServer(ctx, tx, name, salt, hash)
			app.setServer(server)
			if err != nil {
				return err
			}
		}
		// A catalog can already have users when the server identity is
		// initialized. Preserve its accounts just as the legacy path did.
		if hasUsers {
			return nil
		}
		_, err = createBootstrapOwner(ctx, tx, log, name, phc)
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

func createBootstrapOwner(ctx context.Context, tx *store.Tx, log *AuditSink, name, phc string) (*ent.User, error) {
	id, err := uuid.NewV7()
	if err != nil {
		return nil, err
	}
	owner, err := tx.Catalog.User.Create().SetID(id.String()).SetKind(user.KindHuman).
		SetUsername(name).SetUsernameFolded(FoldUsername(name)).SetRole(user.RoleOwner).SetPasswordHash(phc).Save(ctx)
	if err != nil {
		return nil, err
	}
	if _, err := CreateAssignment(ctx, log, owner, DefaultAssignment(user.RoleOwner), "", false); err != nil {
		return nil, err
	}
	record := UserTarget(owner)
	record.Action, record.Outcome, record.System = "user.created", auditevent.OutcomeOk, "bootstrap"
	record.Diff = map[string]any{"after": map[string]any{"kind": "human", "role": "owner"}}
	return owner, log.Record(record)
}
