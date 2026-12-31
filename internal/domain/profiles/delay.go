package profiles

import (
	"context"
	"strings"

	"github.com/gpdl49/bonnyread/internal/domain/identity"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/delayprofile"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/delayslot"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/qualityprofile"
)

func (app *Service) CreateDelayProfile(ctx context.Context, input DelayProfileInput) (DelayProfileView, error) {
	var body DelayProfileView
	err := app.transact(ctx, func(tx *store.Tx, audit *identity.AuditSink) error {
		if err := checkDelayInput(input); err != nil {
			return err
		}
		row, err := tx.Catalog.DelayProfile.Create().SetName(strings.TrimSpace(input.Name)).
			SetPreferredProtocol(delayprofile.PreferredProtocol(input.PreferredProtocol)).SetOnlyProtocol(valueOf(input.OnlyProtocol)).
			SetUsenetDelaySeconds(input.UsenetDelaySeconds).SetTorrentDelaySeconds(input.TorrentDelaySeconds).
			SetBypassIfHighestQuality(input.BypassIfHighestQuality).SetBypassIfAboveScore(input.BypassIfAboveScore).
			SetBypassMinScore(input.BypassMinScore).Save(ctx)
		if ent.IsConstraintError(err) {
			return profileError("conflict", "A delay profile with this name already exists.")
		}
		if err != nil {
			return err
		}
		if body, err = ReadDelayProfile(ctx, tx.Catalog, row); err != nil {
			return err
		}
		return ProfileChanged(ctx, tx, audit, "delay_profile", row.ID, row.Name, "created")
	})
	return body, err
}

func (app *Service) ReplaceDelayProfile(ctx context.Context, id int64, matchesVersion func(int) bool, input DelayProfileInput) (DelayProfileView, error) {
	var body DelayProfileView
	err := app.transact(ctx, func(tx *store.Tx, audit *identity.AuditSink) error {
		row, err := tx.Catalog.DelayProfile.Get(ctx, id)
		if err != nil {
			return notFound(err, "Delay profile not found")
		}
		if !matchesVersion(int(row.Version)) {
			return profileError("precondition_failed", "If-Match does not match the current delay profile version.")
		}
		if err := CheckLocalRow(row.PcdEntityID, "delay profile"); err != nil {
			return err
		}
		if err := checkDelayInput(input); err != nil {
			return err
		}
		row, err = row.Update().Where(delayprofile.VersionEQ(row.Version)).SetName(strings.TrimSpace(input.Name)).
			SetPreferredProtocol(delayprofile.PreferredProtocol(input.PreferredProtocol)).SetOnlyProtocol(valueOf(input.OnlyProtocol)).
			SetUsenetDelaySeconds(input.UsenetDelaySeconds).SetTorrentDelaySeconds(input.TorrentDelaySeconds).
			SetBypassIfHighestQuality(input.BypassIfHighestQuality).SetBypassIfAboveScore(input.BypassIfAboveScore).
			SetBypassMinScore(input.BypassMinScore).AddVersion(1).Save(ctx)
		switch {
		case ent.IsConstraintError(err):
			return profileError("conflict", "A delay profile with this name already exists.")
		case ent.IsNotFound(err):
			return profileError("precondition_failed", "The delay profile changed. Reload it and try again.")
		case err != nil:
			return err
		}
		if body, err = ReadDelayProfile(ctx, tx.Catalog, row); err != nil {
			return err
		}
		affected, err := tx.Catalog.QualityProfile.Query().Where(qualityprofile.DelayProfileIDEQ(id)).IDs(ctx)
		if err != nil {
			return err
		}
		if err := tx.Catalog.QualityProfile.Update().Where(qualityprofile.IDIn(affected...)).AddVersion(1).Exec(ctx); err != nil {
			return err
		}
		return ProfileChanged(ctx, tx, audit, "delay_profile", row.ID, row.Name, "updated", affected...)
	})
	return body, err
}

func (app *Service) DeleteDelayProfile(ctx context.Context, id int64, matchesVersion func(int) bool) error {
	return app.transact(ctx, func(tx *store.Tx, audit *identity.AuditSink) error {
		row, err := tx.Catalog.DelayProfile.Get(ctx, id)
		if err != nil {
			return notFound(err, "Delay profile not found")
		}
		if !matchesVersion(int(row.Version)) {
			return profileError("precondition_failed", "If-Match does not match the current delay profile version.")
		}
		if err := CheckLocalRow(row.PcdEntityID, "delay profile"); err != nil {
			return err
		}
		used, err := tx.Catalog.DelaySlot.Query().Where(delayslot.DelayProfileIDEQ(id)).Exist(ctx)
		if err != nil {
			return err
		}
		if used {
			return profileError("profile_in_use", "A movie slot uses this delay profile. Clear the slot first.")
		}
		if err := tx.Catalog.DelayProfile.DeleteOneID(id).Exec(ctx); err != nil {
			return err
		}
		return ProfileChanged(ctx, tx, audit, "delay_profile", row.ID, row.Name, "deleted")
	})
}

func checkDelayInput(input DelayProfileInput) error {
	if strings.TrimSpace(input.Name) == "" {
		return profileError("invalid_profile", "The delay profile needs a name.")
	}
	return nil
}

type DelayProfileInput struct {
	Name                                       string
	PreferredProtocol                          delayprofile.PreferredProtocol
	OnlyProtocol                               *bool
	UsenetDelaySeconds, TorrentDelaySeconds    int64
	BypassIfHighestQuality, BypassIfAboveScore bool
	BypassMinScore                             int
}

type DelayProfileView struct {
	Row   *ent.DelayProfile
	Slots []string
}

func ReadDelayProfile(ctx context.Context, client *ent.Client, row *ent.DelayProfile) (DelayProfileView, error) {
	slots, err := client.DelaySlot.Query().Where(delayslot.DelayProfileIDEQ(row.ID)).Order(ent.Asc(delayslot.FieldSlot)).
		Select(delayslot.FieldSlot).Strings(ctx)
	if err != nil {
		return DelayProfileView{}, err
	}
	if slots == nil {
		slots = []string{}
	}
	return DelayProfileView{Row: row, Slots: slots}, nil
}
