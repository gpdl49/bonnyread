package app

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"time"

	"github.com/gpdl49/bonnyread/internal/domain/identity"

	httpapi "github.com/gpdl49/bonnyread/internal/api"
)

const bootstrapCheckInterval = time.Minute

// setupState is the setup-URL configuration (Config.SetupURLLog).
type setupState struct {
	enabled bool      // no bootstrap owner is configured
	log     bool      // print the URL to out
	out     io.Writer // standard output; tests replace it
	stop    context.CancelFunc
	done    chan struct{}
}

func (app *App) setupURL(secret string) string {
	return app.localHTTPURL + "/setup#t=" + secret
}

// SetupURL creates a fresh bootstrap secret and returns its setup URL, for
// `bonnyread setup-url` over the local endpoint (API-094). It returns 404 once
// an Owner exists or when a bootstrap owner is configured.
func (app *App) SetupURL(ctx context.Context) (string, error) {
	if !app.setupURLs.enabled {
		return "", problem(404, "not_found", "Owner setup is configured by the deployment.")
	}
	secret, err := app.localSignIn.NewBootstrapSecret(ctx)
	if err != nil {
		return "", httpapi.IdentityProblem(err)
	}
	return app.setupURL(secret), nil
}

// printSetupURL creates a secret and prints its URL when BONNYREAD_SETUP_URL_LOG is set.
func (app *App) printSetupURL(ctx context.Context) error {
	secret, err := app.localSignIn.NewBootstrapSecret(ctx)
	if err != nil {
		return err
	}
	if app.setupURLs.log {
		// Losing the printed URL must not stop the core: `bonnyread
		// setup-url` creates another (a Windows service has no stdout).
		if err := writeSetupURLOperatorOutput(app.setupURLs.out, app.setupURL(secret)); err != nil {
			slog.WarnContext(ctx, "No Owner exists, and the setup URL could not be printed; run `bonnyread setup-url` on the server", "error", err)
			return nil
		}
		slog.InfoContext(ctx, "No Owner exists; open the setup URL printed above to create one", "expires_in", identity.BootstrapSecretLifetime.String())
	} else {
		slog.InfoContext(ctx, "No Owner exists; run `bonnyread setup-url` on the server to create one")
	}
	return nil
}

// writeSetupURLOperatorOutput is the API-100 startup output. The URL is a
// credential and goes directly to the operator as one plain line.
func writeSetupURLOperatorOutput(out io.Writer, setupURL string) error {
	_, err := fmt.Fprintln(out, setupURL)
	return err
}

// startSetupURL keeps a bootstrap secret available while no Owner exists. A
// restart cannot recover an earlier secret, so one is created at start; later
// ones replace expired secrets.
func (app *App) startSetupURL(ctx context.Context) error {
	if !app.setupURLs.enabled {
		return nil
	}
	exists, err := app.localSignIn.HasOwner(ctx)
	if err != nil || exists {
		return err
	}
	if err := app.printSetupURL(ctx); err != nil {
		return err
	}
	ctx, app.setupURLs.stop = context.WithCancel(context.WithoutCancel(ctx))
	app.setupURLs.done = make(chan struct{})
	go func() {
		defer close(app.setupURLs.done)
		ticker := time.NewTicker(bootstrapCheckInterval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
			done, err := app.replaceSetupURL(ctx)
			if err != nil && ctx.Err() == nil {
				slog.WarnContext(ctx, "Could not refresh the Owner setup URL", "error", err)
			}
			if done {
				return
			}
		}
	}()
	return nil
}

func (app *App) stopSetupURL() {
	if app.setupURLs.stop != nil {
		app.setupURLs.stop()
		<-app.setupURLs.done
		app.setupURLs.stop = nil
	}
}

// replaceSetupURL prints a new URL when no live bootstrap secret remains. It
// reports done once an Owner exists.
func (app *App) replaceSetupURL(ctx context.Context) (bool, error) {
	exists, err := app.localSignIn.HasOwner(ctx)
	if err != nil || exists {
		return exists, err
	}
	live, err := app.localSignIn.HasLiveBootstrapSecret(ctx)
	if err != nil || live {
		return false, err
	}
	return false, app.printSetupURL(ctx)
}

func (app *App) setupOwner(ctx context.Context, name, passwordFile string) error {
	// BONNYREAD_BOOTSTRAP_OWNER_OIDC_GROUP replaces the setup URL (API-101).
	app.setupURLs.enabled = name == "" && passwordFile == "" && !app.federation.OIDCOwnerBootstrap()
	return app.localSignIn.SetupOwner(ctx, name, passwordFile)
}
