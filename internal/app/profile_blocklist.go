package app

import (
	"context"
	"encoding/base64"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/oapi-codegen/nullable"

	"github.com/gpdl49/bonnyread/internal/evaluation/evaluate"
	"github.com/gpdl49/bonnyread/internal/httpapi"
	"github.com/gpdl49/bonnyread/internal/httpapi/gen"
	"github.com/gpdl49/bonnyread/internal/store"
	"github.com/gpdl49/bonnyread/internal/store/ent"
	"github.com/gpdl49/bonnyread/internal/store/ent/blocklist"
	"github.com/gpdl49/bonnyread/internal/store/model"
)

// Blocklist (EVL-058, 07-profiles §3.8.1). A failed grab blocklists the
// release by its stable identity: (indexer, key) for managed and fixture
// results; (title, size) is a fallback only when both sides know the size.

// blockKey is the stable identity of a release.
type blockKey struct{ indexer, key string }

// identityOf maps a stored result ID to its identity. Managed results carry
// "managed:<indexer>:<key>"; fixture results are the fixture GUID.
func identityOf(resultID, indexerID string) blockKey {
	if raw, ok := strings.CutPrefix(resultID, "managed:"); ok {
		if id, key, found := strings.Cut(raw, ":"); found {
			return blockKey{id, key}
		}
	}
	if indexerID == "" {
		indexerID = IndexerID
	}
	return blockKey{indexerID, resultID}
}

type blockIndex struct {
	byKey   map[blockKey]*ent.Blocklist
	byTitle map[string][]*ent.Blocklist
}

func loadBlocklist(ctx context.Context, client *ent.Client, now time.Time) (*blockIndex, error) {
	rows, err := client.Blocklist.Query().Where(blocklist.Or(blocklist.ExpiresAtIsNil(), blocklist.ExpiresAtGT(now))).All(ctx)
	if err != nil {
		return nil, err
	}
	index := &blockIndex{byKey: map[blockKey]*ent.Blocklist{}, byTitle: map[string][]*ent.Blocklist{}}
	for _, row := range rows {
		index.byKey[blockKey{row.IndexerID, row.ReleaseKey}] = row
		if row.SizeBytes != nil {
			index.byTitle[strings.ToLower(row.Title)] = append(index.byTitle[strings.ToLower(row.Title)], row)
		}
	}
	return index, nil
}

func (b *blockIndex) lookup(r evaluate.Release) (evaluate.Block, bool) {
	if row, ok := b.byKey[identityOf(r.ID, r.IndexerID)]; ok {
		return evaluate.Block{ID: row.ID, Reason: row.Reason}, true
	}
	if r.Size > 0 {
		for _, row := range b.byTitle[strings.ToLower(r.Title)] {
			if *row.SizeBytes == r.Size {
				return evaluate.Block{ID: row.ID, Reason: row.Reason}, true
			}
		}
	}
	return evaluate.Block{}, false
}

// blocklistDownload records the release of a failed Download. It is
// idempotent per Download.
func blocklistDownload(ctx context.Context, tx *store.Tx, row *ent.Download, reason string, torrent ...bool) error {
	protocol := blocklist.ProtocolUsenet
	if len(torrent) > 0 && torrent[0] {
		protocol = blocklist.ProtocolTorrent
	}
	return blocklistRelease(ctx, tx, row, reason, protocol, false, time.Now())
}

// blocklistRelease records the release of a failed Download with the
// DLD-091 expiry for its protocol and privacy. It is idempotent per
// Download.
func blocklistRelease(ctx context.Context, tx *store.Tx, row *ent.Download, reason string, protocol blocklist.Protocol, public bool, now time.Time) error {
	exists, err := tx.Catalog.Blocklist.Query().Where(blocklist.DownloadIDEQ(row.ID)).Exist(ctx)
	if err != nil || exists {
		return err
	}
	identity := identityOf(row.ReleaseID, "")
	// item_id is for display: the Download's one item, if it has one.
	var itemID *int64
	if id, err := store.DownloadItemID(ctx, tx.Catalog, row.ID); err == nil {
		itemID = &id
	} else if !errors.Is(err, store.ErrDownloadTargetsMissing) && !errors.Is(err, store.ErrDownloadItemsDiffer) {
		return err
	}
	saved, err := tx.Catalog.Blocklist.Create().SetProtocol(protocol).SetIndexerID(identity.indexer).
		SetReleaseKey(identity.key).SetTitle(row.ReleaseTitle).SetReason(reason).SetNillableItemID(itemID).
		SetDownloadID(row.ID).SetNillableExpiresAt(blocklistExpiration(protocol, public, reason, now)).Save(ctx)
	if err != nil {
		return err
	}
	return publishChange(ctx, tx, "activity", "blocklist", strconv.FormatInt(saved.ID, 10), "created", 1)
}

// releaseBlocked reports whether a stored release is blocklisted now.
func releaseBlocked(ctx context.Context, client *ent.Client, release model.Release, indexerID string) (bool, error) {
	index, err := loadBlocklist(ctx, client, time.Now())
	if err != nil {
		return false, err
	}
	_, blocked := index.lookup(evaluate.Release{ID: release.ID, Title: release.Title, IndexerID: indexerID, Size: release.SizeBytes})
	return blocked, nil
}

func blocklistVisible(ctx context.Context, permission string) bool {
	all, _ := httpapi.ScopeFilter(requestPrincipal(ctx), permission).LibraryGroups(httpapi.KindMovie)
	return all
}

func (app *App) ListBlocklist(ctx context.Context, params gen.ListBlocklistParams) (gen.BlocklistPage, error) {
	body := gen.BlocklistPage{Items: []gen.BlocklistEntry{}, NextCursor: nullable.NewNullNullable[string]()}
	// Entries name movies; like Downloads, they are visible only to an
	// activity:read grant over every movie library group (IAM-067).
	if !blocklistVisible(ctx, "activity:read") {
		return body, nil
	}
	limit := valueOf(params.Limit)
	if limit < 1 || limit > 500 {
		limit = 50
	}
	query := app.store.Catalog.Blocklist.Query().Order(ent.Desc(blocklist.FieldID)).Limit(limit + 1)
	if params.Cursor != nil {
		raw, err := base64.RawURLEncoding.DecodeString(*params.Cursor)
		after, convErr := strconv.ParseInt(strings.TrimPrefix(string(raw), "blocklist:"), 10, 64)
		if err != nil || convErr != nil || !strings.HasPrefix(string(raw), "blocklist:") {
			return body, problem(http.StatusBadRequest, "cursor_mismatch", "Cursor does not match this list")
		}
		query.Where(blocklist.IDLT(after))
	}
	rows, err := query.All(ctx)
	if err != nil {
		return body, err
	}
	if len(rows) > limit {
		rows = rows[:limit]
		body.NextCursor = nullable.NewNullableWithValue(base64.RawURLEncoding.EncodeToString(
			[]byte("blocklist:" + strconv.FormatInt(rows[len(rows)-1].ID, 10))))
	}
	for _, row := range rows {
		entry := gen.BlocklistEntry{Id: row.ID, Protocol: gen.BlocklistEntryProtocol(row.Protocol), ReleaseKey: row.ReleaseKey,
			Title: row.Title, Reason: row.Reason, SizeBytes: row.SizeBytes, DownloadId: row.DownloadID,
			ExpiresAt: row.ExpiresAt, CreatedAt: row.CreatedAt}
		if row.IndexerID != "" {
			entry.IndexerId = &row.IndexerID
		}
		if row.ItemID != nil {
			item := strconv.FormatInt(*row.ItemID, 10)
			entry.ItemId = &item
		}
		body.Items = append(body.Items, entry)
	}
	return body, nil
}

func (app *App) DeleteBlocklistEntry(ctx context.Context, id int64) error {
	if !blocklistVisible(ctx, "activity:delete") {
		return problem(http.StatusNotFound, "not_found", "Blocklist entry not found")
	}
	return app.transact(ctx, func(tx *store.Tx, audit *auditLog) error {
		row, err := tx.Catalog.Blocklist.Get(ctx, id)
		if err != nil {
			return notFound(err, "Blocklist entry not found")
		}
		if err := tx.Catalog.Blocklist.DeleteOneID(id).Exec(ctx); err != nil {
			return err
		}
		return profileChanged(ctx, tx, audit, "blocklist", id, row.Title, "deleted")
	})
}
