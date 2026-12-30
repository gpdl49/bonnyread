package app

import (
	"context"
	"encoding/json"
	"net/http"

	"github.com/gpdl49/bonnyread/internal/domain/profiles"

	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/pcddatabase"
	"github.com/gpdl49/bonnyread/internal/platform/store/model"
	"github.com/oapi-codegen/nullable"
	"github.com/riverqueue/river"
)

// GetProfileDatabaseUpdatePreview returns the stored preview when it matches
// commit (or, without one, any preview of a commit other than the pin) and
// was built from the current pin; otherwise it queues a build, deduplicated
// per database and commit (PRF-103), and reports it queued.
func (app *App) GetProfileDatabaseUpdatePreview(ctx context.Context, id int64, commit string) (gen.ProfileDatabaseUpdatePreview, error) {
	row, err := app.store.Catalog.PcdDatabase.Get(ctx, id)
	if err != nil {
		return gen.ProfileDatabaseUpdatePreview{}, profileDatabaseProblem(err)
	}
	if row.RepoURL == nil || row.Kind == pcddatabase.KindLocal {
		return gen.ProfileDatabaseUpdatePreview{}, problem(http.StatusNotFound, "not_found", "Profile database has no repository to preview")
	}
	pinned := valueOf(row.PinnedCommit)
	if stored := row.UpdatePreview; stored != nil && stored.FromCommit == pinned &&
		((commit == "" && stored.Commit != pinned) || (commit != "" && stored.Commit == commit)) {
		return updatePreviewBody(*stored), nil
	}
	if _, err := app.store.Queue.Insert(ctx, profiles.PreviewArgs{DatabaseID: id, Commit: commit},
		&river.InsertOpts{UniqueOpts: profiles.SyncUnique()}); err != nil {
		return gen.ProfileDatabaseUpdatePreview{}, err
	}
	return gen.ProfileDatabaseUpdatePreview{Status: gen.ProfilePreviewQueued, Commit: optionalText(commit), FromCommit: optionalText(pinned),
		Changes: []gen.ProfilePreviewChange{}, Conflicts: []gen.ProfilePreviewConflict{}, Profiles: []gen.ProfilePreviewSlots{}}, nil
}

func updatePreviewBody(p model.PcdUpdatePreview) gen.ProfileDatabaseUpdatePreview {
	body := gen.ProfileDatabaseUpdatePreview{Status: gen.ProfilePreviewReady, Commit: optionalText(p.Commit), FromCommit: optionalText(p.FromCommit),
		BuiltAt: nullable.NewNullableWithValue(p.BuiltAt.UTC()), Error: optionalText(p.Error), Blocked: p.Blocked,
		Added: p.Stats.Added, Changed: p.Stats.Changed, Removed: p.Stats.Removed, Detached: p.Stats.Detached, Unchanged: p.Stats.Unchanged,
		Truncated: p.Truncated, Changes: []gen.ProfilePreviewChange{}, Conflicts: []gen.ProfilePreviewConflict{}, Profiles: []gen.ProfilePreviewSlots{}}
	for _, c := range p.Changes {
		change := gen.ProfilePreviewChange{EntityId: c.EntityID, Kind: gen.ProfileAggregate(c.Kind), Name: c.Name, OldName: optionalText(c.OldName),
			Change: gen.ProfilePreviewChangeChange(c.Change), Fields: []gen.ProfilePreviewField{}}
		for _, f := range c.Fields {
			field := gen.ProfilePreviewField{Path: f.Path}
			if f.Before != nil {
				field.Before = rawValue(f.Before)
			}
			if f.After != nil {
				field.After = rawValue(f.After)
			}
			change.Fields = append(change.Fields, field)
		}
		body.Changes = append(body.Changes, change)
	}
	for _, c := range p.Conflicts {
		body.Conflicts = append(body.Conflicts, gen.ProfilePreviewConflict{EntityId: c.EntityID, Kind: gen.ProfileAggregate(c.Kind), Name: c.Name,
			Layer: c.Layer, Path: c.Path, Reason: optionalText(c.Reason)})
	}
	for _, s := range p.Profiles {
		body.Profiles = append(body.Profiles, gen.ProfilePreviewSlots{ProfileId: s.ProfileID, Name: s.Name, MediaKind: s.MediaKind, EntityId: s.EntityID,
			Slots: s.Slots, BecomeMet: s.BecomeMet, BecomeUnmet: s.BecomeUnmet})
	}
	return body
}

// rawValue decodes a stored JSON value for the response.
func rawValue(raw json.RawMessage) any {
	var v any
	if err := json.Unmarshal(raw, &v); err != nil {
		return nil
	}
	return v
}
