package managed

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/gpdl49/bonnyread/internal/domain/acquisition"
	"github.com/gpdl49/bonnyread/internal/domain/acquisition/cardigann/engine"
	"github.com/gpdl49/bonnyread/internal/platform/claim"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/indexer"
)

// cardigannClient opens the Cardigann driver of a stored indexer.
func (app *Service) cardigannClient(ctx context.Context, id string) (*ent.Indexer, *cardigannIndexer, error) {
	row, err := ReadIndexer(ctx, app.store.Catalog, id)
	if err != nil {
		return nil, nil, err
	}
	if row.Driver != indexer.DriverCardigann {
		return nil, nil, problem(404, "not_found", "No captcha is pending for this indexer.")
	}
	driver, err := app.OutboundIndexer(ctx, row, "interactive")
	if err != nil {
		return nil, nil, err
	}
	return row, driver.(*cardigannIndexer), nil
}

// testCardigannLogin logs in for TestIndexer and records the outcome on the
// interactive facet, so a captcha becomes visible to the user (ACQ-122).
func (app *Service) testCardigannLogin(ctx context.Context, row *ent.Indexer) error {
	driver, err := app.OutboundIndexer(ctx, row, "interactive")
	if err != nil {
		return err
	}
	defer driver.CloseIdleConnections()
	c := driver.(*cardigannIndexer)
	loginErr := app.IndexerRequest(ctx, row, "interactive", func() error {
		err := c.client.EnsureLogin(ctx)
		c.save(ctx)
		return cardigannError(err)
	})
	if err := app.store.Transact(ctx, func(tx *store.Tx) error {
		if row.Edges.State == nil {
			return nil
		}
		return app.RecordIndexerOutcome(ctx, tx, row.Edges.State.ID, "interactive", loginErr)
	}); err != nil {
		return err
	}
	return cardigannLoginProblem(loginErr)
}

func cardigannLoginProblem(err error) error {
	var captcha *engine.CaptchaError
	var needsUser *acquisition.ErrNeedsUser
	var upstream *acquisition.RequestError
	switch {
	case err == nil:
		return nil
	case errors.As(err, &captcha) || (errors.As(err, &needsUser) && needsUser.ChallengeID != ""):
		return problem(409, "captcha_required", "The site asks for a captcha. Answer it to finish logging in.")
	case errors.As(err, &upstream) && upstream.Class == "needs_user":
		return problem(422, "session_needs_user", "The site needs a new cookie or captcha answer.")
	case errors.As(err, &upstream) && upstream.Class == "auth":
		return problem(422, "upstream_auth_failed", "The indexer rejected its credentials.")
	case errors.As(err, &upstream) && (upstream.Class == "rate_limited" || upstream.Class == "budget_denied" || upstream.Class == "spacing"):
		return &IndexerTestLimited{RetryAt: upstream.RetryAt}
	case errors.As(err, &upstream) && upstream.Class == "definition":
		return problem(422, "definition_error", "The indexer's definition cannot log in to this site.")
	default:
		return problem(503, "provider_unavailable", "Could not log in to the indexer.")
	}
}

func (app *Service) pendingCaptcha(ctx context.Context, c *cardigannIndexer) (*ent.IndexerSession, engine.Captcha, error) {
	var challenge engine.Captcha
	row, err := c.session.read(ctx)
	if err != nil {
		return nil, challenge, err
	}
	if row == nil || row.Captcha == nil {
		return nil, challenge, problem(404, "not_found", "No captcha is pending for this indexer.")
	}
	if err := json.Unmarshal([]byte(*row.Captcha), &challenge); err != nil {
		return nil, challenge, problem(404, "not_found", "No captcha is pending for this indexer.")
	}
	return row, challenge, nil
}

func (app *Service) GetIndexerCaptcha(ctx context.Context, id string) (Captcha, error) {
	_, c, err := app.cardigannClient(ctx, id)
	if err != nil {
		return Captcha{}, err
	}
	defer c.CloseIdleConnections()
	row, challenge, err := app.pendingCaptcha(ctx, c)
	if err != nil {
		return Captcha{}, err
	}
	return Captcha{Image: challenge.Image, ContentType: challenge.ContentType,
		CreatedAt: time.UnixMilli(row.CaptchaAtMs).UTC()}, nil
}

// SolveIndexerCaptcha resumes the stored login with the user's answer under
// the session claim. A rejected answer fetches a fresh captcha.
func (app *Service) SolveIndexerCaptcha(ctx context.Context, id, answer string) (*ent.Indexer, error) {
	ctx, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	row, c, err := app.cardigannClient(ctx, id)
	if err != nil {
		return nil, err
	}
	defer c.CloseIdleConnections()
	if _, _, err := app.pendingCaptcha(ctx, c); err != nil {
		return nil, err
	}
	session := c.session
	var outcome error
	err = claim.Do(ctx, app.store.State.DB, session.claimRow(), cardigannLoginHold, nil, func(ctx context.Context, held claim.Claim) error {
		stored, challenge, err := app.pendingCaptcha(ctx, c)
		if err != nil {
			return err
		}
		session.restore(c.client, stored)
		outcome = c.client.ResumeLogin(ctx, challenge, answer)
		if outcome == nil {
			return session.storeLogin(ctx, held, c.client, "login")
		}
		// The challenge is spent: ask the site for a new one.
		var fresh *engine.CaptchaError
		if errors.Is(outcome, engine.ErrAuthFailed) {
			c.client.SetCookies(nil, time.Time{})
			if retry := c.client.EnsureLoginUngated(ctx); errors.As(retry, &fresh) {
				return session.storeCaptcha(ctx, held, c.client, fresh.Captcha)
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if outcome != nil {
		if errors.Is(outcome, engine.ErrAuthFailed) {
			return nil, problem(422, "captcha_rejected", "The site rejected the answer. Try the new captcha.")
		}
		return nil, cardigannLoginProblem(cardigannError(outcome))
	}
	if err := app.clearNeedsUser(ctx, row); err != nil {
		return nil, err
	}
	return app.GetIndexer(ctx, id)
}

// clearNeedsUser marks the indexer's needs_user facets healthy again.
func (app *Service) clearNeedsUser(ctx context.Context, row *ent.Indexer) error {
	if row.Edges.State == nil {
		return nil
	}
	return app.store.Transact(ctx, func(tx *store.Tx) error {
		state, err := tx.Catalog.IndexerState.Get(ctx, row.Edges.State.ID)
		if err != nil {
			return err
		}
		for facet, value := range state.Facets {
			if value.State == "needs_user" {
				if err := app.RecordIndexerOutcome(ctx, tx, state.ID, facet, nil); err != nil {
					return err
				}
			}
		}
		return nil
	})
}

type Captcha struct {
	Image       []byte
	ContentType string
	CreatedAt   time.Time
}
