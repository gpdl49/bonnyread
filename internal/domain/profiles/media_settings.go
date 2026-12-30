package profiles

import (
	"context"
	"time"

	"github.com/gpdl49/bonnyread/internal/domain/identity"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/auditevent"

	"github.com/gpdl49/bonnyread/internal/domain/evaluation/evaluate"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/item"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/mediasettings"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/pendinggrab"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/searchintent"
)

var propersByStored = map[mediasettings.PropersRepacks]evaluate.Propers{
	mediasettings.PropersRepacksPreferAndUpgrade: evaluate.PreferAndUpgrade,
	mediasettings.PropersRepacksDoNotUpgrade:     evaluate.DoNotUpgrade,
	mediasettings.PropersRepacksDoNotPrefer:      evaluate.DoNotPrefer,
}

// LoadPropers returns the effective propers_repacks policy for a media kind
// (EVL-068). A kind without a saved row uses PreferAndUpgrade, the Arr
// default.
func LoadPropers(ctx context.Context, client *ent.Client, kind mediasettings.MediaKind) (evaluate.Propers, error) {
	row, err := client.MediaSettings.Query().Where(mediasettings.MediaKindEQ(kind)).Only(ctx)
	if ent.IsNotFound(err) {
		return evaluate.PreferAndUpgrade, nil
	}
	if err != nil {
		return "", err
	}
	return propersByStored[row.PropersRepacks], nil
}

// SaveMediaSettings writes a kind's settings, re-evaluates its Delay holds and
// publishes the change.
func (app *Service) SaveMediaSettings(ctx context.Context, tx *store.Tx, kind mediasettings.MediaKind, propers mediasettings.PropersRepacks, delay ...*int) (*ent.MediaSettings, error) {
	row, err := tx.Catalog.MediaSettings.Query().Where(mediasettings.MediaKindEQ(kind)).Only(ctx)
	var days *int
	if len(delay) != 0 {
		days = delay[0]
	}
	changedDelay := days != nil && (row == nil || row.MovieAvailabilityDelayDays != *days)
	switch {
	case ent.IsNotFound(err):
		row, err = tx.Catalog.MediaSettings.Create().SetMediaKind(kind).SetPropersRepacks(propers).
			SetNillableMovieAvailabilityDelayDays(days).Save(ctx)
	case err == nil && (row.PropersRepacks != propers || changedDelay):
		row, err = row.Update().SetPropersRepacks(propers).SetNillableMovieAvailabilityDelayDays(days).AddVersion(1).Save(ctx)
	}
	if err != nil {
		return nil, err
	}
	if changedDelay {
		if err := tx.Catalog.SearchIntent.Update().Where(searchintent.HasItemWith(item.KindEQ(item.KindMovie)),
			searchintent.StateEQ(searchintent.StateQueued), searchintent.LaneNEQ(searchintent.LaneUser)).
			ClearNotBefore().Exec(ctx); err != nil {
			return nil, err
		}
	}
	if err := app.resolveKindHolds(ctx, tx, kind); err != nil {
		return nil, err
	}
	return row, tx.Publish(ctx, "profiles", "profiles.changed", map[string]any{"type": "profiles.changed", "kind": "media_settings", "mediaKind": string(kind)})
}

// resolveKindHolds schedules the resolve job of every Delay hold of a media
// kind, so it is re-evaluated under changed settings (EVL-079).
func (app *Service) resolveKindHolds(ctx context.Context, tx *store.Tx, kind mediasettings.MediaKind) error {
	query := tx.Catalog.PendingGrab.Query().Where(pendinggrab.ReasonEQ(pendinggrab.ReasonDelay))
	if kind == mediasettings.MediaKindTv {
		return app.holds.TV(ctx, tx, query)
	}
	return app.holds.Movie(ctx, tx, query.Where(pendinggrab.TitleSlotIDIsNil()))
}

// DelayPolicyOf converts a stored delay profile.
func DelayPolicyOf(p *ent.DelayProfile) *evaluate.DelayPolicy {
	if p == nil {
		return nil
	}
	return &evaluate.DelayPolicy{
		PreferredProtocol:      string(p.PreferredProtocol),
		OnlyProtocol:           p.OnlyProtocol,
		UsenetDelay:            time.Duration(p.UsenetDelaySeconds) * time.Second,
		TorrentDelay:           time.Duration(p.TorrentDelaySeconds) * time.Second,
		BypassIfHighestQuality: p.BypassIfHighestQuality, BypassIfAboveScore: p.BypassIfAboveScore,
		BypassMinScore: p.BypassMinScore,
	}
}

// StoredPropers is the stored setting of an EVL-068 policy.
func StoredPropers(policy evaluate.Propers) (mediasettings.PropersRepacks, bool) {
	for stored, p := range propersByStored {
		if p == policy {
			return stored, true
		}
	}
	return "", false
}

// ReplaceMediaSettings saves a kind's settings. Delay holds of the kind are
// re-evaluated under the new policy (EVL-079).
func (app *Service) ReplaceMediaSettings(ctx context.Context, stored mediasettings.MediaKind, propers mediasettings.PropersRepacks, policy string, delay ...*int) (*ent.MediaSettings, error) {
	var body *ent.MediaSettings
	err := app.transact(ctx, func(tx *store.Tx, audit *identity.AuditSink) error {
		if mediasettings.MediaKindValidator(stored) != nil {
			return profileError("not_found", "Media kind not found.")
		}
		if propers == "" {
			return profileError("validation_failed", "Unknown propers and repacks policy.")
		}
		if len(delay) != 0 && delay[0] != nil && stored != mediasettings.MediaKindMovie {
			return profileError("validation_failed", "Movie availability delay applies only to movies.")
		}
		row, err := app.SaveMediaSettings(ctx, tx, stored, propers, delay...)
		if err != nil {
			return err
		}
		body = row
		return audit.Record(identity.AuditRecord{Action: "media_settings.updated", TargetType: "media_settings", TargetID: string(stored),
			TargetName: string(stored), Outcome: auditevent.OutcomeOk,
			Diff: map[string]any{"after": map[string]any{"propersRepacks": policy, "movieAvailabilityDelayDays": row.MovieAvailabilityDelayDays}}})
	})
	return body, err
}
