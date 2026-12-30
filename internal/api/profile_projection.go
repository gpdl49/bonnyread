package api

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	stdmaps "maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/domain/evaluation"
	"github.com/gpdl49/bonnyread/internal/domain/evaluation/cond"
	"github.com/gpdl49/bonnyread/internal/domain/evaluation/evaluate"
	"github.com/gpdl49/bonnyread/internal/domain/profiles"
	"github.com/gpdl49/bonnyread/internal/domain/profiles/merge"
	"github.com/gpdl49/bonnyread/internal/domain/profiles/pcd"
	"github.com/gpdl49/bonnyread/internal/domain/profiles/pcdstore"
	"github.com/gpdl49/bonnyread/internal/domain/profiles/validate"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/delayprofile"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/mediasettings"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/pcdentity"
	"github.com/gpdl49/bonnyread/internal/platform/store/model"
	"github.com/oapi-codegen/nullable"
)

func ParseDoc(doc map[string]json.RawMessage) (map[string]merge.Value, error) {
	candidate := make(map[string]merge.Value, len(doc))
	var fields []FieldError
	for _, path := range slices.Sorted(stdmaps.Keys(doc)) {
		v, err := merge.ParseValue(doc[path])
		if err != nil {
			fields = append(fields, FieldError{Pointer: "/doc/" + PointerToken(path), Code: "value_type", Message: "The value is not valid JSON."})
			continue
		}
		candidate[path] = v
	}
	if len(fields) > 0 {
		return nil, InvalidProfileEntity(fields)
	}
	return candidate, nil
}

func ProfileEntityBody(state pcdstore.PcdEntityState) (gen.ProfileEntity, error) {
	if state.Origin == pcdentity.OriginUpstream && !state.UpstreamPresent {
		return gen.ProfileEntity{}, profileTransportProblem(http.StatusConflict, "profile_entity_unsupported",
			"Upstream removed this entity; it is no longer served.")
	}
	base := state.Upstream
	if state.Create != nil {
		base = state.Create.Doc
	}
	merged, err := merge.Merge(base, state.Patches, state.Strategy)
	if err != nil {
		return gen.ProfileEntity{}, err
	}
	body := gen.ProfileEntity{
		Id: state.ID, DatabaseId: state.DatabaseID, Kind: gen.ProfileAggregate(state.Kind), Name: state.Name,
		Origin: gen.ProfileEntityOrigin(state.Origin), Revision: state.Revision,
		Strategy: gen.ProfileEntityStrategy(state.Strategy), Writable: state.Writable,
		Deleted:   new(state.Delete != nil && state.Delete.Patch.State != merge.StatePending),
		Effective: make(map[string]any, len(merged.Effective)),
		Patches:   make([]gen.ProfilePatch, 0, len(state.Patches)+2),
	}
	for _, entry := range []*pcdstore.PcdEntityPatch{state.Create, state.Delete} {
		if entry != nil {
			body.Patches = append(body.Patches, PatchBody(entry.Patch))
		}
	}
	paths := map[string]*gen.ProfileEntityPath{}
	at := func(path string) *gen.ProfileEntityPath {
		if p, ok := paths[path]; ok {
			return p
		}
		p := &gen.ProfileEntityPath{Path: path, State: gen.ProfileEntityPathStateClean}
		paths[path] = p
		return p
	}
	for path, v := range state.Upstream {
		at(path).Upstream = JSONValue(v)
	}
	for path, v := range merged.Effective {
		body.Effective[path] = JSONValue(v)
		at(path).Effective = JSONValue(v)
	}
	for _, p := range state.Patches {
		patch := PatchBody(p)
		body.Patches = append(body.Patches, patch)
		entry := at(p.Path)
		if p.Layer == merge.LayerDraft {
			entry.Draft = &patch
		} else {
			entry.Local = &patch
		}
		switch {
		case p.State == merge.StatePending:
			entry.State = gen.ProfileEntityPathStatePending
		case entry.State == gen.ProfileEntityPathStateClean && p.State == merge.StateActive:
			entry.State = gen.ProfileEntityPathStateOverridden
		}
	}
	body.Paths = make([]gen.ProfileEntityPath, 0, len(paths))
	for _, path := range slices.Sorted(stdmaps.Keys(paths)) {
		body.Paths = append(body.Paths, *paths[path])
	}
	return body, nil
}

func PatchBody(p merge.Patch) gen.ProfilePatch {
	body := gen.ProfilePatch{
		Layer: gen.ProfilePatchLayer(p.Layer), Op: gen.ProfilePatchOp(p.Op), Path: p.Path, State: gen.ProfilePatchState(p.State),
		Base: JSONValue(p.Base), Value: JSONValue(p.Value), PendingUpstream: JSONValue(p.PendingUpstream),
	}
	if p.Conflict != "" {
		conflict := gen.ProfilePatchConflict(p.Conflict)
		body.Conflict = &conflict
	}
	return body
}

// JsonValue returns the canonical JSON of a present value, which encodes
// verbatim (so JSON null stays null), and nil for an absent one, which
// omitempty drops.
func JSONValue(v merge.Value) any {
	if v.IsAbsent() {
		return nil
	}
	return json.RawMessage(v.JSON())
}

func ProfileEntityProblem(err error, pointer string) error {
	var problemErr *Problem
	var invalid *validate.Error
	switch {
	case errors.As(err, &problemErr):
		return err
	case ent.IsNotFound(err):
		return profileTransportProblem(http.StatusNotFound, "not_found", "Profile entity not found")
	case errors.Is(err, pcdstore.ErrPcdStaleRevision):
		return profileTransportProblem(http.StatusPreconditionFailed, "precondition_failed", "The profile entity changed. Reload it and try again.")
	case errors.Is(err, pcdstore.ErrPcdUnsupported):
		return profileTransportProblem(http.StatusConflict, "profile_entity_unsupported", "This profile entity cannot be changed this way.")
	case errors.As(err, new(*pcdstore.ErrPcdReferenced)):
		var referenced *pcdstore.ErrPcdReferenced
		errors.As(err, &referenced)
		return profileTransportProblem(http.StatusConflict, "profile_entity_in_use", referenced.Error())
	case errors.Is(err, merge.ErrStaleConflict):
		return profileTransportProblem(http.StatusConflict, "conflict_not_pending", "A selected path has no pending conflict. Reload the entity and try again.")
	case errors.As(err, &invalid):
		fields := make([]FieldError, len(invalid.Problems))
		for i, p := range invalid.Problems {
			fields[i] = FieldError{Pointer: pointer + PointerToken(p.Path), Code: string(p.Code), Message: p.Message}
		}
		return InvalidProfileEntity(fields)
	case errors.Is(err, merge.ErrInvalidPatch):
		// Merge messages name paths and operations, never values.
		return &Problem{Status: http.StatusUnprocessableEntity, Code: "invalid_profile_entity",
			Detail: strings.TrimPrefix(err.Error(), merge.ErrInvalidPatch.Error()+": ")}
	}
	return err
}

func InvalidProfileEntity(fields []FieldError) error {
	return &Problem{Status: http.StatusUnprocessableEntity, Code: "invalid_profile_entity",
		Detail: "The profile entity is not valid.", Errors: fields}
}

// PointerToken escapes a path as one JSON pointer token (RFC 6901).
func PointerToken(path string) string {
	return strings.NewReplacer("~", "~0", "/", "~1").Replace(path)
}

func ProfileDatabaseBody(r pcdstore.PcdDatabaseSummary) gen.ProfileDatabase {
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

func ProfilePullBody(r *ent.PcdPull) gen.ProfileDatabasePull {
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
		File:    OptionalText(s.File), Error: OptionalText(s.Error),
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

func OptionalText(s string) nullable.Nullable[string] {
	if s == "" {
		return nullable.NewNullNullable[string]()
	}
	return nullable.NewNullableWithValue(s)
}

func UpdatePreviewBody(p model.PcdUpdatePreview) gen.ProfileDatabaseUpdatePreview {
	body := gen.ProfileDatabaseUpdatePreview{Status: gen.ProfilePreviewReady, Commit: OptionalText(p.Commit), FromCommit: OptionalText(p.FromCommit),
		BuiltAt: nullable.NewNullableWithValue(p.BuiltAt.UTC()), Error: OptionalText(p.Error), Blocked: p.Blocked,
		Added: p.Stats.Added, Changed: p.Stats.Changed, Removed: p.Stats.Removed, Detached: p.Stats.Detached, Unchanged: p.Stats.Unchanged,
		Truncated: p.Truncated, Changes: []gen.ProfilePreviewChange{}, Conflicts: []gen.ProfilePreviewConflict{}, Profiles: []gen.ProfilePreviewSlots{}}
	for _, c := range p.Changes {
		change := gen.ProfilePreviewChange{EntityId: c.EntityID, Kind: gen.ProfileAggregate(c.Kind), Name: c.Name, OldName: OptionalText(c.OldName),
			Change: gen.ProfilePreviewChangeChange(c.Change), Fields: []gen.ProfilePreviewField{}}
		for _, f := range c.Fields {
			field := gen.ProfilePreviewField{Path: f.Path}
			if f.Before != nil {
				field.Before = RawValue(f.Before)
			}
			if f.After != nil {
				field.After = RawValue(f.After)
			}
			change.Fields = append(change.Fields, field)
		}
		body.Changes = append(body.Changes, change)
	}
	for _, c := range p.Conflicts {
		body.Conflicts = append(body.Conflicts, gen.ProfilePreviewConflict{EntityId: c.EntityID, Kind: gen.ProfileAggregate(c.Kind), Name: c.Name,
			Layer: c.Layer, Path: c.Path, Reason: OptionalText(c.Reason)})
	}
	for _, s := range p.Profiles {
		body.Profiles = append(body.Profiles, gen.ProfilePreviewSlots{ProfileId: s.ProfileID, Name: s.Name, MediaKind: s.MediaKind, EntityId: s.EntityID,
			Slots: s.Slots, BecomeMet: s.BecomeMet, BecomeUnmet: s.BecomeUnmet})
	}
	return body
}

// RawValue decodes a stored JSON value for the response.
func RawValue(raw json.RawMessage) any {
	var v any
	if err := json.Unmarshal(raw, &v); err != nil {
		return nil
	}
	return v
}

func PublishProblem(err error) error {
	var referenced *pcdstore.ErrPcdReferenced
	switch {
	case errors.Is(err, pcdstore.ErrPcdDraftsPending):
		return profileTransportProblem(http.StatusConflict, "drafts_pending", "A selected draft has a pending conflict. Resolve it, then publish.")
	case errors.Is(err, pcdstore.ErrPcdNoDrafts):
		return profileTransportProblem(http.StatusConflict, "no_drafts", "There are no drafts to publish.")
	case errors.Is(err, pcdstore.ErrPcdLocalReference):
		return profileTransportProblem(http.StatusConflict, "draft_references_local", "A draft references an entity that exists only locally. Create it as a draft too.")
	case errors.Is(err, pcdstore.ErrPcdUnsupported):
		return profileTransportProblem(http.StatusConflict, "profile_database_unsupported", "This database does not take drafts: it must be a writable git database.")
	case errors.Is(err, pcd.ErrNotPublishable):
		return profileTransportProblem(http.StatusUnprocessableEntity, "not_publishable", profiles.SafeGitError(err))
	case errors.Is(err, pcd.ErrReplayMismatch):
		return profileTransportProblem(http.StatusUnprocessableEntity, "publish_mismatch", profiles.SafeGitError(err))
	case errors.As(err, &referenced):
		return profileTransportProblem(http.StatusConflict, "profile_entity_in_use", referenced.Error())
	}
	return ProfileDatabaseProblem(err)
}

func QualityProfileBody(view profiles.QualityProfileView) gen.QualityProfile {
	row := view.Row

	body := gen.QualityProfile{
		Id: row.ID, Name: row.Name, Version: int(row.Version), Origin: gen.QualityProfileOrigin(row.Origin), ProfileEntityId: row.PcdEntityID,
		MediaKind: string(row.MediaKind), Family: gen.QualityProfileFamily(row.Family),
		Cutoff: row.Cutoff, UpgradesAllowed: row.UpgradesAllowed, MinFormatScore: row.MinCfScore,
		UpgradeUntilScore: row.UpgradeUntilScore, UpgradeScoreIncrement: row.UpgradeScoreIncrement,
		DelayProfileId: nullableOf(row.DelayProfileID),
		Items:          make([]gen.QualityProfileItem, 0, len(row.Items)), FormatScores: make([]gen.FormatScore, 0, len(view.Scores)),
		Slots: append(make([]string, 0, len(view.Slots)), view.Slots...), CreatedAt: row.CreatedAt, UpdatedAt: row.UpdatedAt,
	}
	if row.Description != "" {
		body.Description = &row.Description
	}
	if row.Language != "" {
		body.Language = &row.Language
	}
	for _, item := range row.Items {
		body.Items = append(body.Items, gen.QualityProfileItem{Name: item.Name, Qualities: slices.Clone(item.Qualities), Allowed: item.Allowed})
	}
	for _, score := range view.Scores {
		if score.Domain == "*" || score.Domain == "movie" {
			body.FormatScores = append(body.FormatScores, gen.FormatScore{FormatId: score.CustomFormatID, Score: score.Score})
		}
	}
	return body
}

func CustomFormatBody(view profiles.CustomFormatView) gen.CustomFormat {
	row := view.Row

	body := gen.CustomFormat{
		Id: row.ID, Name: row.Name, Version: int(row.Version), Origin: gen.CustomFormatOrigin(row.Origin), ProfileEntityId: row.PcdEntityID,
		IncludeInRename: row.IncludeInRename, CreatedAt: row.CreatedAt, UpdatedAt: row.UpdatedAt,
		Conditions: make([]gen.CustomFormatCondition, 0, len(view.Conditions)),
	}
	if row.Description != "" {
		body.Description = &row.Description
	}
	for _, c := range view.Conditions {
		item := gen.CustomFormatCondition{Name: c.Name, Type: gen.CustomFormatConditionType(c.Type), Negate: c.Negate,
			Required: c.Required, Min: c.Payload.Min, Max: c.Payload.Max}
		if len(c.Payload.Patterns) > 0 {
			item.Patterns = &c.Payload.Patterns
		}
		if len(c.Payload.Values) > 0 {
			item.Values = &c.Payload.Values
		}
		if c.Payload.Except {
			item.Except = &c.Payload.Except
		}
		body.Conditions = append(body.Conditions, item)
	}
	return body
}

func ConditionFromInput(input gen.CustomFormatCondition) cond.Condition {
	return cond.Condition{
		Name: input.Name, Type: cond.Type(input.Type), Negate: input.Negate, Required: input.Required,
		Patterns: valueOf(input.Patterns), Values: valueOf(input.Values), Except: valueOf(input.Except),
		Min: input.Min, Max: input.Max,
	}
}

func QualityProfileInput(input gen.QualityProfileInput) profiles.QualityProfileInput {
	scores := make([]evaluation.DraftScore, 0, len(input.FormatScores))
	for _, score := range input.FormatScores {
		scores = append(scores, evaluation.DraftScore{FormatID: score.FormatId, Score: score.Score})
	}
	return profiles.QualityProfileInput{Name: input.Name, Description: input.Description, Language: input.Language,
		Items: profileItems(input.Items), Cutoff: input.Cutoff, UpgradesAllowed: input.UpgradesAllowed,
		MinFormatScore: input.MinFormatScore, UpgradeUntilScore: input.UpgradeUntilScore,
		UpgradeScoreIncrement: input.UpgradeScoreIncrement, FormatScores: scores}
}

func CustomFormatInput(input gen.CustomFormatInput) profiles.CustomFormatInput {
	conditions := make([]cond.Condition, 0, len(input.Conditions))
	for _, condition := range input.Conditions {
		conditions = append(conditions, ConditionFromInput(condition))
	}
	return profiles.CustomFormatInput{Name: input.Name, Description: input.Description, IncludeInRename: input.IncludeInRename, Conditions: conditions}
}

func ProfileVersionMatches(ifMatch string) func(int) bool {
	return func(version int) bool { return ifMatch == NamingETag(version) }
}

func DelayProfileBody(view profiles.DelayProfileView) gen.DelayProfile {
	row := view.Row

	tags, appliesTo := append([]string{}, row.Tags...), append([]string{}, row.Slots...)
	return gen.DelayProfile{
		DdlDelaySeconds: row.DdlDelaySeconds, Tags: tags, AppliesToSlots: appliesTo,
		Id: row.ID, Name: row.Name, Version: int(row.Version), Slots: view.Slots, CreatedAt: row.CreatedAt, UpdatedAt: row.UpdatedAt,
		PreferredProtocol: gen.DelayProfilePreferredProtocol(row.PreferredProtocol), OnlyProtocol: new(row.OnlyProtocol),
		UsenetDelaySeconds: row.UsenetDelaySeconds, TorrentDelaySeconds: row.TorrentDelaySeconds,
		BypassIfHighestQuality: row.BypassIfHighestQuality, BypassIfAboveScore: row.BypassIfAboveScore,
		BypassMinScore: row.BypassMinScore,
	}
}

func DelayProfileInput(input gen.DelayProfileInput) profiles.DelayProfileInput {
	return profiles.DelayProfileInput{
		Name: input.Name, PreferredProtocol: delayprofile.PreferredProtocol(input.PreferredProtocol), OnlyProtocol: input.OnlyProtocol,
		UsenetDelaySeconds: input.UsenetDelaySeconds, TorrentDelaySeconds: input.TorrentDelaySeconds,
		BypassIfHighestQuality: input.BypassIfHighestQuality, BypassIfAboveScore: input.BypassIfAboveScore, BypassMinScore: input.BypassMinScore,
	}
}

func GrabDecisionBody(row *ent.GrabDecision) gen.GrabDecision {
	findings := make([]gen.EvaluationFinding, 0, len(row.Findings))
	for _, f := range row.Findings {
		finding := gen.EvaluationFinding{Stage: gen.EvaluationFindingStage(f.Stage), Code: f.Code, Outcome: gen.EvaluationFindingOutcome(f.Outcome)}
		if len(f.Params) > 0 {
			params := f.Params
			finding.Params = &params
		}
		findings = append(findings, finding)
	}
	codes := slices.Clone(row.Codes)
	if codes == nil {
		codes = []string{}
	}
	return gen.GrabDecision{
		Id: row.ID, ReleaseId: row.ReleaseKey, Title: row.Title, Protocol: gen.GrabDecisionProtocol(protocolOf(model.ReleaseProtocol(row.Protocol))),
		Source: gen.GrabDecisionSource(row.Source), Verdict: gen.GrabDecisionVerdict(row.Verdict), Codes: codes,
		Findings: findings, Quality: row.Quality, Score: row.Score, Until: row.Until, DownloadId: row.DownloadID,
		CreatedAt: row.CreatedAt.UTC(),
	}
}

func QualitySizeBody(id string, def evaluate.SizeDefinition) gen.QualitySize {
	maximum := nullable.NewNullNullable[float64]()
	if def.Max != nil {
		maximum = nullable.NewNullableWithValue(*def.Max)
	}
	return gen.QualitySize{QualityId: id, MinMbPerMinute: def.Min, PreferredMbPerMinute: def.Preferred, MaxMbPerMinute: maximum}
}

func MediaSettingsBody(kind mediasettings.MediaKind, row *ent.MediaSettings) gen.MediaSettings {
	body := gen.MediaSettings{MediaKind: gen.LibraryMediaKind(kind), PropersRepacks: gen.PreferAndUpgrade}
	if kind == mediasettings.MediaKindMovie {
		body.MovieAvailabilityDelayDays = new(0)
		if row != nil {
			body.MovieAvailabilityDelayDays = &row.MovieAvailabilityDelayDays
		}
	}
	if row == nil {
		return body
	}
	for api, stored := range propersByAPI {
		if stored == row.PropersRepacks {
			body.PropersRepacks = api
		}
	}
	body.Version = int(row.Version)
	return body
}

func TVDelaySlotBody(definition *ent.SlotDefinition, profile *ent.DelayProfile) gen.TVDelaySlot {
	item := gen.TVDelaySlot{SlotDefinitionId: definition.ID, Slot: definition.Name,
		DelayProfileId: nullable.NewNullNullable[int64](), DelayProfileName: nullable.NewNullNullable[string]()}
	if profile != nil {
		item.DelayProfileId, item.DelayProfileName = nullable.NewNullableWithValue(profile.ID), nullable.NewNullableWithValue(profile.Name)
	}
	return item
}

// PCD listings over HTTP (07-profiles PRF-044, PRF-107). Lists are
// cursor-paged by id ascending (API-024). A cursor names its list, its
// database and its kind set, so reusing it with any other returns 400
// cursor_mismatch (API-025). The profile resource is unscoped (IAM-062):
// the route authoriser's profile:read check admits the caller to every
// database, and an API key's cap applies there.
//
// Listings return identity, configuration, counts and, for conflicts, the
// three values PRF-044 requires. They never return upstream documents,
// patch authors (user identities are the user resource's, not profile's),
// name folds or the local_only flag. Reads are not audited (IAM-091).

const (
	pcdDatabasesCursor = "pcd-databases"
	pcdEntitiesCursor  = "pcd-entities"
	pcdConflictsCursor = "pcd-conflicts"
)

func ListProfileDatabases(ctx context.Context, repo *pcdstore.Repository, params gen.ListProfileDatabasesParams) (gen.ProfileDatabasePage, error) {
	body := gen.ProfileDatabasePage{Items: []gen.ProfileDatabase{}, NextCursor: nullable.NewNullNullable[string]()}
	scope := pcdDatabasesCursor
	after, err := PcdCursorPosition(params.Cursor, scope)
	if err != nil {
		return body, err
	}
	rows, next, err := repo.ListPcdDatabases(ctx, after, PcdLimit(params.Limit))
	if err != nil {
		return body, err
	}
	for _, r := range rows {
		body.Items = append(body.Items, ProfileDatabaseBody(r))
	}
	SetPcdNextCursor(&body.NextCursor, scope, next)
	return body, nil
}

func ListProfileDatabaseEntities(ctx context.Context, repo *pcdstore.Repository, databaseID int64, params gen.ListProfileDatabaseEntitiesParams) (gen.ProfileEntitySummaryPage, error) {
	body := gen.ProfileEntitySummaryPage{Items: []gen.ProfileEntitySummary{}, NextCursor: nullable.NewNullNullable[string]()}
	filter, scope, err := pcdListFilter(pcdEntitiesCursor, databaseID, params.Kind, params.Cursor, params.Limit)
	if err != nil {
		return body, err
	}
	rows, next, err := repo.ListPcdEntities(ctx, filter)
	if err != nil {
		return body, ProfileDatabaseProblem(err)
	}
	for _, r := range rows {
		body.Items = append(body.Items, gen.ProfileEntitySummary{
			Id: r.ID, DatabaseId: r.DatabaseID, Kind: gen.ProfileAggregate(r.Kind), Name: r.Name,
			Origin: gen.ProfileEntitySummaryOrigin(r.Origin), UpstreamPresent: r.UpstreamPresent, Revision: r.Revision,
			OverriddenPaths: r.OverriddenPaths, PendingConflicts: r.PendingConflicts, DraftPatches: r.DraftPatches,
		})
	}
	SetPcdNextCursor(&body.NextCursor, scope, next)
	return body, nil
}

func ListProfileDatabaseConflicts(ctx context.Context, repo *pcdstore.Repository, databaseID int64, params gen.ListProfileDatabaseConflictsParams) (gen.ProfileConflictPage, error) {
	body := gen.ProfileConflictPage{Items: []gen.ProfileConflict{}, NextCursor: nullable.NewNullNullable[string]()}
	filter, scope, err := pcdListFilter(pcdConflictsCursor, databaseID, params.Kind, params.Cursor, params.Limit)
	if err != nil {
		return body, err
	}
	rows, next, err := repo.ListPcdConflicts(ctx, filter)
	if err != nil {
		return body, ProfileDatabaseProblem(err)
	}
	for _, r := range rows {
		item := gen.ProfileConflict{
			PatchId: r.PatchID, EntityId: r.EntityID, EntityKind: gen.ProfileAggregate(r.EntityKind),
			EntityName: r.EntityName, EntityRevision: r.EntityRevision,
			Layer: gen.ProfilePatchLayer(r.Patch.Layer), Op: gen.ProfileConflictOp(r.Patch.Op), Path: r.Patch.Path,
			Base: JSONValue(r.Patch.Base), Value: JSONValue(r.Patch.Value), PendingUpstream: JSONValue(r.Patch.PendingUpstream),
		}
		if r.Reason != "" {
			reason := gen.ProfileConflictConflict(r.Reason)
			item.Conflict = &reason
		}
		body.Items = append(body.Items, item)
	}
	SetPcdNextCursor(&body.NextCursor, scope, next)
	return body, nil
}

// pcdListFilter decodes the filters and cursor of a per-database list. The
// cursor scope is the list, the database and the sorted, deduplicated kind
// set, so the order or repetition of `kind` does not change it.
func pcdListFilter(list string, databaseID int64, kinds *gen.ProfileAggregateFilter, cursor *string, limit *int) (pcdstore.PcdListFilter, string, error) {
	filter := pcdstore.PcdListFilter{DatabaseID: databaseID, Limit: PcdLimit(limit)}
	var names []string
	if kinds != nil {
		for _, k := range *kinds {
			names = append(names, string(k))
		}
	}
	slices.Sort(names)
	names = slices.Compact(names)
	for _, k := range names {
		filter.Kinds = append(filter.Kinds, merge.Aggregate(k))
	}
	scope := fmt.Sprintf("%s/%d/%s", list, databaseID, strings.Join(names, ","))
	after, err := PcdCursorPosition(cursor, scope)
	filter.After = after
	return filter, scope, err
}

func PcdLimit(limit *int) int {
	n := valueOf(limit)
	if n < 1 || n > 500 {
		return 50
	}
	return n
}

// PcdCursorPosition returns the id a cursor resumes after, 0 for none. The
// problem never echoes the cursor.
func PcdCursorPosition(cursor *string, scope string) (int64, error) {
	if cursor == nil {
		return 0, nil
	}
	raw, err := base64.RawURLEncoding.DecodeString(*cursor)
	cut := strings.LastIndexByte(string(raw), '/')
	if err != nil || cut < 0 || string(raw[:cut]) != scope {
		return 0, pcdCursorMismatch()
	}
	after, err := strconv.ParseInt(string(raw[cut+1:]), 10, 64)
	if err != nil || after <= 0 || strconv.FormatInt(after, 10) != string(raw[cut+1:]) {
		return 0, pcdCursorMismatch()
	}
	return after, nil
}

func SetPcdNextCursor(target *nullable.Nullable[string], scope string, next int64) {
	if next > 0 {
		target.Set(base64.RawURLEncoding.EncodeToString([]byte(scope + "/" + strconv.FormatInt(next, 10))))
	}
}

func pcdCursorMismatch() error {
	return profileTransportProblem(http.StatusBadRequest, "cursor_mismatch", "Cursor does not match this list")
}

func ProfileDatabaseProblem(err error) error {
	if ent.IsNotFound(err) {
		return profileTransportProblem(http.StatusNotFound, "not_found", "Profile database not found")
	}
	return err
}

func profileTransportProblem(status int, code, detail string) error {
	return &Problem{Status: status, Code: code, Detail: detail}
}

func nullableOf[T any](v *T) nullable.Nullable[T] {
	if v == nil {
		return nullable.NewNullNullable[T]()
	}
	return nullable.NewNullableWithValue(*v)
}

func valueOf[T any](p *T) T {
	if p != nil {
		return *p
	}
	var zero T
	return zero
}

func protocolOf(protocol model.ReleaseProtocol) string {
	if protocol == model.ProtocolTorrent {
		return string(model.ProtocolTorrent)
	}
	return string(model.ProtocolUsenet)
}

var propersByAPI = map[gen.PropersRepacks]mediasettings.PropersRepacks{
	gen.PreferAndUpgrade: mediasettings.PropersRepacksPreferAndUpgrade,
	gen.DoNotUpgrade:     mediasettings.PropersRepacksDoNotUpgrade,
	gen.DoNotPrefer:      mediasettings.PropersRepacksDoNotPrefer,
}

func profileItems(items []gen.QualityProfileItem) []model.QualityProfileItem {
	out := make([]model.QualityProfileItem, 0, len(items))
	for _, item := range items {
		out = append(out, model.QualityProfileItem{Name: item.Name, Qualities: slices.Clone(item.Qualities), Allowed: item.Allowed})
	}
	return out
}
