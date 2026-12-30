package managed

import (
	"context"
	"slices"
	"strings"
	"time"

	"github.com/gpdl49/bonnyread/internal/domain/acquisition/cardigann/definitions"
	"github.com/gpdl49/bonnyread/internal/platform/health"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/definition"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/definitionfeed"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/indexer"
)

const (
	// definitionNoticeAge is how long a "definition changed" notice stays.
	definitionNoticeAge = 7 * 24 * time.Hour
	// maxInvalidListed bounds the files one feed warning names.
	maxInvalidListed = 20
)

// definitionHealthCheck reports definition feeds that fail to update, files
// that failed validation, and indexers whose definition is invalid, removed
// or recently changed (ACQ-048, ACQ-051, ACQ-053, ACQ-110).
type definitionHealthCheck struct{ app *Service }

func (definitionHealthCheck) ID() string              { return "definitions" }
func (definitionHealthCheck) Scope() health.Scope     { return health.ScopeCluster }
func (definitionHealthCheck) Interval() time.Duration { return 15 * time.Minute }
func (definitionHealthCheck) Triggers() []string {
	return []string{"acquisition.definitions_updated", "indexer.changed"}
}

func (check definitionHealthCheck) Run(ctx context.Context) ([]health.Issue, error) {
	catalog := check.app.store.Catalog
	feeds, err := catalog.DefinitionFeed.Query().
		Where(definitionfeed.EnabledEQ(true), definitionfeed.KindEQ(definitionfeed.KindCardigann)).
		Order(ent.Asc(definitionfeed.FieldPrecedence), ent.Asc(definitionfeed.FieldID)).WithActiveSet().All(ctx)
	if err != nil {
		return nil, err
	}
	indexers, err := catalog.Indexer.Query().Where(indexer.DriverEQ(indexer.DriverCardigann)).WithState().All(ctx)
	if err != nil {
		return nil, err
	}
	var issues []health.Issue
	invalid := map[string]string{} // definition id to its error codes
	active := false
	for _, f := range feeds {
		if f.LastError != "" {
			issues = append(issues, health.Issue{Code: "definition_feed_failing", Severity: health.SeverityWarning,
				Subject: f.ID, Args: map[string]any{"feed": f.ID, "error": f.LastError}})
		}
		set := f.Edges.ActiveSet
		if set == nil {
			continue
		}
		active = true
		var listed []string
		for _, result := range set.Report.Issues {
			if result.Valid {
				continue
			}
			codes := strings.Join(result.Errors, ",")
			listed = append(listed, result.DefID+": "+codes)
			if _, ok := invalid[result.DefID]; !ok {
				invalid[result.DefID] = codes
			}
		}
		if len(listed) > 0 {
			slices.Sort(listed)
			issues = append(issues, health.Issue{Code: "definition_files_invalid", Severity: health.SeverityWarning,
				Subject: f.ID, Args: map[string]any{"feed": f.ID, "count": len(listed),
					"definitions": listed[:min(len(listed), maxInvalidListed)]}})
		}
	}
	present, err := definitions.ActiveIDs(ctx, catalog)
	if err != nil {
		return nil, err
	}
	now := time.Now()
	for _, row := range indexers {
		args := map[string]any{"indexerId": row.ID, "definitionId": row.DefinitionID}
		if state := row.Edges.State; state != nil && state.DefinitionChangedAt != nil && now.Sub(*state.DefinitionChangedAt) < definitionNoticeAge {
			issues = append(issues, health.Issue{Code: "indexer_definition_changed", Severity: health.SeverityInfo,
				Subject: row.ID, Args: args})
		}
		if row.DefinitionPin != "" || !active {
			continue
		}
		if !present[row.DefinitionID] {
			issues = append(issues, health.Issue{Code: "indexer_definition_removed", Severity: health.SeverityWarning,
				Subject: row.ID, Args: args})
			continue
		}
		codes, ok := invalid[row.DefinitionID]
		if !ok {
			continue
		}
		// Another feed may still have a valid active body.
		usable := false
		for _, f := range feeds {
			if f.ActiveSetID == nil {
				continue
			}
			found, err := catalog.Definition.Query().Where(definition.SetIDEQ(*f.ActiveSetID),
				definition.DefIDEQ(row.DefinitionID), definition.ValidEQ(true)).Exist(ctx)
			if err != nil {
				return nil, err
			}
			usable = usable || found
		}
		if !usable {
			args["error"] = codes
			issues = append(issues, health.Issue{Code: "indexer_definition_invalid", Severity: health.SeverityWarning,
				Subject: row.ID, Args: args})
		}
	}
	return issues, nil
}

func (app *Service) DefinitionHealth() health.Check { return definitionHealthCheck{app: app} }
