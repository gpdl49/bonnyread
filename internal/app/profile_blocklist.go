package app

import (
	"context"
	"encoding/base64"
	"encoding/hex"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/gpdl49/bonnyread/internal/domain/identity"
	"github.com/gpdl49/bonnyread/internal/domain/identity/access"

	"github.com/oapi-codegen/nullable"

	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/domain/evaluation/evaluate"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/blocklist"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/blocklistexpiry"
	"github.com/gpdl49/bonnyread/internal/platform/store/model"
)

// Blocklist (EVL-058, DLD-090, 07-profiles §3.8.1). A failed grab
// blocklists the release by its stable identity: the info hash for
// torrents, (indexer, key) for managed and fixture results; (title, size) is
// a fallback only when both sides know the size.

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

// normalInfoHash returns a v1 info hash in lower-case hex, or "" when value
// is not one.
func normalInfoHash(value string) string {
	value = strings.ToLower(strings.TrimSpace(value))
	if len(value) != 40 {
		return ""
	}
	if _, err := hex.DecodeString(value); err != nil {
		return ""
	}
	return value
}

type blockIndex struct {
	byKey   map[blockKey]*ent.Blocklist
	byHash  map[string]*ent.Blocklist
	byTitle map[string][]*ent.Blocklist
}

func loadBlocklist(ctx context.Context, client *ent.Client, now time.Time) (*blockIndex, error) {
	rows, err := client.Blocklist.Query().Where(blocklist.Or(blocklist.ExpiresAtIsNil(), blocklist.ExpiresAtGT(now))).All(ctx)
	if err != nil {
		return nil, err
	}
	index := &blockIndex{byKey: map[blockKey]*ent.Blocklist{}, byHash: map[string]*ent.Blocklist{}, byTitle: map[string][]*ent.Blocklist{}}
	for _, row := range rows {
		index.byKey[blockKey{row.IndexerID, row.ReleaseKey}] = row
		if row.InfoHash != "" {
			index.byHash[row.InfoHash] = row
		}
		if row.SizeBytes != nil {
			index.byTitle[strings.ToLower(row.Title)] = append(index.byTitle[strings.ToLower(row.Title)], row)
		}
	}
	return index, nil
}

func (b *blockIndex) lookup(r evaluate.Release) (evaluate.Block, bool) {
	// The info hash is the torrent identity across indexers (DLD-090).
	if hash := normalInfoHash(r.InfoHash); hash != "" {
		if row, ok := b.byHash[hash]; ok {
			return evaluate.Block{ID: row.ID, Reason: row.Reason}, true
		}
	}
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
	return blocklistRelease(ctx, tx, row, reason, protocol, knownPublic(row.Private), time.Now())
}

// blocklistRelease records the release of a failed Download with its
// identity, size and targets (DLD-090) and the expiry of the user's rule for
// the reason, else the DLD-091 default for its protocol and privacy. It is
// idempotent per Download.
func blocklistRelease(ctx context.Context, tx *store.Tx, row *ent.Download, reason string, protocol blocklist.Protocol, public bool, now time.Time) error {
	exists, err := tx.Catalog.Blocklist.Query().Where(blocklist.DownloadIDEQ(row.ID)).Exist(ctx)
	if err != nil || exists {
		return err
	}
	identity := identityOf(row.ReleaseID, "")
	targets, err := downloadTargets(ctx, tx, row.ID)
	if err != nil {
		return err
	}
	scope := make([]model.BlocklistTarget, 0, len(targets))
	// item_id is for display: the Download's one item, if all targets share it.
	var itemID *int64
	for i, target := range targets {
		scope = append(scope, model.BlocklistTarget{ItemID: target.ItemID, SlotDefinitionID: target.SlotDefinitionID})
		switch {
		case i == 0:
			id := target.ItemID
			itemID = &id
		case itemID != nil && *itemID != target.ItemID:
			itemID = nil
		}
	}
	hash := ""
	if protocol == blocklist.ProtocolTorrent {
		hash = normalInfoHash(row.ClientID)
	}
	expires, err := blocklistExpiry(ctx, tx.Catalog, protocol, public, reason, now)
	if err != nil {
		return err
	}
	create := tx.Catalog.Blocklist.Create().SetProtocol(protocol).SetIndexerID(identity.indexer).
		SetReleaseKey(identity.key).SetTitle(row.ReleaseTitle).SetReason(reason).SetNillableItemID(itemID).
		SetDownloadID(row.ID).SetInfoHash(hash).SetNillableExpiresAt(expires)
	if row.ReleaseSizeBytes != nil && *row.ReleaseSizeBytes > 0 {
		create.SetSizeBytes(*row.ReleaseSizeBytes)
	}
	if len(scope) > 0 {
		create.SetTargets(scope)
	}
	saved, err := create.Save(ctx)
	if err != nil {
		return err
	}
	return publishChange(ctx, tx, "activity", "blocklist", strconv.FormatInt(saved.ID, 10), "created", 1)
}

// blocklistExpiry is the expiry of a new entry: the user's rule for the
// reason when one is set, else the DLD-091 default.
func blocklistExpiry(ctx context.Context, client *ent.Client, protocol blocklist.Protocol, public bool, reason string, now time.Time) (*time.Time, error) {
	rule, err := client.BlocklistExpiry.Get(ctx, reason)
	if ent.IsNotFound(err) {
		return blocklistExpiration(protocol, public, reason, now), nil
	}
	if err != nil {
		return nil, err
	}
	if rule.ExpireAfterSeconds == nil {
		return nil, nil
	}
	expires := now.UTC().Add(time.Duration(*rule.ExpireAfterSeconds) * time.Second)
	return &expires, nil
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
	all, _ := access.ScopeFilter(requestPrincipal(ctx), permission).LibraryGroups(access.KindMovie)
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
		body.Items = append(body.Items, blocklistEntry(row))
	}
	return body, nil
}

func blocklistEntry(row *ent.Blocklist) gen.BlocklistEntry {
	entry := gen.BlocklistEntry{Id: row.ID, Protocol: gen.BlocklistEntryProtocol(row.Protocol), ReleaseKey: row.ReleaseKey,
		Title: row.Title, Reason: row.Reason, SizeBytes: row.SizeBytes, DownloadId: row.DownloadID,
		ExpiresAt: row.ExpiresAt, CreatedAt: row.CreatedAt}
	if row.IndexerID != "" {
		entry.IndexerId = &row.IndexerID
	}
	if row.InfoHash != "" {
		entry.InfoHash = &row.InfoHash
	}
	if row.ItemID != nil {
		item := strconv.FormatInt(*row.ItemID, 10)
		entry.ItemId = &item
	}
	if len(row.Targets) > 0 {
		targets := make([]gen.BlocklistTarget, 0, len(row.Targets))
		for _, target := range row.Targets {
			t := gen.BlocklistTarget{ItemId: strconv.FormatInt(target.ItemID, 10)}
			if target.SlotDefinitionID != "" {
				t.SlotDefinitionId = &target.SlotDefinitionID
			}
			targets = append(targets, t)
		}
		entry.Targets = &targets
	}
	return entry
}

// UpdateBlocklistEntry sets or clears one entry's expiry (DLD-091).
func (app *App) UpdateBlocklistEntry(ctx context.Context, id int64, input gen.BlocklistEntryUpdate) (gen.BlocklistEntry, error) {
	if !blocklistVisible(ctx, "activity:delete") {
		return gen.BlocklistEntry{}, problem(http.StatusNotFound, "not_found", "Blocklist entry not found")
	}
	var expires *time.Time
	if input.ExpiresAt.IsSpecified() && !input.ExpiresAt.IsNull() {
		value := input.ExpiresAt.MustGet().UTC()
		expires = &value
	}
	var saved *ent.Blocklist
	err := app.auditTransact(ctx, func(tx *store.Tx, audit *identity.AuditSink) error {
		update := tx.Catalog.Blocklist.UpdateOneID(id)
		if expires == nil {
			update.ClearExpiresAt()
		} else {
			update.SetExpiresAt(*expires)
		}
		var err error
		if saved, err = update.Save(ctx); err != nil {
			return notFound(err, "Blocklist entry not found")
		}
		return profileChanged(ctx, tx, audit, "blocklist", id, saved.Title, "updated")
	})
	if err != nil {
		return gen.BlocklistEntry{}, err
	}
	return blocklistEntry(saved), nil
}

// GetBlocklistExpiryRules lists the per-reason expiry rules (DLD-091).
func (app *App) GetBlocklistExpiryRules(ctx context.Context) (gen.BlocklistExpiryRules, error) {
	rows, err := app.store.Catalog.BlocklistExpiry.Query().Order(ent.Asc(blocklistexpiry.FieldID)).All(ctx)
	if err != nil {
		return gen.BlocklistExpiryRules{}, err
	}
	out := gen.BlocklistExpiryRules{Rules: make([]gen.BlocklistExpiryRule, 0, len(rows))}
	for _, row := range rows {
		rule := gen.BlocklistExpiryRule{Reason: row.ID, ExpireAfterSeconds: nullable.NewNullNullable[int64]()}
		if row.ExpireAfterSeconds != nil {
			rule.ExpireAfterSeconds = nullable.NewNullableWithValue(*row.ExpireAfterSeconds)
		}
		out.Rules = append(out.Rules, rule)
	}
	return out, nil
}

// ReplaceBlocklistExpiryRules replaces the per-reason expiry rules and
// re-dates the existing entries of each ruled reason from their creation
// (DLD-091).
func (app *App) ReplaceBlocklistExpiryRules(ctx context.Context, input gen.BlocklistExpiryRules) (gen.BlocklistExpiryRules, error) {
	type rule struct {
		reason string
		after  *int64
	}
	rules := make([]rule, 0, len(input.Rules))
	seen := map[string]bool{}
	for _, item := range input.Rules {
		reason := strings.TrimSpace(item.Reason)
		if reason == "" || seen[reason] {
			return gen.BlocklistExpiryRules{}, problem(http.StatusUnprocessableEntity, "validation_failed", "Each rule needs a distinct reason")
		}
		seen[reason] = true
		r := rule{reason: reason}
		if item.ExpireAfterSeconds.IsSpecified() && !item.ExpireAfterSeconds.IsNull() {
			after := item.ExpireAfterSeconds.MustGet()
			if after < 1 {
				return gen.BlocklistExpiryRules{}, problem(http.StatusUnprocessableEntity, "validation_failed", "expireAfterSeconds must be positive or null")
			}
			r.after = &after
		}
		rules = append(rules, r)
	}
	err := app.auditTransact(ctx, func(tx *store.Tx, audit *identity.AuditSink) error {
		if _, err := tx.Catalog.BlocklistExpiry.Delete().Exec(ctx); err != nil {
			return err
		}
		for _, r := range rules {
			if err := tx.Catalog.BlocklistExpiry.Create().SetID(r.reason).SetNillableExpireAfterSeconds(r.after).Exec(ctx); err != nil {
				return err
			}
			entries, err := tx.Catalog.Blocklist.Query().Where(blocklist.ReasonEQ(r.reason)).All(ctx)
			if err != nil {
				return err
			}
			for _, entry := range entries {
				update := tx.Catalog.Blocklist.UpdateOneID(entry.ID)
				if r.after == nil {
					update.ClearExpiresAt()
				} else {
					update.SetExpiresAt(entry.CreatedAt.UTC().Add(time.Duration(*r.after) * time.Second))
				}
				if err := update.Exec(ctx); err != nil {
					return err
				}
			}
		}
		if err := outboundSettingsChange(audit, "blocklist_expiry", "updated", "blocklist_expiry"); err != nil {
			return err
		}
		return tx.Publish(ctx, "profiles", "profiles.changed", map[string]any{"type": "profiles.changed", "kind": "blocklist", "action": "expiry_updated"})
	})
	if err != nil {
		return gen.BlocklistExpiryRules{}, err
	}
	return app.GetBlocklistExpiryRules(ctx)
}

func (app *App) DeleteBlocklistEntry(ctx context.Context, id int64) error {
	if !blocklistVisible(ctx, "activity:delete") {
		return problem(http.StatusNotFound, "not_found", "Blocklist entry not found")
	}
	return app.auditTransact(ctx, func(tx *store.Tx, audit *identity.AuditSink) error {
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
