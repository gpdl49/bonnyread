// Package jobs projects River jobs onto the public job resource.
package jobs

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"time"

	"github.com/gpdl49/bonnyread/internal/platform/metrics"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/riverqueue/river/rivertype"
)

// Predicate applies the caller's authorization before any paging or count.
type Predicate struct {
	SQL  string
	Args []any
}

type Filter struct {
	State, Type, TargetID, CreatedBy string
}

type Row struct {
	MayCancel bool
	*rivertype.JobRow
	Type, TargetID, CreatedBy, Permission, Placement, Root string
	SortTime                                               string
}

type Page struct {
	Items      []Row
	NextCursor *string
	TotalCount *int
}

var ErrCursor = errors.New("cursor does not match this job list")

// These JSON paths are used internally to find and authorize targets.
// The worker's args and metadata are never serialized into a Job response.
const projection = `WITH jobs AS (
	SELECT j.id, j.kind, j.created_at,
	CASE
		WHEN j.kind = 'first_live' THEN coalesce(j.args ->> 'action', j.kind)
		ELSE j.kind
	END AS job_type,
	coalesce(CAST(CASE j.kind
		WHEN 'first_live' THEN j.args ->> 'target'
		WHEN 'request_fulfil' THEN j.args ->> 'requestId'
		WHEN 'tv_pack_submission' THEN j.args ->> 'grabId'
		WHEN 'tv_pack_import' THEN j.args ->> 'grabId'
		WHEN 'library_scan' THEN j.args ->> 'rootId'
		WHEN 'health.run' THEN j.args ->> 'checkId'
		WHEN 'indexer_rss' THEN j.args ->> 'id'
		WHEN 'indexer_caps' THEN j.args ->> 'id'
		WHEN 'mapping_dataset_update' THEN j.args ->> 'dataset'
		WHEN 'definitions_update' THEN j.args ->> 'feed'
		ELSE j.metadata ->> 'job_target_id'
	END AS TEXT), '') AS target_id,
	coalesce(j.metadata ->> 'job_creator',
		CASE
			WHEN j.kind = 'request_fulfil' THEN coalesce(j.metadata ->> 'retriedBy',
				(SELECT i.decided_by FROM intents i WHERE CAST(i.id AS TEXT) = j.args ->> 'requestId'))
			WHEN j.kind = 'first_live' AND j.args ->> 'action' = 'tv_season_search' THEN j.args ->> 'requester'
		END, '') AS creator,
	coalesce(j.metadata ->> 'job_permission',
		CASE WHEN j.kind = 'first_live' AND j.args ->> 'action' = 'tv_season_search' THEN 'library:execute:search' END,
		'') AS permission,
	coalesce(CAST(j.args ->> 'itemId' AS TEXT), '') AS item_id,
	coalesce(j.args ->> 'tvSeasonPlacement', '') AS placement_id,
	coalesce(j.args ->> 'tvSeasonRoot', '') AS root_id,
	CASE j.state
		WHEN 'available' THEN 'queued'
		WHEN 'pending' THEN 'queued'
		WHEN 'retryable' THEN 'retrying'
		WHEN 'completed' THEN 'succeeded'
		WHEN 'discarded' THEN 'failed'
		ELSE CAST(j.state AS TEXT)
	END AS job_state
	FROM river_job j
)
`

func List(ctx context.Context, db *store.Store, tx *store.Tx, visible, cancel Predicate, filter Filter, principal, cursor string, limit int, count bool) (Page, error) {
	var result Page
	result.Items = []Row{}
	if limit == 0 {
		limit = 50
	}
	query := " FROM jobs WHERE (" + visible.SQL + ")"
	args := append([]any(nil), visible.Args...)
	for _, f := range []struct{ column, value string }{
		{"job_state", filter.State}, {"job_type", filter.Type},
		{"target_id", filter.TargetID}, {"creator", filter.CreatedBy},
	} {
		if f.value != "" {
			query += " AND " + f.column + " = ?"
			args = append(args, f.value)
		}
	}
	binding, err := json.Marshal([]any{"jobs", principal, query, args})
	if err != nil {
		return result, err
	}
	digest := sha256.Sum256(binding)
	scope := hex.EncodeToString(digest[:])
	var after struct {
		Scope, Time string
		ID          int64
	}
	if cursor != "" {
		raw, err := base64.RawURLEncoding.DecodeString(cursor)
		if err != nil || json.Unmarshal(raw, &after) != nil || after.Scope != scope || after.ID <= 0 || after.Time == "" {
			return result, ErrCursor
		}
	}
	if count {
		var total int
		if err := tx.SQL.QueryRowContext(ctx, store.Bind(tx.IsPostgres(), projection+"SELECT count(*)"+query), args...).Scan(&total); err != nil {
			return result, err
		}
		result.TotalCount = &total
	}
	if cursor != "" {
		timestamp := "?"
		if tx.IsPostgres() {
			timestamp = "CAST(? AS timestamptz)"
			if _, err := time.Parse(time.RFC3339Nano, after.Time); err != nil {
				return result, ErrCursor
			}
		}
		query += " AND (created_at, id) < (" + timestamp + ", ?)"
		args = append(args, after.Time, after.ID)
	}
	query += " ORDER BY created_at DESC, id DESC LIMIT ?"
	args = append(args, limit+1)
	result.Items, err = selectRows(ctx, db, tx, cancel, query, args)
	if err != nil {
		return result, err
	}
	if len(result.Items) > limit {
		result.Items = result.Items[:limit]
		last := result.Items[limit-1]
		after.Scope, after.Time, after.ID = scope, last.SortTime, last.ID
		raw, err := json.Marshal(after)
		if err != nil {
			return result, err
		}
		next := base64.RawURLEncoding.EncodeToString(raw)
		result.NextCursor = &next
	}
	return result, nil
}

func Get(ctx context.Context, db *store.Store, tx *store.Tx, visible, cancel Predicate, id int64) (Row, error) {
	rows, err := selectRows(ctx, db, tx, cancel, " FROM jobs WHERE id = ? AND ("+visible.SQL+")", append([]any{id}, visible.Args...))
	if err != nil {
		return Row{}, err
	}
	if len(rows) == 0 {
		return Row{}, rivertype.ErrNotFound
	}
	return rows[0], nil
}

func selectRows(ctx context.Context, db *store.Store, tx *store.Tx, cancel Predicate, query string, args []any) ([]Row, error) {
	const fields = "SELECT id, job_type, target_id, creator, permission, placement_id, root_id, CAST(created_at AS TEXT)"
	rows, err := tx.SQL.QueryContext(ctx, store.Bind(tx.IsPostgres(), projection+fields+", CASE WHEN ("+cancel.SQL+") THEN 1 ELSE 0 END"+query), append(append([]any(nil), cancel.Args...), args...)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	type record struct {
		id  int64
		row Row
	}
	var records []record
	for rows.Next() {
		var r record
		var mayCancel int
		if err := rows.Scan(&r.id, &r.row.Type, &r.row.TargetID, &r.row.CreatedBy, &r.row.Permission, &r.row.Placement, &r.row.Root, &r.row.SortTime, &mayCancel); err != nil {
			return nil, err
		}
		r.row.MayCancel = mayCancel != 0
		records = append(records, r)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	result := make([]Row, 0, len(records))
	for _, r := range records {
		job, err := db.Queue.JobGetTx(ctx, tx.SQL, r.id)
		if errors.Is(err, rivertype.ErrNotFound) {
			continue
		}
		if err != nil {
			return nil, err
		}
		r.row.JobRow = job
		if tx.IsPostgres() {
			r.row.SortTime = job.CreatedAt.Format(time.RFC3339Nano)
		}
		result = append(result, r.row)
	}
	return result, nil
}

func Finished(state rivertype.JobState) bool {
	switch state {
	case rivertype.JobStateCancelled, rivertype.JobStateCompleted, rivertype.JobStateDiscarded:
		return true
	default:
		return false
	}
}

func CancellationRequested(job *rivertype.JobRow) bool {
	var meta struct {
		At *time.Time `json:"cancel_attempted_at"`
	}
	return job.State == rivertype.JobStateRunning && json.Unmarshal(job.Metadata, &meta) == nil && meta.At != nil
}

func States(state rivertype.JobState) (logical, detail string) {
	switch state {
	case rivertype.JobStateAvailable, rivertype.JobStatePending:
		return "queued", "queued"
	case rivertype.JobStateScheduled:
		return "queued", "scheduled"
	case rivertype.JobStateRetryable:
		return "queued", "retrying"
	case rivertype.JobStateCompleted:
		return "succeeded", "succeeded"
	case rivertype.JobStateDiscarded:
		return "failed", "failed"
	default:
		return string(state), string(state)
	}
}

// Lock serializes cancellation with River finalization and the active attempt
// fence. SQLite already holds the immediate writer lock in Store.Transact.
func Lock(ctx context.Context, tx *store.Tx, id int64) error {
	if !tx.IsPostgres() {
		return nil
	}
	var locked int64
	err := tx.SQL.QueryRowContext(ctx, "SELECT id FROM river_job WHERE id = $1 FOR UPDATE", id).Scan(&locked)
	if errors.Is(err, sql.ErrNoRows) {
		return rivertype.ErrNotFound
	}
	return err
}

func ID(id int64) string { return strconv.FormatInt(id, 10) }

func LastError(job *rivertype.JobRow) string {
	if len(job.Errors) == 0 {
		return ""
	}
	return redactError(job.Errors[len(job.Errors)-1].Error)
}

func redactError(value string) string {
	return redactShapes(metrics.Secrets.String(strings.TrimSpace(value)))
}
