package identity

import (
	"context"
	"errors"
	"strconv"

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

// GetLanAccess reports "Allow access from other devices" (DEP-003).
func (app *LocalSignIn) GetLanAccess(context.Context) (lan.Status, error) {
	controller := app.controller()
	if controller == nil {
		return lan.Status{Port: 7979, URLs: []string{app.localHTTPURL}}, nil
	}
	return controller.Status(), nil
}

// ReplaceLanAccess switches LAN access. Owner only; enabling needs the
// Owner's confirmed TOTP (IAM-024). The listener is swapped inside the
// transaction so a refused switch is not audited as done; when the commit
// fails after a swap, the swap is reversed.
func (app *LocalSignIn) ReplaceLanAccess(ctx context.Context, enabled bool) (lan.Status, error) {
	controller := app.controller()
	if controller == nil || !controller.Status().Available {
		return lan.Status{}, problem(409, "conflict", "This server's listener is configured by its deployment, so LAN access cannot be changed here.")
	}
	var result lan.Status
	var swapped bool
	err := app.credentials.UserChange(ctx, "system:manage", func(tx *store.Tx, log *AuditSink, actor *ent.User) error {
		if actor.Role != user.RoleOwner {
			return &DeniedError{Detail: "Only an Owner may allow access from other devices."}
		}
		before := controller.Status().Enabled
		if enabled && !before {
			enrolled, err := TotpEnrolled(ctx, tx.Catalog, actor.ID)
			if err != nil {
				return err
			}
			if !enrolled {
				return problem(409, "totp_required", "Set up two-step verification (TOTP) before allowing access from other devices.")
			}
		}
		status, err := controller.SetLAN(enabled)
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
		if err := log.Record(AuditRecord{Action: action, Outcome: auditevent.OutcomeOk, TargetType: "lan_access", TargetID: "local", Diff: diff}); err != nil {
			return err
		}
		return tx.PublishFor(ctx, "system", "resource.changed", map[string]any{
			"type": "resource.changed", "resource": "lan_access", "id": "local", "action": "updated", "version": 0,
		}, &store.Audience{Permission: "system:read"})
	})
	if err != nil {
		if swapped {
			if _, revertErr := controller.SetLAN(!enabled); revertErr != nil {
				err = errors.Join(err, revertErr)
			}
		}
		return lan.Status{}, err
	}
	return result, nil
}
