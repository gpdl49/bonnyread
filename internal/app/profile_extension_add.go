package app

import (
	"context"
	"net/http"
	"strings"

	"github.com/gpdl49/bonnyread/internal/domain/profiles"

	httpapi "github.com/gpdl49/bonnyread/internal/api"
	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/domain/profiles/pcd"
)

// Adding the extension schema dependency to a git database (07-profiles
// PRF-068). The request checks what it can at once and queues a job that
// commits only the rewritten pcd.json, pushes it to the branch and pulls it.
// As a publish, an ambiguous push is never replayed (D28).

func (app *App) AddProfileDatabaseExtension(ctx context.Context, id int64, input gen.ProfileExtensionInput) (gen.ProfileDatabase, error) {
	if !valueOf(input.Acknowledge) {
		return gen.ProfileDatabase{}, problem(http.StatusUnprocessableEntity, "acknowledgement_required", profiles.ProfileExtensionWarning)
	}
	spec := pcd.PublishExtensionSpec
	if input.Version != nil {
		spec = strings.TrimSpace(*input.Version)
	}
	if err := pcd.CheckExtensionSpec(spec); err != nil {
		return gen.ProfileDatabase{}, problem(http.StatusUnprocessableEntity, "invalid_extension_version", err.Error())
	}
	err := app.profileService().QueueExtension(ctx, id, spec, httpapi.RequestMetaFrom(ctx).Principal.UserID)
	if err != nil {
		return gen.ProfileDatabase{}, httpapi.ProfileDatabaseProblem(httpapi.ProfileProblem(err))
	}
	return app.GetProfileDatabase(ctx, id)
}
