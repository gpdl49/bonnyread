package managed

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"time"

	"github.com/gpdl49/bonnyread/internal/domain/acquisition/cardigann/engine"
	"github.com/gpdl49/bonnyread/internal/platform/claim"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/indexer"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/indexersession"
	"github.com/gpdl49/bonnyread/internal/platform/store/schema"
)

const (
	// cardigannCookieTTL is the lifetime of a cookie without a stated expiry
	// (ACQ-118).
	cardigannCookieTTL = 30 * 24 * time.Hour
	// cardigannLoginHold bounds the cross-node login lock (ACQ-120).
	cardigannLoginHold = 60 * time.Second
	// cardigannSessionFresh is how long another node's login is reused
	// without logging in again; it matches the engine's login.test window.
	cardigannSessionFresh = 30 * time.Minute
)

// errCaptchaPending stops logins while a stored captcha waits for the user.
var errCaptchaPending = fmt.Errorf("cardigann: captcha pending: %w", engine.ErrNeedsUser)

// cardigannSession binds one engine client to the indexer's shared
// IndexerSession row (ACQ-118, ACQ-120, ACQ-122).
type cardigannSession struct {
	app         *Service
	indexerID   string
	fingerprint string
	// revision is the login this client's cookies came from.
	revision string
	saved    []schema.SessionCookie
}

// cardigannFingerprint identifies what a session was obtained with: the
// definition body, the site and the settings. Changing any starts afresh.
func cardigannFingerprint(row *ent.Indexer, definitionSHA string) string {
	h := sha256.New()
	h.Write([]byte(definitionSHA + "\x00" + row.BaseURL + "\x00"))
	names := make([]string, 0, len(row.Settings))
	for name := range row.Settings {
		names = append(names, name)
	}
	slices.Sort(names)
	for _, name := range names {
		h.Write([]byte(name + "\x00" + row.Settings[name] + "\x00"))
	}
	return hex.EncodeToString(h.Sum(nil))
}

func (s *cardigannSession) read(ctx context.Context) (*ent.IndexerSession, error) {
	row, err := s.app.store.Catalog.IndexerSession.Query().Where(indexersession.IndexerIDEQ(s.indexerID)).Only(ctx)
	if ent.IsNotFound(err) {
		return nil, nil
	}
	if err != nil || row.Fingerprint != s.fingerprint {
		return nil, err
	}
	return row, nil
}

// load restores the shared session's unexpired cookies into the client.
func (s *cardigannSession) load(ctx context.Context, client *engine.Client) error {
	row, err := s.read(ctx)
	if err != nil || row == nil {
		return err
	}
	s.restore(client, row)
	return nil
}

func (s *cardigannSession) restore(client *engine.Client, row *ent.IndexerSession) {
	s.revision, s.saved = row.Revision, row.Cookies
	if cookies := httpCookies(row.Cookies, time.Now()); len(cookies) > 0 {
		obtained := time.Time{}
		if row.ObtainedAtMs > 0 && row.Captcha == nil {
			obtained = time.UnixMilli(row.ObtainedAtMs)
		}
		client.SetCookies(cookies, obtained)
	}
}

// withClaim uses the same writer transaction as indexer deletion. On
// PostgreSQL Store.Transact locks the first migration-ledger row before
// either transaction reads the indexer. On SQLite it starts an immediate
// writer transaction. The claim itself can only update an existing row.
func (s *cardigannSession) withClaim(ctx context.Context, done func(context.Context) (bool, error), work func(context.Context, claim.Claim) error) error {
	if err := s.app.store.Transact(ctx, func(tx *store.Tx) error {
		exists, err := tx.Catalog.Indexer.Query().Where(indexer.IDEQ(s.indexerID)).Exist(ctx)
		if err != nil {
			return err
		}
		if !exists {
			return ErrIndexerChanged
		}
		_, err = tx.SQL.ExecContext(ctx, store.Bind(tx.IsPostgres(),
			"INSERT INTO indexer_sessions (indexer_id) VALUES (?) ON CONFLICT (indexer_id) DO NOTHING"), s.indexerID)
		return err
	}); err != nil {
		return err
	}
	row := claim.Row{Table: "indexer_sessions", ExistingOnly: true,
		Key: []claim.Column{{Name: "indexer_id", Value: s.indexerID}}}
	return claim.Do(ctx, s.app.store.State.DB, row, cardigannLoginHold, func(ctx context.Context) (bool, error) {
		exists, err := s.app.store.Catalog.IndexerSession.Query().Where(indexersession.IndexerIDEQ(s.indexerID)).Exist(ctx)
		if err != nil {
			return false, err
		}
		if !exists {
			return false, ErrIndexerChanged
		}
		if done != nil {
			return done(ctx)
		}
		return false, nil
	}, work)
}

// gate makes login single-flight across nodes: the claim holder logs in and
// stores the session; waiters reuse it once it appears (ACQ-120). A pending
// captcha stops further logins until the user answers it (ACQ-122).
func (s *cardigannSession) gate(client *engine.Client) func(context.Context, func(context.Context) error) error {
	return func(ctx context.Context, login func(context.Context) error) error {
		return s.withClaim(ctx, func(ctx context.Context) (bool, error) {
			row, err := s.read(ctx)
			if err != nil || row == nil {
				return false, err
			}
			if row.Captcha != nil {
				return false, errCaptchaPending
			}
			fresh := row.ObtainedAtMs > 0 && time.Since(time.UnixMilli(row.ObtainedAtMs)) < cardigannSessionFresh
			if row.Revision != "" && row.Revision != s.revision && fresh {
				s.restore(client, row)
				return true, nil
			}
			return false, nil
		}, func(ctx context.Context, held claim.Claim) error {
			err := login(ctx)
			var captcha *engine.CaptchaError
			switch {
			case errors.As(err, &captcha):
				if storeErr := s.storeCaptcha(ctx, held, client, captcha.Captcha); storeErr != nil {
					return storeErr
				}
				return err
			case err != nil:
				return err
			}
			return s.storeLogin(ctx, held, client, "login")
		})
	}
}

// storeLogin records a successful login, fenced by the claim.
func (s *cardigannSession) storeLogin(ctx context.Context, held claim.Claim, client *engine.Client, how string) error {
	cookies := sessionCookies(client.Cookies(), s.saved, time.Now())
	n, err := s.app.store.Catalog.IndexerSession.Update().
		Where(indexersession.IndexerIDEQ(s.indexerID), indexersession.LockHolderEQ(held.Holder)).
		SetFingerprint(s.fingerprint).SetCookies(cookies).SetObtainedAtMs(client.LoggedAt().UnixMilli()).
		SetObtainedBy(how).SetRevision(held.Holder).ClearCaptcha().SetCaptchaAtMs(0).Save(ctx)
	if err != nil {
		return err
	}
	if n != 1 {
		return ErrIndexerChanged
	}
	s.revision, s.saved = held.Holder, cookies
	return nil
}

func (s *cardigannSession) storeCaptcha(ctx context.Context, held claim.Claim, client *engine.Client, captcha engine.Captcha) error {
	data, err := json.Marshal(captcha)
	if err != nil {
		return err
	}
	cookies := sessionCookies(client.Cookies(), s.saved, time.Now())
	_, err = s.app.store.Catalog.IndexerSession.Update().
		Where(indexersession.IndexerIDEQ(s.indexerID), indexersession.LockHolderEQ(held.Holder)).
		SetFingerprint(s.fingerprint).SetCookies(cookies).SetObtainedAtMs(0).SetRevision(held.Holder).
		SetCaptcha(string(data)).SetCaptchaAtMs(time.Now().UnixMilli()).Save(ctx)
	if err == nil {
		s.revision, s.saved = held.Holder, cookies
	}
	return err
}

// saveCookies writes cookies a site rotated during a request, unless another
// login replaced the session meanwhile.
func (s *cardigannSession) saveCookies(ctx context.Context, client *engine.Client) {
	if s.revision == "" {
		return
	}
	cookies := sessionCookies(client.Cookies(), s.saved, time.Now())
	if slices.EqualFunc(cookies, s.saved, func(a, b schema.SessionCookie) bool { return a.Name == b.Name && a.Value == b.Value }) {
		return
	}
	n, err := s.app.store.Catalog.IndexerSession.Update().
		Where(indexersession.IndexerIDEQ(s.indexerID), indexersession.RevisionEQ(s.revision),
			indexersession.FingerprintEQ(s.fingerprint)).
		SetCookies(cookies).Save(ctx)
	if err == nil && n == 1 {
		s.saved = cookies
	}
}

// sessionCookies converts the jar's cookies for storage. The jar does not
// return expiry, so a new cookie gets the 30-day default from now and an
// unchanged one keeps its stored expiry (ACQ-118).
func sessionCookies(cookies []*http.Cookie, previous []schema.SessionCookie, now time.Time) []schema.SessionCookie {
	out := make([]schema.SessionCookie, 0, len(cookies))
	for _, c := range cookies {
		expires := c.Expires
		if expires.IsZero() {
			expires = now.Add(cardigannCookieTTL)
			for _, p := range previous {
				if p.Name == c.Name && p.Value == c.Value && p.Expires != 0 {
					expires = time.UnixMilli(p.Expires)
				}
			}
		}
		out = append(out, schema.SessionCookie{Name: c.Name, Value: c.Value, Path: c.Path, Domain: c.Domain,
			Expires: expires.UnixMilli(), Secure: c.Secure, HTTPOnly: c.HttpOnly})
	}
	slices.SortFunc(out, func(a, b schema.SessionCookie) int {
		if a.Name < b.Name {
			return -1
		} else if a.Name > b.Name {
			return 1
		}
		return 0
	})
	return out
}

// httpCookies returns the stored cookies that have not expired.
func httpCookies(stored []schema.SessionCookie, now time.Time) []*http.Cookie {
	var out []*http.Cookie
	for _, c := range stored {
		if c.Expires != 0 && !now.Before(time.UnixMilli(c.Expires)) {
			continue
		}
		out = append(out, &http.Cookie{Name: c.Name, Value: c.Value, Path: c.Path, Domain: c.Domain,
			Secure: c.Secure, HttpOnly: c.HTTPOnly})
	}
	return out
}
