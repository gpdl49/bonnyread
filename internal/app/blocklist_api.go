package app

import (
	"context"
	"encoding/base64"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/gpdl49/bonnyread/internal/domain/profiles"

	"github.com/gpdl49/bonnyread/internal/domain/identity"
	"github.com/gpdl49/bonnyread/internal/domain/identity/access"

	"github.com/oapi-codegen/nullable"

	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/blocklist"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/blocklistexpiry"
)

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
		return profiles.ProfileChanged(ctx, tx, audit, "blocklist", id, saved.Title, "updated")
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
		return profiles.ProfileChanged(ctx, tx, audit, "blocklist", id, row.Title, "deleted")
	})
}
