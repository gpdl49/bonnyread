package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"github.com/gpdl49/bonnyread/internal/health"
	"github.com/gpdl49/bonnyread/internal/metrics"
)

// HealthBackend lists active domain health issues (GET /api/v1/health).
type HealthBackend interface {
	AuthorizeHealth(context.Context, string) error
	ListHealthIssues(context.Context) ([]health.IssueView, error)
}

type healthIssueJSON struct {
	ID        int             `json:"id"`
	CheckID   string          `json:"checkId"`
	Subject   string          `json:"subject"`
	NodeID    *string         `json:"nodeId"`
	Severity  string          `json:"severity"`
	Code      string          `json:"code"`
	Args      json.RawMessage `json:"args,omitempty"`
	DocsURL   string          `json:"docsUrl,omitempty"`
	FirstSeen time.Time       `json:"firstSeen"`
	LastSeen  time.Time       `json:"lastSeen"`
}

func (s *server) listHealth(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	info, _ := ctx.Value(requestInfoKey).(requestInfo)
	token, err := s.authenticate(r)
	if err != nil {
		writeError(w, ctx, err)
		return
	}
	info.token = token
	backend, ok := s.backend.(HealthBackend)
	if !ok {
		writeError(w, ctx, &Problem{Status: 500, Code: "internal_error", Detail: "Health is unavailable."})
		return
	}
	if err := backend.AuthorizeHealth(ctx, token); err != nil {
		writeError(w, ctx, healthAuthProblem(err))
		return
	}
	issues, err := backend.ListHealthIssues(ctx)
	if err != nil {
		writeError(w, ctx, err)
		return
	}
	payload := struct {
		Issues []healthIssueJSON `json:"issues"`
	}{Issues: make([]healthIssueJSON, 0, len(issues))}
	for _, issue := range issues {
		args := issue.Args
		if args == nil {
			args = json.RawMessage(`{}`)
		}
		payload.Issues = append(payload.Issues, healthIssueJSON{
			ID: issue.ID, CheckID: issue.CheckID, Subject: issue.Subject, NodeID: issue.NodeID,
			Severity: issue.Severity, Code: issue.Code, Args: args, DocsURL: issue.DocsURL,
			FirstSeen: issue.FirstSeen.UTC(), LastSeen: issue.LastSeen.UTC(),
		})
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(payload)
}

func healthAuthProblem(err error) error {
	var denied metrics.PermissionError
	if errors.As(err, &denied) {
		return &Problem{Status: denied.Status, Code: denied.Code, Detail: denied.Detail}
	}
	return &Problem{Status: 401, Code: "unauthenticated", Detail: "A valid session is required."}
}