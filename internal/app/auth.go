package app

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"os"
	"strings"
	"time"

	"github.com/google/uuid"
	"golang.org/x/crypto/argon2"

	"github.com/gpdl49/bonnyread/internal/httpapi"
	"github.com/gpdl49/bonnyread/internal/store/ent"
	"github.com/gpdl49/bonnyread/internal/store/ent/session"
)

func (app *App) setupOwner(ctx context.Context, name, passwordFile string) error {
	server, err := app.store.Catalog.Server.Query().Only(ctx)
	if err == nil {
		app.server = server
		return nil
	}
	if !ent.IsNotFound(err) {
		return err
	}
	if name == "" || passwordFile == "" {
		return errors.New("initial Owner requires BOOTSTRAP_OWNER_USERNAME and BOOTSTRAP_OWNER_PASSWORD_FILE")
	}
	data, err := os.ReadFile(passwordFile)
	if err != nil {
		return errors.New("could not read initial Owner password file")
	}
	password := strings.TrimSuffix(strings.TrimSuffix(string(data), "\n"), "\r")
	if len(password) < 12 || len(password) > 1024 || len(name) > 128 {
		return errors.New("invalid initial Owner identity or password length")
	}
	salt := make([]byte, 16)
	if _, err := rand.Read(salt); err != nil {
		return err
	}
	id, err := uuid.NewV7()
	if err != nil {
		return err
	}
	app.server, err = app.store.Catalog.Server.Create().SetInstanceID(id.String()).SetOwnerName(name).
		SetOwnerSalt(salt).SetOwnerHash(hashPassword(password, salt)).Save(ctx)
	return err
}

func hashPassword(password string, salt []byte) []byte {
	return argon2.IDKey([]byte(password), salt, 3, 64*1024, 2, 32)
}

func tokenHash(token string) string {
	hash := sha256.Sum256([]byte(token))
	return hex.EncodeToString(hash[:])
}

func (app *App) Login(ctx context.Context, name, password string) (httpapi.LoginSession, error) {
	samePassword := subtle.ConstantTimeCompare(hashPassword(password, app.server.OwnerSalt), app.server.OwnerHash)
	sameName := subtle.ConstantTimeCompare([]byte(name), []byte(app.server.OwnerName))
	if samePassword&sameName != 1 {
		return httpapi.LoginSession{}, problem(401, "invalid_credentials", "Invalid username or password")
	}
	random := make([]byte, 32)
	if _, err := rand.Read(random); err != nil {
		return httpapi.LoginSession{}, err
	}
	token := base64.RawURLEncoding.EncodeToString(random)
	expires := time.Now().UTC().Add(12 * time.Hour)
	if err := app.store.Catalog.Session.Create().SetID(tokenHash(token)).SetExpiresAt(expires).Exec(ctx); err != nil {
		return httpapi.LoginSession{}, err
	}
	return httpapi.LoginSession{Token: token, ExpiresAt: expires}, nil
}

func (app *App) Authenticate(ctx context.Context, token string) (bool, error) {
	if len(token) != 43 {
		return false, nil
	}
	return app.store.Catalog.Session.Query().Where(session.IDEQ(tokenHash(token)), session.ExpiresAtGT(time.Now().UTC())).Exist(ctx)
}

// Logout deletes the session row for one cookie, so a replayed cookie no
// longer authenticates. Other sessions are untouched.
func (app *App) Logout(ctx context.Context, token string) error {
	if len(token) != 43 {
		return nil
	}
	_, err := app.store.Catalog.Session.Delete().Where(session.IDEQ(tokenHash(token))).Exec(ctx)
	return err
}
