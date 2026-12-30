package app

import (
	"context"

	httpapi "github.com/gpdl49/bonnyread/internal/api"

	"github.com/gpdl49/bonnyread/internal/api/gen"
)

// GetProfileDatabaseUpdatePreview returns the stored preview when it matches
// commit (or, without one, any preview of a commit other than the pin) and
// was built from the current pin; otherwise it queues a build, deduplicated
// per database and commit (PRF-103), and reports it queued.
func (app *App) GetProfileDatabaseUpdatePreview(ctx context.Context, id int64, commit string) (gen.ProfileDatabaseUpdatePreview, error) {
	stored, pinned, err := app.profileService().RequestUpdatePreview(ctx, id, commit)
	if err != nil {
		return gen.ProfileDatabaseUpdatePreview{}, httpapi.ProfileDatabaseProblem(httpapi.ProfileProblem(err))
	}
	if stored != nil {
		return httpapi.UpdatePreviewBody(*stored), nil
	}

	return gen.ProfileDatabaseUpdatePreview{Status: gen.ProfilePreviewQueued, Commit: httpapi.OptionalText(commit), FromCommit: httpapi.OptionalText(pinned),
		Changes: []gen.ProfilePreviewChange{}, Conflicts: []gen.ProfilePreviewConflict{}, Profiles: []gen.ProfilePreviewSlots{}}, nil
}
