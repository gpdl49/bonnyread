package api

import (
	"context"
	"strconv"

	"github.com/gpdl49/bonnyread/internal/domain/downloads/workflow"
	"github.com/riverqueue/river/rivertype"

	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
)

func Response(status int, body any) (Reply, error) {
	raw, err := json.Marshal(body)
	return Reply{Status: status, Body: raw}, err
}

func Page(call Call, scope string, bodies []map[string]any) (Reply, error) {
	body, err := PageBody(call, scope, bodies)
	if err != nil {
		return Reply{}, err
	}
	return Response(http.StatusOK, body)
}

func PageBody(call Call, scope string, bodies []map[string]any) (map[string]any, error) {
	start, limit := 0, call.Limit
	if limit < 1 || limit > 500 {
		limit = 50
	}
	if call.Cursor != "" {
		raw, err := base64.RawURLEncoding.DecodeString(call.Cursor)
		key, id, ok := strings.Cut(string(raw), "\x00")
		if err != nil || !ok || key != scope {
			return nil, &Problem{Status: 400, Code: "cursor_mismatch", Detail: "Cursor does not match this list"}
		}
		start = slices.IndexFunc(bodies, func(body map[string]any) bool { return body["id"] == id }) + 1
		if start == 0 {
			return nil, &Problem{Status: 400, Code: "cursor_mismatch", Detail: "Cursor is no longer valid"}
		}
	}
	end := min(start+limit, len(bodies))
	var next any
	if end < len(bodies) {
		next = base64.RawURLEncoding.EncodeToString(fmt.Appendf(nil, "%s\x00%s", scope, bodies[end-1]["id"]))
	}
	return map[string]any{"items": bodies[start:end], "nextCursor": next}, nil
}

func AcceptedJob(job *rivertype.JobRow) (Reply, error) {
	reply, err := Response(202, JobBody(job))
	reply.Location = "/api/v1/jobs/" + strconv.FormatInt(job.ID, 10)
	return reply, err
}

func JobBody(job *rivertype.JobRow) map[string]any {
	var args workflow.Args
	_ = json.Unmarshal(job.EncodedArgs, &args)
	var metadata struct {
		Creator string `json:"job_creator"`
	}
	_ = json.Unmarshal(job.Metadata, &metadata)
	return map[string]any{
		"id": strconv.FormatInt(job.ID, 10), "type": args.Action, "state": workflow.JobState(job.State),
		"createdAt": job.CreatedAt.UTC(), "startedAt": job.AttemptedAt, "finishedAt": job.FinalizedAt, "createdBy": metadata.Creator,
		"target": map[string]string{"type": workflow.JobTargetKind(args), "id": args.Target}, "progress": map[string]any{},
	}
}

func JobOriginMetadata(ctx context.Context, permission, target string) []byte {
	creator := RequestPrincipal(ctx).UserID
	if creator == "" || permission == "" {
		return nil
	}
	raw, _ := json.Marshal(map[string]string{"job_creator": creator, "job_permission": permission, "job_target_id": target})
	return raw
}
