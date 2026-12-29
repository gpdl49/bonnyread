package api

import (
	"context"
	"encoding/json"
	"strconv"

	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
)

// ListHealthIssues projects active checks into the existing API response.
func ListHealthIssues(ctx context.Context, active func(context.Context) ([]*ent.HealthIssue, error)) (gen.HealthIssueList, error) {
	list := gen.HealthIssueList{Issues: []gen.HealthIssue{}}
	if active == nil {
		return list, nil
	}
	rows, err := active(ctx)
	if err != nil {
		return list, err
	}
	for _, row := range rows {
		issue := gen.HealthIssue{
			Id: strconv.Itoa(row.ID), CheckId: row.CheckID, Code: row.Code, Subject: row.Subject,
			Severity: gen.HealthSeverity(row.Severity), Args: map[string]any{},
			FirstSeen: row.FirstSeen.UTC(), LastSeen: row.LastSeen.UTC(),
		}
		if row.NodeID != "" {
			issue.NodeId = &row.NodeID
		}
		if row.DocsURL != "" {
			issue.DocsUrl = &row.DocsURL
		}
		if len(row.Args) > 0 {
			if err := json.Unmarshal(row.Args, &issue.Args); err != nil {
				return list, err
			}
		}
		list.Issues = append(list.Issues, issue)
	}
	return list, nil
}
