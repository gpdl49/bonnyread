package identity

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
)

// RecoverSanitisedOwner re-enters one existing Owner credential from the
// local bootstrap file. The empty legacy byte fields mark a sanitised catalog.
func RecoverSanitisedOwner(ctx context.Context, db *store.Store, name, passwordFile string, foldUsername func(string) string, validate func(string) error, derive func(string, []byte) (hash []byte, phc string)) error {
	server, err := db.Catalog.Server.Query().Only(ctx)
	if err != nil {
		if ent.IsNotFound(err) {
			return nil
		}
		return err
	}
	if len(server.OwnerHash) != 0 || len(server.OwnerSalt) != 0 {
		return nil
	}
	if name == "" || passwordFile == "" {
		return errors.New("sanitised import requires the username of an enabled Owner and BONNYREAD_BOOTSTRAP_OWNER_PASSWORD_FILE")
	}
	data, err := os.ReadFile(passwordFile)
	if err != nil {
		return errors.New("could not read the Owner password file for the sanitised import")
	}
	password := strings.TrimRight(string(data), "\r\n")
	if err := validate(password); err != nil {
		return fmt.Errorf("sanitised import: %w", err)
	}
	var salt [16]byte
	if _, err := rand.Read(salt[:]); err != nil {
		return err
	}
	hash, phc := derive(password, salt[:])
	return db.Transact(ctx, func(tx *store.Tx) error {
		var owner string
		err := tx.SQL.QueryRowContext(ctx, store.Bind(tx.IsPostgres(), `SELECT u.id FROM users u JOIN role_assignments r ON r.user_id=u.id
			WHERE u.username_folded=? AND u.kind='human' AND NOT u.disabled AND r.role='owner'`), foldUsername(name)).Scan(&owner)
		if err != nil {
			return fmt.Errorf("sanitised import requires the username of an enabled Owner: %w", err)
		}
		if _, err := tx.SQL.ExecContext(ctx, store.Bind(tx.IsPostgres(), "UPDATE users SET password_hash=?, principal_version=principal_version+1 WHERE id=?"), phc, owner); err != nil {
			return err
		}
		_, err = tx.SQL.ExecContext(ctx, store.Bind(tx.IsPostgres(), "UPDATE servers SET owner_salt=?, owner_hash=? WHERE id=?"), salt[:], hash, server.ID)
		return err
	})
}
