package app

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/gpdl49/bonnyread/internal/domain/profiles"

	"github.com/gpdl49/bonnyread/internal/domain/profiles/pcdstore"

	"github.com/oapi-codegen/nullable"

	httpapi "github.com/gpdl49/bonnyread/internal/api"
	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/domain/profiles/merge"
	"github.com/gpdl49/bonnyread/internal/domain/profiles/pcd"
	"github.com/gpdl49/bonnyread/internal/platform/metrics"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/pcddatabase"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/pcdpull"
)

// PCD git lifecycle over HTTP and in jobs (07-profiles §3.2, §5.1, PRF-010,
// PRF-012, PRF-103). Linking validates the repository and queues the first
// pull; every pull and check runs as a durable pcd_sync job keyed by the
// database (the pcd.sync:<db> dedupe key), so at most one git job per
// database is queued or running cluster-wide. A minute schedule enqueues
// checks for auto and notify databases whose interval has passed.
//
// Access tokens (PRF-007) are stored as write-only secrets (IAM-006): every
// remote call tries anonymous access first and sends the token only when
// the remote asks for authentication. A token is added to the process
// redaction set whenever it is loaded and never appears in a response, an
// audit diff, a pull record or a log line.

// ---- HTTP ---------------------------------------------------------------

func (app *App) GetProfileDatabase(ctx context.Context, id int64) (gen.ProfileDatabase, error) {
	row, err := app.pcdRepository().ReadPcdDatabase(ctx, id)
	if err != nil {
		return gen.ProfileDatabase{}, httpapi.ProfileDatabaseProblem(err)
	}
	return httpapi.ProfileDatabaseBody(row), nil
}

func (app *App) PullProfileDatabase(ctx context.Context, id int64, input gen.ProfileDatabasePullInput) (gen.ProfileDatabase, error) {
	return app.queueProfileDatabaseJob(ctx, id, "pull_queued", profiles.SyncArgs{DatabaseID: id, Commit: valueOf(input.Commit), Trigger: string(pcdpull.TriggerManual)})
}

func (app *App) CheckProfileDatabase(ctx context.Context, id int64) (gen.ProfileDatabase, error) {
	return app.queueProfileDatabaseJob(ctx, id, "check_queued", profiles.SyncArgs{DatabaseID: id, Trigger: string(pcdpull.TriggerManual), CheckOnly: true})
}

const pcdPullsCursor = "pcd-pulls"

func (app *App) ListProfileDatabasePulls(ctx context.Context, id int64, params gen.ListProfileDatabasePullsParams) (gen.ProfileDatabasePullPage, error) {
	body := gen.ProfileDatabasePullPage{Items: []gen.ProfileDatabasePull{}, NextCursor: nullable.NewNullNullable[string]()}
	scope := fmt.Sprintf("%s:%d", pcdPullsCursor, id)
	before, err := httpapi.PcdCursorPosition(params.Cursor, scope)
	if err != nil {
		return body, err
	}
	rows, next, err := app.pcdRepository().ListPcdPulls(ctx, id, before, httpapi.PcdLimit(params.Limit))
	if err != nil {
		return body, httpapi.ProfileDatabaseProblem(err)
	}
	for _, r := range rows {
		body.Items = append(body.Items, httpapi.ProfilePullBody(r))
	}
	httpapi.SetPcdNextCursor(&body.NextCursor, scope, next)
	return body, nil
}

const pcdEventsCursor = "pcd-events"

func (app *App) ListProfileDatabaseEvents(ctx context.Context, id int64, params gen.ListProfileDatabaseEventsParams) (gen.ProfileDatabaseEventPage, error) {
	body := gen.ProfileDatabaseEventPage{Items: []gen.ProfileDatabaseEvent{}, NextCursor: nullable.NewNullNullable[string]()}
	entity := valueOf(params.EntityId)
	scope := fmt.Sprintf("%s:%d:%d", pcdEventsCursor, id, entity)
	before, err := httpapi.PcdCursorPosition(params.Cursor, scope)
	if err != nil {
		return body, err
	}
	rows, next, err := app.pcdRepository().ListPcdEvents(ctx, pcdstore.PcdEventFilter{DatabaseID: id, EntityID: entity, Before: before, Limit: httpapi.PcdLimit(params.Limit)})
	if err != nil {
		return body, httpapi.ProfileDatabaseProblem(err)
	}
	for _, r := range rows {
		detail := r.Detail
		if detail == nil {
			detail = map[string]any{}
		}
		body.Items = append(body.Items, gen.ProfileDatabaseEvent{Id: r.ID, Type: gen.ProfileDatabaseEventType(r.Type), At: r.At.UTC(),
			PullId: nullableOf(r.PullID), EntityId: nullableOf(r.EntityID), Detail: detail})
	}
	httpapi.SetPcdNextCursor(&body.NextCursor, scope, next)
	return body, nil
}

func nullableOf[T any](v *T) nullable.Nullable[T] {
	if v == nil {
		return nullable.NewNullNullable[T]()
	}
	return nullable.NewNullableWithValue(*v)
}

func (app *App) LinkProfileDatabase(ctx context.Context, input gen.ProfileDatabaseLinkInput) (gen.ProfileDatabase, error) {
	name, short := strings.TrimSpace(input.Name), strings.TrimSpace(input.ShortName)
	url := strings.TrimSpace(input.RepoUrl)
	branch := strings.TrimSpace(valueOf(input.Branch))
	if branch == "" {
		branch = "main"
	}
	switch {
	case name == "" || short == "":
		return gen.ProfileDatabase{}, problem(http.StatusUnprocessableEntity, "invalid_profile_database", "Name and short name are required.")
	case pcd.CheckRemoteURL(url) != nil:
		return gen.ProfileDatabase{}, problem(http.StatusUnprocessableEntity, "invalid_repository", "The repository must be an https URL without credentials, query or fragment.")
	}
	token := valueOf(input.AccessToken)
	spec := pcdstore.PcdLinkSpec{Name: name, ShortName: short, RepoURL: url, Branch: branch, Priority: valueOf(input.Priority),
		CheckInterval: valueOf(input.CheckIntervalMin), Token: token,
		AuthorName: strings.TrimSpace(valueOf(input.GitAuthorName)), AuthorEmail: strings.TrimSpace(valueOf(input.GitAuthorEmail))}
	if input.Strategy != nil {
		spec.Strategy = merge.Strategy(*input.Strategy)
	}
	if input.UpdatePolicy != nil {
		spec.Policy = pcddatabase.UpdatePolicy(*input.UpdatePolicy)
	}
	id, err := app.profileService().LinkProfileDatabase(ctx, spec)
	if ent.IsConstraintError(err) {
		return gen.ProfileDatabase{}, problem(http.StatusConflict, "conflict", "The name, short name or priority is already used by another profile database.")
	}
	if err != nil {
		return gen.ProfileDatabase{}, httpapi.ProfileProblem(err)
	}
	return app.GetProfileDatabase(ctx, id)
}

func (app *App) UpdateProfileDatabase(ctx context.Context, id int64, input gen.ProfileDatabaseSettingsInput) (gen.ProfileDatabase, error) {
	var settings pcdstore.PcdSettings
	diff := map[string]any{}
	if input.Strategy != nil {
		s := merge.Strategy(*input.Strategy)
		settings.Strategy, diff["strategy"] = &s, s
	}
	if input.UpdatePolicy != nil {
		p := pcddatabase.UpdatePolicy(*input.UpdatePolicy)
		settings.Policy, diff["updatePolicy"] = &p, p
	}
	if input.CheckIntervalMin != nil {
		settings.CheckInterval, diff["checkIntervalMin"] = input.CheckIntervalMin, *input.CheckIntervalMin
	}
	if input.Branch != nil {
		b := strings.TrimSpace(*input.Branch)
		if b == "" {
			return gen.ProfileDatabase{}, problem(http.StatusUnprocessableEntity, "invalid_profile_database", "The branch must not be empty.")
		}
		settings.Branch, diff["branch"] = &b, b
	}
	if input.Priority != nil {
		settings.Priority, diff["priority"] = input.Priority, *input.Priority
	}
	if input.AccessToken != nil {
		token := strings.TrimSpace(*input.AccessToken)
		metrics.Secrets.Add(token)
		// The audit diff records only whether a token is stored (IAM-006).
		settings.Token, diff["accessToken"] = &token, token != ""
	}
	if input.GitAuthorName != nil {
		v := strings.TrimSpace(*input.GitAuthorName)
		settings.AuthorName, diff["gitAuthorName"] = &v, v
	}
	if input.GitAuthorEmail != nil {
		v := strings.TrimSpace(*input.GitAuthorEmail)
		settings.AuthorEmail, diff["gitAuthorEmail"] = &v, v
	}
	if input.Writable != nil {
		// Making a database take drafts is administration (OPN-205).
		if !httpapi.RequestMetaFrom(ctx).Principal.Can("profile:manage") {
			return gen.ProfileDatabase{}, problem(http.StatusForbidden, "forbidden", "Changing whether a database takes drafts needs the profile:manage permission.")
		}
		settings.Writable, diff["writable"] = input.Writable, *input.Writable
	}
	err := app.profileService().UpdateProfileDatabase(ctx, id, settings, diff)
	switch {
	case ent.IsConstraintError(err):
		return gen.ProfileDatabase{}, problem(http.StatusConflict, "conflict", "The priority is already used by another profile database.")
	case errors.Is(err, pcdstore.ErrPcdUnsupported):
		return gen.ProfileDatabase{}, problem(http.StatusConflict, "profile_database_unsupported", "This setting does not apply to this database: the Local database has no repository settings, and only a git database can be writable.")
	case err != nil:
		return gen.ProfileDatabase{}, httpapi.ProfileDatabaseProblem(err)
	}
	return app.GetProfileDatabase(ctx, id)
}

func (app *App) queueProfileDatabaseJob(ctx context.Context, id int64, action string, args profiles.SyncArgs) (gen.ProfileDatabase, error) {
	err := app.profileService().QueueProfileDatabaseJob(ctx, id, action, args)
	switch {
	case errors.Is(err, pcdstore.ErrPcdUnsupported):
		return gen.ProfileDatabase{}, problem(http.StatusConflict, "profile_database_unsupported", "The Local database has no upstream to pull.")
	case err != nil:
		return gen.ProfileDatabase{}, httpapi.ProfileDatabaseProblem(err)
	}
	return app.GetProfileDatabase(ctx, id)
}

// UnlinkProfileDatabase deletes a database (PRF-013), moving its in-use
// entities to Local first when asked.
func (app *App) UnlinkProfileDatabase(ctx context.Context, id int64, moveInUse bool) (gen.ProfileDatabaseUnlinkResult, error) {
	result, err := app.profileService().UnlinkProfileDatabase(ctx, id, moveInUse)
	var inUse *pcdstore.ErrPcdDatabaseInUse
	switch {
	case errors.As(err, &inUse):
		return gen.ProfileDatabaseUnlinkResult{}, problem(http.StatusConflict, "profile_database_in_use",
			"The database is in use: "+strings.Join(inUse.Referrers, "; ")+". Move the in-use profiles to Local to unlink it.")
	case errors.Is(err, pcdstore.ErrPcdUnsupported):
		return gen.ProfileDatabaseUnlinkResult{}, problem(http.StatusConflict, "profile_database_unsupported", "The Local database cannot be unlinked.")
	case err != nil:
		return gen.ProfileDatabaseUnlinkResult{}, httpapi.ProfileDatabaseProblem(err)
	}
	type movedEntity = struct {
		FromEntityId int64                `json:"fromEntityId"`
		Kind         gen.ProfileAggregate `json:"kind"`
		Name         string               `json:"name"`
		ToEntityId   int64                `json:"toEntityId"`
	}
	body := gen.ProfileDatabaseUnlinkResult{Name: result.Name, Moved: make([]movedEntity, 0, len(result.Moved))}
	for _, m := range result.Moved {
		body.Moved = append(body.Moved, movedEntity{FromEntityId: m.From, Kind: gen.ProfileAggregate(m.Kind), Name: m.Name, ToEntityId: m.To})
	}
	return body, nil
}
