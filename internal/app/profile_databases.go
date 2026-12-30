package app

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/gpdl49/bonnyread/internal/domain/profiles"

	"github.com/gpdl49/bonnyread/internal/domain/profiles/pcdstore"

	"github.com/gpdl49/bonnyread/internal/domain/identity"

	"github.com/oapi-codegen/nullable"
	"github.com/riverqueue/river"

	httpapi "github.com/gpdl49/bonnyread/internal/api"
	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/domain/profiles/merge"
	"github.com/gpdl49/bonnyread/internal/domain/profiles/pcd"
	"github.com/gpdl49/bonnyread/internal/platform/metrics"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/auditevent"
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

func profileDatabaseBody(r pcdstore.PcdDatabaseSummary) gen.ProfileDatabase {
	body := gen.ProfileDatabase{
		Id: r.ID, Name: r.Name, ShortName: r.ShortName, Kind: gen.ProfileDatabaseKind(r.Kind),
		Strategy: gen.ProfileDatabaseStrategy(r.Strategy), Writable: r.Writable,
		EntityCount: r.EntityCount, PendingConflicts: r.PendingConflicts,
		CreatedAt: r.CreatedAt.UTC(), UpdatedAt: r.UpdatedAt.UTC(),
		Branch: "main", UpdatePolicy: gen.ProfileDatabaseUpdatePolicyAuto, CheckIntervalMin: 60, Health: gen.ProfileDatabaseHealthOk,
		ProfilarrCompatible: true,
	}
	row := r.Row
	if row == nil {
		return body
	}
	body.Branch, body.UpdatePolicy, body.CheckIntervalMin = row.Branch, gen.ProfileDatabaseUpdatePolicy(row.UpdatePolicy), row.CheckIntervalMin
	body.Health = gen.ProfileDatabaseHealth(row.Health)
	body.RepoUrl = nullableOf(row.RepoURL)
	body.PinnedCommit = nullableOf(row.PinnedCommit)
	body.RemoteHead = nullableOf(row.RemoteHead)
	body.SchemaVersion = nullableOf(row.SchemaVersion)
	body.ExtensionVersion = nullableOf(row.ExtensionVersion)
	body.ProfilarrCompatible = row.ExtensionVersion == nil
	body.LastError = nullableOf(row.LastError)
	body.Priority = nullableOf(row.Priority)
	body.HasAccessToken = row.AccessToken != nil && *row.AccessToken != ""
	body.GitAuthorName = nullableOf(row.GitAuthorName)
	body.GitAuthorEmail = nullableOf(row.GitAuthorEmail)
	if row.CheckedAt != nil {
		body.CheckedAt = nullable.NewNullableWithValue(row.CheckedAt.UTC())
	} else {
		body.CheckedAt = nullable.NewNullNullable[time.Time]()
	}
	return body
}

func nullableOf[T any](v *T) nullable.Nullable[T] {
	if v == nil {
		return nullable.NewNullNullable[T]()
	}
	return nullable.NewNullableWithValue(*v)
}

func (app *App) GetProfileDatabase(ctx context.Context, id int64) (gen.ProfileDatabase, error) {
	row, err := app.pcdRepository().ReadPcdDatabase(ctx, id)
	if err != nil {
		return gen.ProfileDatabase{}, profileDatabaseProblem(err)
	}
	return profileDatabaseBody(row), nil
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
	remoteCtx, cancel := context.WithTimeout(ctx, profiles.RemoteTimeout)
	defer cancel()
	token := valueOf(input.AccessToken)
	metrics.Secrets.Add(token)
	if _, err := pcd.Head(remoteCtx, pcd.Remote{URL: url, Token: token}, branch); err != nil {
		switch {
		case errors.Is(err, pcd.ErrAuthRequired):
			return gen.ProfileDatabase{}, problem(http.StatusUnprocessableEntity, "token_required", "The repository refused anonymous access. Enter an access token that can read it.")
		case errors.Is(err, pcd.ErrRefNotFound):
			return gen.ProfileDatabase{}, problem(http.StatusUnprocessableEntity, "invalid_repository", "The repository or branch was not found.")
		}
		return gen.ProfileDatabase{}, problem(http.StatusBadGateway, "repository_unavailable", "The repository could not be reached.")
	}
	spec := pcdstore.PcdLinkSpec{Name: name, ShortName: short, RepoURL: url, Branch: branch, Priority: valueOf(input.Priority),
		CheckInterval: valueOf(input.CheckIntervalMin), Token: token,
		AuthorName: strings.TrimSpace(valueOf(input.GitAuthorName)), AuthorEmail: strings.TrimSpace(valueOf(input.GitAuthorEmail))}
	if input.Strategy != nil {
		spec.Strategy = merge.Strategy(*input.Strategy)
	}
	if input.UpdatePolicy != nil {
		spec.Policy = pcddatabase.UpdatePolicy(*input.UpdatePolicy)
	}
	var id int64
	err := app.auditTransact(ctx, func(tx *store.Tx, audit *identity.AuditSink) error {
		var err error
		if id, err = app.pcdRepository().LinkPcdDatabaseTx(ctx, tx, spec); err != nil {
			return err
		}
		if _, err := app.store.Queue.InsertTx(ctx, tx.SQL, profiles.SyncArgs{DatabaseID: id, Trigger: string(pcdpull.TriggerLink)},
			&river.InsertOpts{UniqueOpts: profiles.SyncUnique()}); err != nil {
			return err
		}
		return audit.Record(identity.AuditRecord{Action: profiles.ProfileDatabaseTarget + ".linked", TargetType: profiles.ProfileDatabaseTarget,
			TargetID: fmt.Sprint(id), TargetName: name, Outcome: auditevent.OutcomeOk,
			Diff: map[string]any{"repoUrl": url, "branch": branch, "strategy": spec.Strategy, "updatePolicy": spec.Policy, "accessToken": token != ""}})
	})
	if ent.IsConstraintError(err) {
		return gen.ProfileDatabase{}, problem(http.StatusConflict, "conflict", "The name, short name or priority is already used by another profile database.")
	}
	if err != nil {
		return gen.ProfileDatabase{}, err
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
	err := app.auditTransact(ctx, func(tx *store.Tx, audit *identity.AuditSink) error {
		row, err := tx.Catalog.PcdDatabase.Get(ctx, id)
		if err != nil {
			return err
		}
		if err := app.pcdRepository().UpdatePcdSettingsTx(ctx, tx, id, settings); err != nil {
			return err
		}
		return audit.Record(identity.AuditRecord{Action: profiles.ProfileDatabaseTarget + ".updated", TargetType: profiles.ProfileDatabaseTarget,
			TargetID: fmt.Sprint(id), TargetName: row.Name, Outcome: auditevent.OutcomeOk, Diff: diff})
	})
	switch {
	case ent.IsConstraintError(err):
		return gen.ProfileDatabase{}, problem(http.StatusConflict, "conflict", "The priority is already used by another profile database.")
	case errors.Is(err, pcdstore.ErrPcdUnsupported):
		return gen.ProfileDatabase{}, problem(http.StatusConflict, "profile_database_unsupported", "This setting does not apply to this database: the Local database has no repository settings, and only a git database can be writable.")
	case err != nil:
		return gen.ProfileDatabase{}, profileDatabaseProblem(err)
	}
	return app.GetProfileDatabase(ctx, id)
}

func (app *App) PullProfileDatabase(ctx context.Context, id int64, input gen.ProfileDatabasePullInput) (gen.ProfileDatabase, error) {
	return app.queueProfileDatabaseJob(ctx, id, "pull_queued", profiles.SyncArgs{DatabaseID: id, Commit: valueOf(input.Commit), Trigger: string(pcdpull.TriggerManual)})
}

func (app *App) CheckProfileDatabase(ctx context.Context, id int64) (gen.ProfileDatabase, error) {
	return app.queueProfileDatabaseJob(ctx, id, "check_queued", profiles.SyncArgs{DatabaseID: id, Trigger: string(pcdpull.TriggerManual), CheckOnly: true})
}

func (app *App) queueProfileDatabaseJob(ctx context.Context, id int64, action string, args profiles.SyncArgs) (gen.ProfileDatabase, error) {
	err := app.auditTransact(ctx, func(tx *store.Tx, audit *identity.AuditSink) error {
		row, err := tx.Catalog.PcdDatabase.Get(ctx, id)
		if err != nil {
			return err
		}
		if row.Kind == pcddatabase.KindLocal || row.RepoURL == nil {
			return pcdstore.ErrPcdUnsupported
		}
		if _, err := app.store.Queue.InsertTx(ctx, tx.SQL, args, &river.InsertOpts{UniqueOpts: profiles.SyncUnique()}); err != nil {
			return err
		}
		diff := map[string]any{}
		if args.Commit != "" {
			diff["commit"] = args.Commit
		}
		return audit.Record(identity.AuditRecord{Action: profiles.ProfileDatabaseTarget + "." + action, TargetType: profiles.ProfileDatabaseTarget,
			TargetID: fmt.Sprint(id), TargetName: row.Name, Outcome: auditevent.OutcomeOk, Diff: diff})
	})
	switch {
	case errors.Is(err, pcdstore.ErrPcdUnsupported):
		return gen.ProfileDatabase{}, problem(http.StatusConflict, "profile_database_unsupported", "The Local database has no upstream to pull.")
	case err != nil:
		return gen.ProfileDatabase{}, profileDatabaseProblem(err)
	}
	return app.GetProfileDatabase(ctx, id)
}

const pcdPullsCursor = "pcd-pulls"

func (app *App) ListProfileDatabasePulls(ctx context.Context, id int64, params gen.ListProfileDatabasePullsParams) (gen.ProfileDatabasePullPage, error) {
	body := gen.ProfileDatabasePullPage{Items: []gen.ProfileDatabasePull{}, NextCursor: nullable.NewNullNullable[string]()}
	scope := fmt.Sprintf("%s:%d", pcdPullsCursor, id)
	before, err := pcdCursorPosition(params.Cursor, scope)
	if err != nil {
		return body, err
	}
	rows, next, err := app.pcdRepository().ListPcdPulls(ctx, id, before, pcdLimit(params.Limit))
	if err != nil {
		return body, profileDatabaseProblem(err)
	}
	for _, r := range rows {
		body.Items = append(body.Items, profilePullBody(r))
	}
	setPcdNextCursor(&body.NextCursor, scope, next)
	return body, nil
}

func profilePullBody(r *ent.PcdPull) gen.ProfileDatabasePull {
	s := r.Stats
	item := gen.ProfileDatabasePull{
		Id: r.ID, Trigger: gen.ProfileDatabasePullTrigger(r.Trigger), Status: gen.ProfileDatabasePullStatus(r.Status),
		StartedAt: r.StartedAt.UTC(), FromCommit: nullableOf(r.FromCommit), ToCommit: nullableOf(r.ToCommit),
		Added: s.Added, Changed: s.Changed, Removed: s.Removed, Detached: s.Detached, Unchanged: s.Unchanged, Conflicts: s.Conflicts,
		Renames: []struct {
			Journal bool                 `json:"journal"`
			Kind    gen.ProfileAggregate `json:"kind"`
			NewName string               `json:"newName"`
			OldName string               `json:"oldName"`
		}{},
		Notices: append([]string{}, s.Notices...),
		File:    optionalText(s.File), Error: optionalText(s.Error),
	}
	if r.FinishedAt != nil {
		item.FinishedAt = nullable.NewNullableWithValue(r.FinishedAt.UTC())
	} else {
		item.FinishedAt = nullable.NewNullNullable[time.Time]()
	}
	for _, rn := range s.Renames {
		item.Renames = append(item.Renames, struct {
			Journal bool                 `json:"journal"`
			Kind    gen.ProfileAggregate `json:"kind"`
			NewName string               `json:"newName"`
			OldName string               `json:"oldName"`
		}{Journal: rn.Journal, Kind: gen.ProfileAggregate(rn.Kind), NewName: rn.NewName, OldName: rn.OldName})
	}
	return item
}

func optionalText(s string) nullable.Nullable[string] {
	if s == "" {
		return nullable.NewNullNullable[string]()
	}
	return nullable.NewNullableWithValue(s)
}

const pcdEventsCursor = "pcd-events"

func (app *App) ListProfileDatabaseEvents(ctx context.Context, id int64, params gen.ListProfileDatabaseEventsParams) (gen.ProfileDatabaseEventPage, error) {
	body := gen.ProfileDatabaseEventPage{Items: []gen.ProfileDatabaseEvent{}, NextCursor: nullable.NewNullNullable[string]()}
	entity := valueOf(params.EntityId)
	scope := fmt.Sprintf("%s:%d:%d", pcdEventsCursor, id, entity)
	before, err := pcdCursorPosition(params.Cursor, scope)
	if err != nil {
		return body, err
	}
	rows, next, err := app.pcdRepository().ListPcdEvents(ctx, pcdstore.PcdEventFilter{DatabaseID: id, EntityID: entity, Before: before, Limit: pcdLimit(params.Limit)})
	if err != nil {
		return body, profileDatabaseProblem(err)
	}
	for _, r := range rows {
		detail := r.Detail
		if detail == nil {
			detail = map[string]any{}
		}
		body.Items = append(body.Items, gen.ProfileDatabaseEvent{Id: r.ID, Type: gen.ProfileDatabaseEventType(r.Type), At: r.At.UTC(),
			PullId: nullableOf(r.PullID), EntityId: nullableOf(r.EntityID), Detail: detail})
	}
	setPcdNextCursor(&body.NextCursor, scope, next)
	return body, nil
}

// UnlinkProfileDatabase deletes a database (PRF-013), moving its in-use
// entities to Local first when asked.
func (app *App) UnlinkProfileDatabase(ctx context.Context, id int64, moveInUse bool) (gen.ProfileDatabaseUnlinkResult, error) {
	var result pcdstore.PcdUnlinkResult
	err := app.auditTransact(ctx, func(tx *store.Tx, audit *identity.AuditSink) error {
		var err error
		if result, err = app.pcdRepository().UnlinkPcdDatabaseTx(ctx, tx, id, moveInUse); err != nil {
			return err
		}
		moved := make([]map[string]any, len(result.Moved))
		for i, m := range result.Moved {
			moved[i] = map[string]any{"from": m.From, "to": m.To, "name": m.Name}
		}
		return audit.Record(identity.AuditRecord{Action: profiles.ProfileDatabaseTarget + ".unlinked", TargetType: profiles.ProfileDatabaseTarget,
			TargetID: fmt.Sprint(id), TargetName: result.Name, Outcome: auditevent.OutcomeOk, Diff: map[string]any{"moved": moved}})
	})
	var inUse *pcdstore.ErrPcdDatabaseInUse
	switch {
	case errors.As(err, &inUse):
		return gen.ProfileDatabaseUnlinkResult{}, problem(http.StatusConflict, "profile_database_in_use",
			"The database is in use: "+strings.Join(inUse.Referrers, "; ")+". Move the in-use profiles to Local to unlink it.")
	case errors.Is(err, pcdstore.ErrPcdUnsupported):
		return gen.ProfileDatabaseUnlinkResult{}, problem(http.StatusConflict, "profile_database_unsupported", "The Local database cannot be unlinked.")
	case err != nil:
		return gen.ProfileDatabaseUnlinkResult{}, profileDatabaseProblem(err)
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
