package request

import (
	"context"
	"fmt"

	"github.com/oapi-codegen/nullable"

	"github.com/gpdl49/bonnyread/internal/domain/identity"
	"github.com/gpdl49/bonnyread/internal/domain/identity/access"
	request "github.com/gpdl49/bonnyread/internal/domain/request/model"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/auditevent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/requestquota"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/user"
)

func (t QuotaTarget) query(c *ent.Client) *ent.RequestQuotaQuery {
	subject := requestquota.DefaultSubjectEQ(t.Subject)
	if t.ForUser {
		subject = requestquota.UserIDEQ(t.Subject)
	}
	return c.RequestQuota.Query().Where(requestquota.MediaKindEQ(requestquota.MediaKind(t.Kind)), subject)
}

func (t QuotaTarget) user(ctx context.Context, c *ent.Client) (*ent.User, error) {
	if !t.ForUser {
		return nil, nil
	}
	u, err := c.User.Get(ctx, t.Subject)
	if ent.IsNotFound(err) {
		return nil, problem(404, "not_found", "User not found.")
	}
	return u, err
}

func (app *Service) ReadRequestQuotaSetting(ctx context.Context, p access.Principal, target QuotaTarget) (ConfiguredRequestQuota, error) {
	t := target
	var body ConfiguredRequestQuota
	err := app.store.Transact(ctx, func(tx *store.Tx) error {
		if err := authorizeQuotaSetting(p, "user:read", t); err != nil {
			return err
		}
		if _, err := t.user(ctx, tx.Catalog); err != nil {
			return err
		}
		row, err := t.query(tx.Catalog).Only(ctx)
		if err != nil && !ent.IsNotFound(err) {
			return err
		}
		body = quotaSettingBody(row)
		return nil
	})
	return body, err
}

// WriteRequestQuotaSetting replaces the configuration, or restores inheritance
// when setting is nil. The shared store writer lock covers validation, mutation
// and audit, including when two administrators edit different role defaults.
func (app *Service) WriteRequestQuotaSetting(ctx context.Context, p access.Principal, target QuotaTarget, setting *RequestQuotaSetting) (ConfiguredRequestQuota, error) {
	t := target
	var body ConfiguredRequestQuota
	const permission = "user:update"
	err := app.userChange(ctx, permission, func(tx *store.Tx, log *identity.AuditSink, actor *ent.User) error {
		if err := authorizeQuotaSetting(p, permission, t); err != nil {
			return err
		}
		c := tx.Catalog
		target, err := t.user(ctx, c)
		if err != nil {
			return err
		}
		if target != nil {
			if err := identity.CheckActsOn(actor, target); err != nil {
				return err
			}
		} else if t.Subject == string(user.RoleOwner) && actor.Role != user.RoleOwner {
			return &identity.DeniedError{Detail: "Only an Owner may change the Owner role's quota."}
		}
		before, err := t.query(c).Only(ctx)
		if err != nil && !ent.IsNotFound(err) {
			return err
		}
		var q *request.Quota
		if setting != nil {
			limit, limitErr := setting.Limit.Get()
			q = &request.Quota{Days: setting.Days}
			if limitErr == nil {
				q.Limit = &limit
			}
			if _, err := CheckRequestQuota(*q); err != nil {
				return problem(422, "validation_failed", err.Error())
			}
		}
		if !t.ForUser && roleCanCreateRequests(user.Role(t.Subject)) && (q != nil || before != nil) {
			if err := validateRoleQuotaChange(ctx, c, t, q); err != nil {
				return err
			}
		}
		after, err := saveQuotaSetting(ctx, c, t, before, q)
		if err != nil {
			return err
		}
		body = quotaSettingBody(after)
		targetType, name := "request_quota_default", t.Subject
		if target != nil {
			targetType, name = "user_quota_override", target.Username
		}
		return log.Record(identity.AuditRecord{
			Action: permission, Outcome: auditevent.OutcomeOk,
			TargetType: targetType, TargetID: t.Subject, TargetName: name,
			Diff: map[string]any{"kind": t.Kind, "before": quotaSettingBody(before), "after": body},
		})
	})
	return body, err
}

func authorizeQuotaSetting(p access.Principal, permission string, t QuotaTarget) error {
	subject := ""
	if t.ForUser {
		subject = t.Subject
	}
	if !p.CanAccessWholeKindQuota(permission, string(t.Kind), subject) {
		return &access.ScopeDenied{Permission: permission, Detail: "This operation requires quota access across all library groups for this kind."}
	}
	return nil
}

func quotaSettingBody(row *ent.RequestQuota) ConfiguredRequestQuota {
	var q *NullableRequestQuotaSetting
	if row != nil {
		q = &NullableRequestQuotaSetting{Days: row.Days, Limit: quotaNullable(row.UnitLimit)}
	}
	return ConfiguredRequestQuota{Configured: quotaNullable(q)}
}

func saveQuotaSetting(ctx context.Context, c *ent.Client, t QuotaTarget, before *ent.RequestQuota, q *request.Quota) (*ent.RequestQuota, error) {
	switch {
	case q == nil && before == nil:
		return nil, nil
	case q == nil:
		return nil, c.RequestQuota.DeleteOne(before).Exec(ctx)
	case before == nil:
		create := c.RequestQuota.Create().SetMediaKind(requestquota.MediaKind(t.Kind)).SetDays(q.Days).SetNillableUnitLimit(q.Limit)
		if t.ForUser {
			create.SetUserID(t.Subject)
		} else {
			create.SetDefaultSubject(t.Subject)
		}
		return create.Save(ctx)
	default:
		update := before.Update().SetDays(q.Days).SetNillableUnitLimit(q.Limit)
		if q.Limit == nil {
			update.ClearUnitLimit()
		}
		return update.Save(ctx)
	}
}

func roleCanCreateRequests(role user.Role) bool {
	return role == user.RoleService || access.RoleAllows(role, "request:create")
}

func validateRoleQuotaChange(ctx context.Context, c *ent.Client, t QuotaTarget, q *request.Quota) error {
	rows, err := c.RequestQuota.Query().Where(requestquota.MediaKindEQ(requestquota.MediaKind(t.Kind)),
		requestquota.DefaultSubjectNotNil()).All(ctx)
	if err != nil {
		return err
	}
	configured := make(map[string]request.Quota, len(rows))
	for _, row := range rows {
		configured[*row.DefaultSubject] = request.Quota{Days: row.Days, Limit: row.UnitLimit}
	}
	if q == nil {
		delete(configured, t.Subject)
	} else {
		configured[t.Subject] = *q
	}
	current, applicable, err := RoleRequestQuota(t.Kind, t.Subject, configured)
	if err != nil || !applicable {
		return err
	}
	// Any two create-capable roles can be assigned together for this kind.
	// Validate this pair even if a third role or an override currently masks
	// the ambiguity, or the pair has yet to be assigned to an account.
	for _, role := range access.BuiltinRoles() {
		if string(role) == t.Subject || !roleCanCreateRequests(role) {
			continue
		}
		other, applicable, err := RoleRequestQuota(t.Kind, string(role), configured)
		if err != nil {
			return err
		}
		if applicable {
			if _, err := MostGenerousRoleQuota([]request.Quota{current, other}); err != nil {
				return problem(409, "conflict", fmt.Sprintf("Quota defaults for roles %q and %q cannot be combined: %v.", t.Subject, role, err))
			}
		}
	}
	return nil
}

func (app *Service) ReadSlotRequestRights(ctx context.Context, p access.Principal, id string) (SlotRequestRights, error) {
	var body SlotRequestRights
	err := app.store.Transact(ctx, func(tx *store.Tx) error {
		slot, err := authorizedRequestSlot(ctx, p, tx.Catalog, "library:read", id)
		if err == nil {
			body = slotRequestRightsBody(slot)
		}
		return err
	})
	return body, err
}

func (app *Service) WriteSlotRequestRights(ctx context.Context, p access.Principal, id string, setting SlotRequestRightsSetting) (SlotRequestRights, error) {
	var body SlotRequestRights
	const permission = "library:update"
	err := app.userChange(ctx, permission, func(tx *store.Tx, log *identity.AuditSink, _ *ent.User) error {
		slot, err := authorizedRequestSlot(ctx, p, tx.Catalog, permission, id)
		if err != nil {
			return err
		}
		allowed, auto := readSlotRoles(setting.RequestableBy), readSlotRoles(setting.AutoApproveFor)
		update := slot.Update()
		if allowed == nil {
			update.ClearRequestableBy()
		} else {
			update.SetRequestableBy(allowed)
		}
		if auto == nil {
			update.ClearAutoApproveFor()
		} else {
			update.SetAutoApproveFor(auto)
		}
		after, err := update.Save(ctx)
		if err != nil {
			return err
		}
		body = slotRequestRightsBody(after)
		return log.Record(identity.AuditRecord{
			Action: permission, Outcome: auditevent.OutcomeOk,
			TargetType: "slot_definition", TargetID: slot.ID, TargetName: slot.Name,
			Diff: map[string]any{"before": slotRequestRightsBody(slot).Configured, "after": body.Configured},
		})
	})
	return body, err
}

func authorizedRequestSlot(ctx context.Context, p access.Principal, c *ent.Client, permission, id string) (*ent.SlotDefinition, error) {
	slot, err := c.SlotDefinition.Get(ctx, id)
	if ent.IsNotFound(err) {
		return nil, problem(404, "not_found", "Not found.")
	}
	if err != nil {
		return nil, err
	}
	// No library group on the target means rights that affect every group.
	if err := access.AuthorizeMutation(p, permission, access.Target{Kind: string(slot.MediaKind)}); err != nil {
		return nil, err
	}
	return slot, nil
}

func slotRequestRightsBody(slot *ent.SlotDefinition) SlotRequestRights {
	rights := ResolveRequestSlotRights(slot.DefaultForRequests, RequestSlotRights{
		RequestableBy: slot.RequestableBy, AutoApproveFor: slot.AutoApproveFor,
	})
	return SlotRequestRights{
		Configured: SlotRequestRightsSetting{
			RequestableBy: slotRoleSetting(slot.RequestableBy), AutoApproveFor: slotRoleSetting(slot.AutoApproveFor),
		},
		Effective: EffectiveSlotRequestRights{
			RequestableBy: toSlotRoles(rights.RequestableBy), AutoApproveFor: toSlotRoles(rights.AutoApproveFor),
		},
	}
}

func slotRoleSetting(roles []string) nullable.Nullable[[]SlotRequestRole] {
	if roles == nil {
		return quotaNullable[[]SlotRequestRole](nil)
	}
	out := toSlotRoles(roles)
	return quotaNullable(&out)
}

func toSlotRoles(roles []string) []SlotRequestRole {
	out := make([]SlotRequestRole, 0, len(roles))
	for _, role := range roles {
		out = append(out, SlotRequestRole(role))
	}
	return out
}

func readSlotRoles(setting nullable.Nullable[[]SlotRequestRole]) []string {
	roles, err := setting.Get()
	if err != nil {
		return nil
	}
	out := make([]string, 0, len(roles))
	for _, role := range roles {
		out = append(out, string(role))
	}
	return out
}
