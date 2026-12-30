package profiles

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"time"

	"github.com/riverqueue/river"

	"github.com/gpdl49/bonnyread/internal/domain/library/wanted"
	"github.com/gpdl49/bonnyread/internal/domain/profiles/pcd"
	"github.com/gpdl49/bonnyread/internal/domain/profiles/pcdstore"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/catalogfile"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/catalogfilelink"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/itemslot"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/pcddatabase"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/pcdentity"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/pcdpull"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/qualityprofile"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/titleslot"
	"github.com/gpdl49/bonnyread/internal/platform/store/model"
)

// The update preview (07-profiles PRF-094): prepare the target commit as a
// pull does, apply it in a transaction that is rolled back, and store what
// it would change on the database. Slot counts come from the present files'
// stored qualities evaluated against the profiles before and after, without
// re-parsing (the same per-file cutoff as the wanted queries).

// PreviewProfileDatabase builds and stores the preview of commit, or of the
// branch head when commit is empty.
func (app *Service) PreviewProfileDatabase(ctx context.Context, id int64, commit string) error {
	row, err := app.store.Catalog.PcdDatabase.Get(ctx, id)
	if err != nil {
		return ignoreMissing(err)
	}
	if row.RepoURL == nil || row.Kind == pcddatabase.KindLocal {
		return nil
	}
	target := pcd.Target{Branch: row.Branch, Commit: commit}
	if commit != "" {
		target.Branch = ""
	}
	prepared, err := pcd.Prepare(ctx, PcdRemote(row), target, app.repo, row.AppliedOps)
	if err != nil {
		preview := model.PcdUpdatePreview{Commit: commit, BuiltAt: time.Now().UTC(), Error: SafeGitError(err),
			Changes: []model.PcdPreviewChange{}, Conflicts: []model.PcdPreviewConflict{}, Profiles: []model.PcdPreviewProfileSlot{}}
		var prepErr *pcd.PrepareError
		if errors.As(err, &prepErr) {
			preview.Blocked = prepErr.Blocked
		}
		if row.PinnedCommit != nil {
			preview.FromCommit = *row.PinnedCommit
		}
		return app.repo.StorePcdUpdatePreview(ctx, id, preview)
	}
	slots := &previewSlots{newCutoff: app.newCutoffFunc}
	preview, err := app.repo.PreviewPcdPull(ctx, pullApply(row, pcdpull.TriggerManual, prepared, ""), pcdstore.PcdPreviewHooks{
		Before: func(ctx context.Context, tx *store.Tx) error { return slots.measure(ctx, tx, id, false) },
		After:  func(ctx context.Context, tx *store.Tx) error { return slots.measure(ctx, tx, id, true) },
	})
	if err != nil {
		return err
	}
	preview.Profiles = slots.result()
	slog.InfoContext(ctx, "profile database update preview built", "database", id, "commit", preview.Commit,
		"changes", len(preview.Changes), "conflicts", len(preview.Conflicts))
	return app.repo.StorePcdUpdatePreview(ctx, id, preview)
}

// previewSlots holds the cutoff-met state of every covered item slot bound
// to a profile of the database, before and after the pull.
type previewSlots struct {
	newCutoff     func(*ent.Client) wanted.CutoffFunc
	before, after map[int64]bool // item slot → cutoff met
	profileOf     map[int64]int64
	profiles      map[int64]*ent.QualityProfile
}

func (p *previewSlots) measure(ctx context.Context, tx *store.Tx, databaseID int64, after bool) error {
	client := tx.Catalog
	if !after {
		p.before, p.profileOf, p.profiles = map[int64]bool{}, map[int64]int64{}, map[int64]*ent.QualityProfile{}
		entities, err := client.PcdEntity.Query().Where(pcdentity.DatabaseID(databaseID), pcdentity.KindEQ(pcdentity.KindQualityProfile)).IDs(ctx)
		if err != nil {
			return err
		}
		rows, err := client.QualityProfile.Query().Where(qualityprofile.PcdEntityIDIn(entities...)).All(ctx)
		if err != nil {
			return err
		}
		for _, row := range rows {
			p.profiles[row.ID] = row
		}
	} else {
		p.after = map[int64]bool{}
	}
	if len(p.profiles) == 0 {
		return nil
	}
	ids := make([]int64, 0, len(p.profiles))
	for id := range p.profiles {
		ids = append(ids, id)
	}
	links, err := client.CatalogFileLink.Query().Where(catalogfilelink.HasFileWith(catalogfile.StateEQ(catalogfile.StatePresent))).
		Select(catalogfilelink.FieldItemSlotID).All(ctx)
	if err != nil {
		return err
	}
	covered := make([]int64, 0, len(links))
	for _, link := range links {
		covered = append(covered, link.ItemSlotID)
	}
	slots, err := client.ItemSlot.Query().Where(itemslot.IDIn(covered...), itemslot.HasTitleSlotWith(titleslot.QualityProfileIDIn(ids...))).
		WithTitleSlot().All(ctx)
	if err != nil {
		return err
	}
	cutoff := p.newCutoff(client)
	for _, slot := range slots {
		profileID := slot.Edges.TitleSlot.QualityProfileID
		kind := string(p.profiles[profileID].MediaKind)
		state, err := cutoff(ctx, wanted.Row{ItemSlotID: slot.ID, QualityProfileID: profileID, MediaKind: kind})
		if err != nil {
			return err
		}
		met := !state.Quality && !state.Format
		if after {
			p.after[slot.ID] = met
		} else {
			p.before[slot.ID], p.profileOf[slot.ID] = met, profileID
		}
	}
	return nil
}

func (p *previewSlots) result() []model.PcdPreviewProfileSlot {
	counts := map[int64]*model.PcdPreviewProfileSlot{}
	for slot, profileID := range p.profileOf {
		profile := p.profiles[profileID]
		c := counts[profileID]
		if c == nil {
			c = &model.PcdPreviewProfileSlot{ProfileID: profileID, Name: profile.Name, MediaKind: string(profile.MediaKind), EntityID: *profile.PcdEntityID}
			counts[profileID] = c
		}
		c.Slots++
		was, now := p.before[slot], p.after[slot]
		switch {
		case !was && now:
			c.BecomeMet++
		case was && !now:
			c.BecomeUnmet++
		}
	}
	out := make([]model.PcdPreviewProfileSlot, 0, len(counts))
	for _, c := range counts {
		out = append(out, *c)
	}
	slices.SortFunc(out, func(a, b model.PcdPreviewProfileSlot) int { return int(a.ProfileID - b.ProfileID) })
	return out
}

func (app *Service) RequestUpdatePreview(ctx context.Context, id int64, commit string) (*model.PcdUpdatePreview, string, error) {

	row, err := app.store.Catalog.PcdDatabase.Get(ctx, id)
	if err != nil {
		return nil, "", err
	}
	if row.RepoURL == nil || row.Kind == pcddatabase.KindLocal {
		return nil, "", profileError("not_found", "Profile database has no repository to preview")
	}
	pinned := valueOf(row.PinnedCommit)
	if stored := row.UpdatePreview; stored != nil && stored.FromCommit == pinned &&
		((commit == "" && stored.Commit != pinned) || (commit != "" && stored.Commit == commit)) {
		return stored, pinned, nil
	}
	if _, err := app.store.Queue.Insert(ctx, PreviewArgs{DatabaseID: id, Commit: commit},
		&river.InsertOpts{UniqueOpts: SyncUnique()}); err != nil {
		return nil, "", err
	}
	return nil, pinned, nil
}
