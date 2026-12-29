package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/event"
)

// EventsChannel is the change-log doorbell (PLT-069, PLT-073).
const EventsChannel = "bonnyread_events"

// cursorSeqDigits is the width of the sequence part of a PostgreSQL cursor.
// A cursor of at most this many digits is a bare sequence number.
const cursorSeqDigits = 19

// ChangeCursor is a position in the change log (PLT-068). On SQLite, and for
// rows written before transaction IDs were recorded, TxID is zero and rows
// are ordered by Seq alone. On PostgreSQL rows are ordered by (TxID, Seq).
type ChangeCursor struct {
	TxID int64
	Seq  int64
}

// String is the opaque SSE event ID. It stays a decimal string so it keeps
// the API's Last-Event-ID pattern: a bare sequence when TxID is zero, or the
// transaction ID followed by the zero-padded 19-digit sequence.
func (c ChangeCursor) String() string {
	if c.TxID == 0 {
		return strconv.FormatInt(c.Seq, 10)
	}
	return fmt.Sprintf("%d%0*d", c.TxID, cursorSeqDigits, c.Seq)
}

// Before reports whether c sorts before other.
func (c ChangeCursor) Before(other ChangeCursor) bool {
	return c.TxID < other.TxID || c.TxID == other.TxID && c.Seq < other.Seq
}

// ParseChangeCursor decodes an SSE event ID written by ChangeCursor.String.
func ParseChangeCursor(value string) (ChangeCursor, error) {
	if value == "" {
		return ChangeCursor{}, errors.New("empty change-log cursor")
	}
	for _, r := range value {
		if r < '0' || r > '9' {
			return ChangeCursor{}, errors.New("change-log cursor must be decimal")
		}
	}
	if len(value) <= cursorSeqDigits {
		seq, err := strconv.ParseInt(value, 10, 64)
		if err != nil {
			return ChangeCursor{}, err
		}
		return ChangeCursor{Seq: seq}, nil
	}
	split := len(value) - cursorSeqDigits
	txid, err := strconv.ParseInt(value[:split], 10, 64)
	if err != nil {
		return ChangeCursor{}, err
	}
	seq, err := strconv.ParseInt(value[split:], 10, 64)
	if err != nil {
		return ChangeCursor{}, err
	}
	if txid == 0 {
		return ChangeCursor{}, errors.New("change-log cursor has a zero transaction")
	}
	return ChangeCursor{TxID: txid, Seq: seq}, nil
}

// Audience is the ACL metadata of a change (PLT-067, IAM-064). The SSE hub
// still filters every change through the authoriser before sending.
type Audience struct {
	Permission string   `json:"permission"`
	Kind       string   `json:"kind,omitempty"`
	Library    string   `json:"library,omitempty"`
	OwnerIDs   []string `json:"owner_ids,omitempty"`
}

// ChangeRow is one delivered change-log row.
type ChangeRow struct {
	Cursor     ChangeCursor
	Type       string
	Topic      string
	Data       json.RawMessage
	Audience   *Audience
	OriginNode string
	CreatedAt  time.Time
}

// pgWatermark is the PostgreSQL delivery watermark: every transaction below
// it has committed or aborted (PLT-068).
const pgWatermark = "pg_snapshot_xmin(pg_current_snapshot())::text::bigint"

// ReadChangeLog returns up to limit rows after the cursor in delivery order.
// On PostgreSQL it returns only rows whose transaction is below the snapshot
// watermark, so a later reader cannot skip a row that commits out of order.
func ReadChangeLog(ctx context.Context, db *sql.DB, after ChangeCursor, limit int) ([]ChangeRow, error) {
	if limit < 1 {
		return nil, nil
	}
	const columns = "id, coalesce(txid, 0), type, topic, data, audience, origin_node, created_at FROM events"
	var rows *sql.Rows
	var err error
	if IsPostgresDB(db) {
		if after.TxID == 0 {
			// Legacy rows without a transaction ID sort first.
			rows, err = db.QueryContext(ctx, `SELECT `+columns+`
				WHERE (txid IS NULL AND id > $1 OR txid IS NOT NULL AND txid < `+pgWatermark+`)
				ORDER BY coalesce(txid, 0), id LIMIT $2`, after.Seq, limit)
		} else {
			rows, err = db.QueryContext(ctx, `SELECT `+columns+`
				WHERE txid < `+pgWatermark+` AND (txid > $1 OR txid = $1 AND id > $2)
				ORDER BY txid, id LIMIT $3`, after.TxID, after.Seq, limit)
		}
	} else {
		rows, err = db.QueryContext(ctx, `SELECT `+columns+` WHERE id > ? ORDER BY id LIMIT ?`, after.Seq, limit)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var changes []ChangeRow
	for rows.Next() {
		var change ChangeRow
		var data, audience []byte
		if err := rows.Scan(&change.Cursor.Seq, &change.Cursor.TxID, &change.Type, &change.Topic, &data, &audience,
			&change.OriginNode, &change.CreatedAt); err != nil {
			return nil, err
		}
		change.Data = json.RawMessage(data)
		if len(audience) > 0 && string(audience) != "null" {
			change.Audience = new(Audience)
			if err := json.Unmarshal(audience, change.Audience); err != nil {
				return nil, fmt.Errorf("decode change-log audience: %w", err)
			}
		}
		changes = append(changes, change)
	}
	return changes, rows.Err()
}

// ChangeLogBounds returns the oldest retained sequence and the newest
// deliverable cursor. A new stream starts at newest, so it cannot skip a
// row that is still held back by an open transaction.
func ChangeLogBounds(ctx context.Context, db *sql.DB) (oldest int64, newest ChangeCursor, err error) {
	if err = db.QueryRowContext(ctx, "SELECT coalesce(MIN(id), 0) FROM events").Scan(&oldest); err != nil {
		return 0, ChangeCursor{}, err
	}
	query := "SELECT 0, coalesce(MAX(id), 0) FROM events"
	if IsPostgresDB(db) {
		query = `SELECT coalesce(txid, 0), id FROM events
			WHERE txid IS NULL OR txid < ` + pgWatermark + `
			ORDER BY coalesce(txid, 0) DESC, id DESC LIMIT 1`
	}
	err = db.QueryRowContext(ctx, query).Scan(&newest.TxID, &newest.Seq)
	if errors.Is(err, sql.ErrNoRows) {
		err = nil
	}
	return oldest, newest, err
}

// ResolveChangeCursor maps a bare sequence on PostgreSQL to the cursor of that
// row, so a client resuming with an ID written before transaction IDs were
// recorded, or by an older node, continues from that row. Unknown rows keep a
// zero transaction ID, which replays rather than skips.
func ResolveChangeCursor(ctx context.Context, db *sql.DB, cursor ChangeCursor) (ChangeCursor, error) {
	if cursor.TxID != 0 || !IsPostgresDB(db) {
		return cursor, nil
	}
	var txid int64
	err := db.QueryRowContext(ctx, "SELECT coalesce(txid, 0) FROM events WHERE id = $1", cursor.Seq).Scan(&txid)
	if errors.Is(err, sql.ErrNoRows) {
		return cursor, nil
	}
	cursor.TxID = txid
	return cursor, err
}

// ChangeLogLag measures the delivery lag of this store.
func (s *Store) ChangeLogLag(ctx context.Context) (time.Duration, error) {
	return ChangeLogLag(ctx, s.State.DB)
}

// ChangeLogLag returns the age of the oldest committed change-log row that
// readers cannot deliver yet because an older transaction is still open
// (PLT-069). SQLite has a single writer and no such rows.
func ChangeLogLag(ctx context.Context, db *sql.DB) (time.Duration, error) {
	if !IsPostgresDB(db) {
		return 0, nil
	}
	var seconds sql.NullFloat64
	err := db.QueryRowContext(ctx, `SELECT extract(epoch FROM clock_timestamp() - min(created_at))::float8
		FROM events WHERE txid >= `+pgWatermark).Scan(&seconds)
	if err != nil || !seconds.Valid || seconds.Float64 < 0 {
		return 0, err
	}
	return time.Duration(seconds.Float64 * float64(time.Second)), nil
}

// PruneChangeLog removes SSE change-log rows that are safe to drop (PLT-070).
func PruneChangeLog(ctx context.Context, catalog *ent.Client, db *sql.DB, now time.Time, minAge time.Duration, keepNewest int) (int, error) {
	if keepNewest < 1 {
		return 0, nil
	}
	row := db.QueryRowContext(ctx, "SELECT coalesce(MAX(id), 0) FROM events")
	var newest int64
	if err := row.Scan(&newest); err != nil {
		return 0, err
	}
	cutoffID := newest - int64(keepNewest)
	if cutoffID <= 0 {
		return 0, nil
	}
	before := now.Add(-minAge)
	return catalog.Event.Delete().
		Where(event.IDLTE(int(cutoffID)), event.CreatedAtLT(before)).
		Exec(ctx)
}

// ReadEvents returns rows for the legacy integer sequence stream.
func (s *Store) ReadEvents(ctx context.Context, after int64, limit int) ([]*ent.Event, error) {
	return s.Catalog.Event.Query().Where(event.IDGT(int(after))).Order(ent.Asc("id")).Limit(limit).All(ctx)
}

// EventBounds returns the legacy integer sequence bounds.
func (s *Store) EventBounds(ctx context.Context) (int64, int64, error) {
	var oldest, newest int64
	err := s.State.DB.QueryRowContext(ctx, "SELECT coalesce(MIN(id),0), coalesce(MAX(id),0) FROM events").Scan(&oldest, &newest)
	return oldest, newest, err
}
