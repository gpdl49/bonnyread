package app

import (
	"context"
	"errors"
	"strconv"

	httpapi "github.com/gpdl49/bonnyread/internal/api"

	"github.com/gpdl49/bonnyread/internal/domain/identity"

	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/platform/lan"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/auditevent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/user"
)

// LANController is the main listener (internal/platform/lan.Manager).
type LANController interface {
	Status() lan.Status
	SetLAN(enabled bool) (lan.Status, error)
}

// AttachLAN connects the main listener before the server starts serving.
func (app *App) AttachLAN(controller LANController) { app.lan = controller }

// serverLoopbackOnly applies IAM-024: the configured listener is loopback
// only and "Allow access from other devices" is off.
func (app *App) serverLoopbackOnly() bool {
	return app.loopbackOnly && (app.lan == nil || !app.lan.Status().Enabled)
}

// reachableURLs are the server's URLs, loopback first, and the certificate
// fingerprint while TLS mode is self-signed (API-089, API-099).
func (app *App) reachableURLs() ([]string, string) {
	if app.lan == nil {
		return []string{app.localHTTPURL}, ""
	}
	status := app.lan.Status()
	return status.URLs, status.Fingerprint
}

func lanAccessBody(status lan.Status) gen.LanAccess {
	body := gen.LanAccess{Available: status.Available, Enabled: status.Enabled, Port: status.Port,
		Urls: append([]string{}, status.URLs...), Advertising: status.Advertising, FirewallRuleName: lan.FirewallRuleName}
	if status.Fingerprint != "" {
		body.CertFingerprint = &status.Fingerprint
	}
	if status.AdvertiseError != "" {
		body.AdvertiseError = &status.AdvertiseError
	}
	return body
}

// GetLanAccess reports "Allow access from other devices" (DEP-003).
func (app *App) GetLanAccess(context.Context) (gen.LanAccess, error) {
	if app.lan == nil {
		return gen.LanAccess{Port: 7979, Urls: []string{app.localHTTPURL}, FirewallRuleName: lan.FirewallRuleName}, nil
	}
	return lanAccessBody(app.lan.Status()), nil
}

// ReplaceLanAccess switches LAN access. Owner only; enabling needs the
// Owner's confirmed TOTP (IAM-024). The listener is swapped inside the
// transaction so a refused switch is not audited as done; when the commit
// fails after a swap, the swap is reversed.
func (app *App) ReplaceLanAccess(ctx context.Context, input gen.LanAccessInput) (gen.LanAccess, error) {
	if app.lan == nil || !app.lan.Status().Available {
		return gen.LanAccess{}, problem(409, "conflict", "This server's listener is configured by its deployment, so LAN access cannot be changed here.")
	}
	var result lan.Status
	var swapped bool
	err := app.credentials.UserChange(ctx, "system:manage", func(tx *store.Tx, log *identity.AuditSink, actor *ent.User) error {
		if actor.Role != user.RoleOwner {
			return &identity.DeniedError{Detail: "Only an Owner may allow access from other devices."}
		}
		before := app.lan.Status().Enabled
		if input.Enabled && !before {
			enrolled, err := identity.TotpEnrolled(ctx, tx.Catalog, actor.ID)
			if err != nil {
				return err
			}
			if !enrolled {
				return problem(409, "totp_required", "Set up two-step verification (TOTP) before allowing access from other devices.")
			}
		}
		status, err := app.lan.SetLAN(input.Enabled)
		if errors.Is(err, lan.ErrBind) {
			return problem(409, "conflict", "Port "+strconv.Itoa(status.Port)+" could not be opened on all interfaces. Another program may be using it.")
		}
		if err != nil {
			return err
		}
		result, swapped = status, before != status.Enabled
		if !swapped {
			return nil
		}
		action := "lan_access.disabled"
		if status.Enabled {
			action = "lan_access.enabled"
		}
		diff := map[string]any{"before": map[string]any{"enabled": before}, "after": map[string]any{"enabled": status.Enabled}}
		if status.Fingerprint != "" {
			diff["certFingerprint"] = status.Fingerprint
		}
		if err := log.Record(identity.AuditRecord{Action: action, Outcome: auditevent.OutcomeOk, TargetType: "lan_access", TargetID: "local", Diff: diff}); err != nil {
			return err
		}
		return tx.PublishFor(ctx, "system", "resource.changed", map[string]any{
			"type": "resource.changed", "resource": "lan_access", "id": "local", "action": "updated", "version": 0,
		}, &store.Audience{Permission: "system:read"})
	})
	if err != nil {
		if swapped {
			if _, revertErr := app.lan.SetLAN(!input.Enabled); revertErr != nil {
				err = errors.Join(err, revertErr)
			}
		}
		return gen.LanAccess{}, httpapi.IdentityProblem(err)
	}
	return lanAccessBody(result), nil
}

// LANToggleable reports whether the deployment leaves the listener to the
// "Allow access from other devices" switch: a loopback listener and public
// origin, no trusted proxy (as for IAM-024) and no explicit TLS mode.
func (app *App) LANToggleable(tlsMode string) bool {
	return app.loopbackOnly && (tlsMode == "" || tlsMode == lan.TLSOff)
}

// ServerID is the instance ID served as `/meta.serverId`.
func (app *App) ServerID() string { return app.server.InstanceID }
