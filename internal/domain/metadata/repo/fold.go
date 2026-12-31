package repo

import (
	"context"
	"database/sql"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/catalogrow"
	"github.com/gpdl49/bonnyread/internal/platform/store/downloadrow"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/alttitle"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/catalogfile"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/catalogfilelink"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/itemslot"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/title"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/titleslot"
	"github.com/gpdl49/bonnyread/internal/platform/store/model"
)

func foldExec(ctx context.Context, tx *store.Tx, statement string, args ...any) (sql.Result, error) {
	result, err := tx.SQL.ExecContext(ctx, store.Bind(tx.IsPostgres(), statement), args...)
	if err != nil {
		return nil, fmt.Errorf("catalogue fold (%s): %w", strings.Fields(statement)[0], err)
	}
	return result, nil
}

type keyReference struct {
	table, column string
	keys          []string
	timestamp     bool
	unique        bool
}

// moveReferences moves rows to a new foreign key, removing only a duplicate
// of the same natural key. A caller must move a duplicate's dependents first.
func moveReferences(ctx context.Context, tx *store.Tx, from, to int64, refs ...keyReference) error {
	if from == to {
		return nil
	}
	for _, ref := range refs {
		if ref.unique || len(ref.keys) != 0 {
			keys := []string{"1 = 1"}
			for _, key := range ref.keys {
				keys = append(keys, "other."+key+" = older."+key)
			}
			order := "other.id < older.id"
			if ref.timestamp {
				order = "(other.created_at < older.created_at OR (other.created_at = older.created_at AND other.id < older.id))"
			}
			// Use the same comparison for both sides. Only the newer row is
			// eligible for deletion even when the source holds the older row.
			statement := fmt.Sprintf(`DELETE FROM %[1]s AS older WHERE older.%[2]s IN (?, ?) AND EXISTS (
				SELECT 1 FROM %[1]s other WHERE other.%[2]s IN (?, ?) AND other.%[2]s <> older.%[2]s AND %[3]s AND %[4]s)`,
				ref.table, ref.column, strings.Join(keys, " AND "), order)
			if _, err := foldExec(ctx, tx, statement, from, to, from, to); err != nil {
				return fmt.Errorf("deduplicate %s: %w", ref.table, err)
			}
		}
		if _, err := foldExec(ctx, tx, fmt.Sprintf("UPDATE %s SET %s = ? WHERE %s = ?", ref.table, ref.column, ref.column), to, from); err != nil {
			return fmt.Errorf("move %s.%s: %w", ref.table, ref.column, err)
		}
	}
	return nil
}

func olderRow(a time.Time, aID int64, b time.Time, bID int64) bool {
	return a.Before(b) || a.Equal(b) && aID < bID
}

func FoldTitles(ctx context.Context, tx *store.Tx, kind string, from, to int64) error {
	query := func(id int64) *ent.TitleQuery {
		if kind == "movie" {
			return tx.Catalog.Title.Query().Where(title.ItemIDEQ(id))
		}
		return tx.Catalog.Title.Query().Where(title.EntityIDEQ(id))
	}
	source, err := query(from).Only(ctx)
	if ent.IsNotFound(err) {
		return nil
	}
	if err != nil {
		return err
	}
	target, err := query(to).Only(ctx)
	if ent.IsNotFound(err) {
		return attachTitle(ctx, source, kind, to)
	}
	if err != nil {
		return err
	}
	if olderRow(source.CreatedAt, source.ID, target.CreatedAt, target.ID) {
		source, target = target, source
	}
	if source.IncludeSpecials && !target.IncludeSpecials {
		if err := target.Update().SetIncludeSpecials(true).Exec(ctx); err != nil {
			return err
		}
	}
	left, err := tx.Catalog.TitleSlot.Query().Where(titleslot.TitleIDEQ(source.ID)).All(ctx)
	if err != nil {
		return err
	}
	right, err := tx.Catalog.TitleSlot.Query().Where(titleslot.TitleIDEQ(target.ID)).All(ctx)
	if err != nil {
		return err
	}
	byDefinition := make(map[string]*ent.TitleSlot, len(right))
	for _, row := range right {
		byDefinition[row.SlotDefinitionID] = row
	}
	for _, row := range left {
		kept := byDefinition[row.SlotDefinitionID]
		if kept == nil {
			continue
		}
		if olderRow(row.CreatedAt, row.ID, kept.CreatedAt, kept.ID) {
			row, kept = kept, row
		}
		if row.Monitored && !kept.Monitored {
			if err := kept.Update().SetMonitored(true).Exec(ctx); err != nil {
				return err
			}
		}
		// The same pack release can have independent reservations before a
		// title fold. Preserve both histories and their pinned destinations.
		// The Downloads retain the canonical release ID used for replay.
		if _, err := foldExec(ctx, tx, `UPDATE tv_pack_downloads AS losing
			SET release_id = losing.release_id || '@' || losing.download_id
			WHERE losing.title_slot_id = ? AND EXISTS (
				SELECT 1 FROM tv_pack_downloads AS surviving
				WHERE surviving.title_slot_id = ? AND surviving.release_id = losing.release_id)`, row.ID, kept.ID); err != nil {
			return err
		}
		if err := movePackOfferField(ctx, tx, "title_slot_id", "TitleSlotID", row.ID, kept.ID); err != nil {
			return err
		}
		if err := moveReferences(ctx, tx, row.ID, kept.ID,
			keyReference{table: "catalog_files", column: "title_slot_id"},
			keyReference{table: "item_slots", column: "title_slot_id"},
			keyReference{table: "pending_grabs", column: "title_slot_id"},
			keyReference{table: "grab_decisions", column: "title_slot_id"},
			keyReference{table: "tv_pack_downloads", column: "title_slot_id"},
		); err != nil {
			return err
		}
		if err := tx.Catalog.TitleSlot.DeleteOneID(row.ID).Exec(ctx); err != nil {
			return err
		}
	}
	if err := moveReferences(ctx, tx, source.ID, target.ID,
		keyReference{table: "title_slots", column: "title_id"},
		keyReference{table: "intents", column: "title_id"},
		keyReference{table: "issues", column: "title_id"},
	); err != nil {
		return err
	}
	if err := tx.Catalog.Title.DeleteOneID(source.ID).Exec(ctx); err != nil {
		return err
	}
	return attachTitle(ctx, target, kind, to)
}

// PreserveTVPackTitle keeps the original release-matching context on existing
// reservations before their catalogue title changes.
func PreserveTVPackTitle(ctx context.Context, tx *store.Tx, seriesID int64, name string) error {
	value := "json_set(offer_snapshot, '$.IdentityTitle', ?, '$.IdentityFolded', json('true'))"
	unset := "json_extract(offer_snapshot, '$.IdentityTitle') IS NULL"
	if tx.IsPostgres() {
		value = "jsonb_set(jsonb_set(offer_snapshot, '{IdentityTitle}', to_jsonb(?::text)), '{IdentityFolded}', 'true'::jsonb)"
		unset = "offer_snapshot->>'IdentityTitle' IS NULL"
	}
	_, err := foldExec(ctx, tx, `UPDATE tv_pack_downloads SET offer_snapshot = `+value+`
		WHERE offer_snapshot IS NOT NULL AND `+unset+` AND title_slot_id IN (
			SELECT s.id FROM title_slots s JOIN titles t ON s.title_id = t.id WHERE t.entity_id = ?)`, name, seriesID)
	return err
}

func attachTitle(ctx context.Context, row *ent.Title, kind string, id int64) error {
	update := row.Update()
	if kind == "movie" {
		return update.SetItemID(id).Exec(ctx)
	}
	return update.SetEntityID(id).Exec(ctx)
}

// PreserveFoldTitle keeps the former canonical title available to release
// matching. It is distinct from an unreviewed provider-supplied alias.
func PreserveFoldTitle(ctx context.Context, tx *store.Tx, kind string, to int64, oldName, name string) error {
	key := catalogrow.CleanTitle(oldName)
	if key == "" || key == catalogrow.CleanTitle(name) {
		return nil
	}
	create := tx.Catalog.AltTitle.Create().SetTitle(oldName).SetCleanTitle(key).SetSource(alttitle.SourceMerged).SetUsage(alttitle.UsageAll)
	query := tx.Catalog.AltTitle.Query().Where(alttitle.CleanTitleEQ(key), alttitle.SourceEQ(alttitle.SourceMerged), alttitle.SeasonScopeIsNil())
	if kind == "movie" {
		create.SetItemID(to)
		query.Where(alttitle.ItemIDEQ(to))
	} else {
		create.SetEntityID(to)
		query.Where(alttitle.EntityIDEQ(to))
	}
	exists, err := query.Exist(ctx)
	if err != nil || exists {
		return err
	}
	return create.Exec(ctx)
}

// FoldItem moves an item and its operational references. The caller chooses
// the surviving catalogue item before invoking it.
func FoldItem(ctx context.Context, tx *store.Tx, from, to int64, at time.Time) error {
	return foldItem(ctx, tx, from, to, at, false)
}

func FoldEpisode(ctx context.Context, tx *store.Tx, from, to int64, at time.Time) error {
	return foldItem(ctx, tx, from, to, at, true)
}

func foldItem(ctx context.Context, tx *store.Tx, from, to int64, at time.Time, singleFile bool) error {
	slots, err := tx.Catalog.ItemSlot.Query().Where(itemslot.ItemIDIn(from, to)).All(ctx)
	if err != nil {
		return err
	}
	slotIDs := make([]int64, 0, len(slots))
	for _, slot := range slots {
		slotIDs = append(slotIDs, slot.ID)
	}
	if err := downloadrow.LockItemSlots(ctx, tx.Catalog, slotIDs...); err != nil {
		return err
	}
	if err := tx.BeforeAvailabilityChange(ctx, store.AvailabilityImpact{ItemIDs: []int64{from, to}}); err != nil {
		return err
	}
	byDefinition := make(map[string]*ent.ItemSlot)
	for _, row := range slots {
		if row.ItemID == to {
			byDefinition[row.SlotDefinitionID] = row
		}
	}
	for _, row := range slots {
		if row.ItemID != from {
			continue
		}
		kept := byDefinition[row.SlotDefinitionID]
		if kept == nil {
			continue
		}
		if olderRow(row.CreatedAt, row.ID, kept.CreatedAt, kept.ID) {
			row, kept = kept, row
		}
		if row.Monitored && !kept.Monitored || row.SearchHold && !kept.SearchHold {
			if err := kept.Update().SetMonitored(kept.Monitored || row.Monitored).
				SetSearchHold(kept.SearchHold || row.SearchHold).Exec(ctx); err != nil {
				return err
			}
		}
		if singleFile {
			if err := keepTVSlotFile(ctx, tx, row.ID, kept.ID); err != nil {
				return err
			}
		}
		if err := moveReferences(ctx, tx, row.ID, kept.ID,
			keyReference{table: "catalog_file_links", column: "item_slot_id", keys: []string{"file_id"}, timestamp: true},
			keyReference{table: "download_targets", column: "item_slot_id", keys: []string{"download_id"}, timestamp: true},
			keyReference{table: "tv_searches", column: "item_slot_id"},
		); err != nil {
			return err
		}
		if err := moveSlotSnapshots(ctx, tx, row.ID, kept.ID); err != nil {
			return err
		}
		if err := tx.Catalog.ItemSlot.DeleteOneID(row.ID).Exec(ctx); err != nil {
			return err
		}
	}
	// Fencing applies even if the older slot already belongs to the target.
	if _, err := foldExec(ctx, tx, `UPDATE downloads SET version = version + 1 WHERE id IN (
		SELECT download_id FROM download_targets WHERE item_id IN (?, ?)) AND phase NOT IN ('imported','failed','abandoned')`, from, to); err != nil {
		return err
	}
	if err := foldGrabSlots(ctx, tx, from, to); err != nil {
		return err
	}
	if err := moveReferences(ctx, tx, from, to,
		keyReference{table: "alt_titles", column: "item_id"},
		keyReference{table: "editions", column: "item_id"},
		keyReference{table: "item_slots", column: "item_id"},
		keyReference{table: "download_targets", column: "item_id"},
		keyReference{table: "pending_grabs", column: "item_id", keys: []string{"slot", "release_key"}, timestamp: true},
		keyReference{table: "grab_decisions", column: "item_id"},
		keyReference{table: "release_decisions", column: "item_id"},
		keyReference{table: "searches", column: "item_id"},
		keyReference{table: "unmapped_files", column: "item_id"},

		keyReference{table: "search_ledgers", column: "item_id", keys: []string{"slot_definition_id"}, timestamp: true},
		keyReference{table: "blocklists", column: "item_id"},
		keyReference{table: "issues", column: "item_id"},
		keyReference{table: "exclusions", column: "item_id", unique: true, timestamp: true},
	); err != nil {
		return err
	}
	if err := foldSearchWork(ctx, tx, from, to, at); err != nil {
		return err
	}
	// No placement journal is active. A replacement chosen for the old
	// incumbents may now name an unmapped file, so plan retirement again.
	if _, err := foldExec(ctx, tx, "UPDATE download_targets SET retire = NULL WHERE item_id = ? AND outcome = 'pending'", to); err != nil {
		return err
	}
	if err := moveSnapshotIDs(ctx, tx, from, to, []snapshotIDs{{"release_decisions", "item_ids"}, {"release_decisions", "gain_item_ids"}}); err != nil {
		return err
	}
	if err := moveIntents(ctx, tx, "item_id", model.ItemTargetKey(from), model.ItemTargetKey(to), from, to); err != nil {
		return err
	}
	if err := MoveIdentities(ctx, tx, "item", from, to, at); err != nil {
		return err
	}
	if _, err := foldExec(ctx, tx, `WITH covered_slots AS (
		SELECT l.item_slot_id FROM catalog_file_links l JOIN catalog_files f ON l.file_id = f.id
		JOIN item_slots owned ON owned.id = l.item_slot_id
		WHERE owned.item_id = ? AND f.state = 'present'
	) UPDATE item_slots AS s SET
		coverage = CASE WHEN s.id IN (SELECT item_slot_id FROM covered_slots) THEN 'complete' ELSE 'none' END,
		search_hold = s.search_hold AND s.id NOT IN (SELECT item_slot_id FROM covered_slots)
		WHERE s.item_id = ?`, to, to); err != nil {
		return err
	}
	return tx.Catalog.Item.DeleteOneID(from).Exec(ctx)
}

// A TV episode slot accepts one present file. Prefer the file already tied
// to the older slot, and keep every displaced file row as unmapped media.
func keepTVSlotFile(ctx context.Context, tx *store.Tx, losing, kept int64) error {
	c := tx.Catalog
	links, err := c.CatalogFileLink.Query().Where(catalogfilelink.ItemSlotIDIn(losing, kept),
		catalogfilelink.HasFileWith(catalogfile.StateEQ(catalogfile.StatePresent))).
		Order(catalogfilelink.ByCreatedAt(), catalogfilelink.ByID()).All(ctx)
	if err != nil || len(links) <= 1 {
		return err
	}
	best := links[0]
	for _, link := range links {
		if link.ItemSlotID == kept {
			best = link
			break
		}
	}
	var discard, files []int64
	for _, link := range links {
		if link.FileID != best.FileID {
			discard = append(discard, link.ID)
			files = append(files, link.FileID)
		}
	}
	if len(discard) == 0 {
		return nil
	}
	if _, err := c.CatalogFileLink.Delete().Where(catalogfilelink.IDIn(discard...)).Exec(ctx); err != nil {
		return err
	}
	for _, file := range files {
		if _, err := foldExec(ctx, tx, `UPDATE catalog_files SET title_slot_id = NULL WHERE id = ?
			AND NOT EXISTS (SELECT 1 FROM catalog_file_links WHERE file_id = catalog_files.id)`, file); err != nil {
			return err
		}
	}
	return nil
}

// One GrabSlot serializes arbitration for a logical slot. The older lock
// row represents the combined slot, with a version above both prior claims.
// Each live reservation is a separate DownloadTarget and moves independently.
func foldGrabSlots(ctx context.Context, tx *store.Tx, from, to int64) error {
	if _, err := foldExec(ctx, tx, `UPDATE grab_slots AS g SET version = 1 + (SELECT max(other.version)
		FROM grab_slots other WHERE other.item_id IN (?, ?) AND other.slot = g.slot)
		WHERE g.item_id IN (?, ?)`, from, to, from, to); err != nil {
		return err
	}
	return moveReferences(ctx, tx, from, to, keyReference{table: "grab_slots", column: "item_id", keys: []string{"slot"}})
}

func foldSearchWork(ctx context.Context, tx *store.Tx, from, to int64, at time.Time) error {
	if _, err := foldExec(ctx, tx, `UPDATE search_intents AS q SET state = 'dropped', dedupe_key = NULL, finished_at = ?,
		outcome = '{"result":"dropped","reason":"catalogue_merged"}'
		WHERE q.item_id IN (?, ?) AND q.state IN ('queued','dispatched') AND EXISTS (
			SELECT 1 FROM search_intents AS other WHERE other.item_id IN (?, ?) AND other.item_id <> q.item_id
			AND other.slot_definition_id = q.slot_definition_id AND other.state IN ('queued','dispatched')
			AND (other.created_at < q.created_at OR (other.created_at = q.created_at AND other.id < q.id)))`, at, from, to, from, to); err != nil {
		return err
	}
	// Move both the target and its unique open key in the same statement.
	if _, err := foldExec(ctx, tx, `UPDATE search_intents SET item_id = ?, dedupe_key = CASE
		WHEN dedupe_key IS NOT NULL THEN CAST(CAST(? AS bigint) AS text) || ':' || slot_definition_id || ':' || lane ELSE NULL END
		WHERE item_id = ?`, to, to, from); err != nil {
		return err
	}
	_, err := foldExec(ctx, tx, `UPDATE search_intents SET not_before = NULL WHERE item_id = ? AND state = 'queued'`, to)
	return err
}

// FenceTVFoldDownloads invalidates plans read before either series changed,
// including packs and episodes that move without a slot collision.
func FenceTVFoldDownloads(ctx context.Context, tx *store.Tx, from, to int64) error {
	_, err := foldExec(ctx, tx, `UPDATE downloads SET version = version + 1
		WHERE phase NOT IN ('imported','failed','abandoned') AND id IN (
			SELECT d.download_id FROM download_targets d JOIN items i ON i.id = d.item_id
			JOIN entities s ON s.id = i.container_id WHERE s.parent_id IN (?, ?)
			UNION
			SELECT p.download_id FROM tv_pack_downloads p JOIN entities s ON s.id = p.season_id
			WHERE s.parent_id IN (?, ?))`, from, to, from, to)
	return err
}

// ReanchorTVHolds moves held candidates to their episode's canonical season.
func ReanchorTVHolds(ctx context.Context, tx *store.Tx, seriesID int64) error {
	_, err := foldExec(ctx, tx, `UPDATE pending_grabs AS p SET season_id = (SELECT season_id FROM episode_infos WHERE id = p.item_id)
		WHERE p.season_id IS NOT NULL AND p.item_id IN (SELECT e.id FROM episode_infos e JOIN entities s ON s.id = e.season_id WHERE s.parent_id = ?)`,
		seriesID)
	return err
}

func moveIntents(ctx context.Context, tx *store.Tx, column, oldKey, newKey string, from, to int64) error {
	if _, err := foldExec(ctx, tx, `DELETE FROM intents AS losing WHERE losing.target_key IN (?, ?) AND EXISTS (
		SELECT 1 FROM intents AS kept WHERE kept.target_key IN (?, ?) AND kept.target_key <> losing.target_key
		AND kept.import_list_id = losing.import_list_id AND kept.slot_definition_id = losing.slot_definition_id
		AND (kept.created_at < losing.created_at OR (kept.created_at = losing.created_at AND kept.id < losing.id)))`,
		oldKey, newKey, oldKey, newKey); err != nil {
		return err
	}
	_, err := foldExec(ctx, tx, "UPDATE intents SET "+column+" = ?, target_key = ? WHERE "+column+" = ?", to, newKey, from)
	return err
}

func moveSlotSnapshots(ctx context.Context, tx *store.Tx, from, to int64) error {
	if err := moveSnapshotIDs(ctx, tx, from, to, []snapshotIDs{
		{"pending_grabs", "item_slot_ids"}, {"grab_decisions", "item_slot_ids"},
		{"grab_decisions", "gain_item_slot_ids"}, {"tv_pack_placements", "item_slot_ids"},
	}); err != nil {
		return err
	}
	// Original episode numbers still describe the payload. Only its durable
	// slot references change when the corresponding catalog rows fold.
	var query string
	if tx.IsPostgres() {
		query = `UPDATE tv_pack_downloads AS p SET offer_snapshot = jsonb_set(jsonb_set(offer_snapshot, '{IdentityFolded}', 'true'::jsonb), '{Targets}',
			(SELECT jsonb_agg(CASE WHEN (entry->>'ItemSlotID')::bigint = ?
				THEN jsonb_set(entry, '{ItemSlotID}', to_jsonb(?::bigint)) ELSE entry END ORDER BY position)
			 FROM jsonb_array_elements(p.offer_snapshot->'Targets') WITH ORDINALITY t(entry, position)))
			WHERE offer_snapshot->'Targets' @> jsonb_build_array(jsonb_build_object('ItemSlotID', ?::bigint))`
	} else {
		query = `UPDATE tv_pack_downloads AS p SET offer_snapshot = json_set(offer_snapshot, '$.IdentityFolded', json('true'), '$.Targets',
			json((SELECT json_group_array(json(value)) FROM (SELECT CASE WHEN json_extract(e.value, '$.ItemSlotID') = ?
				THEN json_set(e.value, '$.ItemSlotID', ?) ELSE e.value END value
				FROM json_each(p.offer_snapshot, '$.Targets') e ORDER BY e.key))))
			WHERE EXISTS (SELECT 1 FROM json_each(p.offer_snapshot, '$.Targets') e WHERE json_extract(e.value, '$.ItemSlotID') = ?)`
	}
	_, err := foldExec(ctx, tx, query, from, to, from)
	return err
}

func movePackOfferField(ctx context.Context, tx *store.Tx, column, field string, from, to int64) error {
	value := fmt.Sprintf("json_set(offer_snapshot, '$.%s', ?, '$.IdentityFolded', json('true'))", field)
	if tx.IsPostgres() {
		value = fmt.Sprintf("jsonb_set(jsonb_set(offer_snapshot, '{IdentityFolded}', 'true'::jsonb), '{%s}', to_jsonb(?::bigint))", field)
	}
	_, err := foldExec(ctx, tx, "UPDATE tv_pack_downloads SET offer_snapshot = "+value+" WHERE "+column+" = ? AND offer_snapshot IS NOT NULL", to, from)
	return err
}

type snapshotIDs struct{ table, column string }

func moveSnapshotIDs(ctx context.Context, tx *store.Tx, from, to int64, columns []snapshotIDs) error {
	for _, target := range columns {
		// Preserve the order of the coverage snapshot while replacing and
		// deduplicating only the affected slot.
		var expr, contains string
		if tx.IsPostgres() {
			expr = fmt.Sprintf(`(SELECT jsonb_agg(value ORDER BY position) FROM (
				SELECT CASE WHEN value::bigint = ? THEN ?::bigint ELSE value::bigint END value, min(position) position
				FROM jsonb_array_elements_text(t.%s) WITH ORDINALITY AS e(value, position) GROUP BY 1) ids)`, target.column)
			contains = fmt.Sprintf("t.%s @> jsonb_build_array(?::bigint)", target.column)
		} else {
			expr = fmt.Sprintf(`(SELECT json_group_array(value) FROM (
				SELECT CASE WHEN value = ? THEN ? ELSE value END value, min(key) position
				FROM json_each(t.%s) GROUP BY 1 ORDER BY position))`, target.column)
			contains = fmt.Sprintf("EXISTS (SELECT 1 FROM json_each(t.%s) WHERE value = ?)", target.column)
		}
		if _, err := foldExec(ctx, tx, fmt.Sprintf("UPDATE %s AS t SET %s = %s WHERE %s", target.table, target.column, expr, contains), from, to, from); err != nil {
			return err
		}
	}
	return nil
}

// LockFoldSlots invalidates decisions based on either series' episode slots.
func LockFoldSlots(ctx context.Context, tx *store.Tx, ids []int64) error {
	for batch := range slices.Chunk(ids, inChunk) {
		slots, err := tx.Catalog.ItemSlot.Query().Where(itemslot.ItemIDIn(batch...)).IDs(ctx)
		if err != nil {
			return err
		}
		if err := downloadrow.LockItemSlots(ctx, tx.Catalog, slots...); err != nil {
			return err
		}
	}
	return nil
}

// FoldEntityRows transfers references for a series or season. Its caller moves
// the catalogue children before removing the old node.
func FoldEntityRows(ctx context.Context, tx *store.Tx, from, to int64, at time.Time) error {
	if err := movePackOfferField(ctx, tx, "season_id", "SeasonID", from, to); err != nil {
		return err
	}
	if err := moveReferences(ctx, tx, from, to,
		keyReference{table: "alt_titles", column: "entity_id"},
		keyReference{table: "intent_scope_entities", column: "entity_id", keys: []string{"intent_id"}},
		keyReference{table: "issues", column: "entity_id"},
		keyReference{table: "exclusions", column: "entity_id", unique: true, timestamp: true},
		keyReference{table: "tv_pack_downloads", column: "season_id"},
		keyReference{table: "pending_grabs", column: "season_id"},
	); err != nil {
		return err
	}
	// Follow-owned intents retain their provenance even when the follow de-duplicates.
	if _, err := foldExec(ctx, tx, `UPDATE intents SET follow_id = (
		SELECT other.id FROM follows old JOIN follows other ON other.slot_definition_id = old.slot_definition_id
			WHERE old.id = intents.follow_id AND other.entity_id IN (?, ?) AND other.entity_id <> old.entity_id)
		WHERE follow_id IN (SELECT losing.id FROM follows losing JOIN follows kept
			ON kept.slot_definition_id = losing.slot_definition_id AND kept.entity_id <> losing.entity_id
			WHERE losing.entity_id IN (?, ?) AND kept.entity_id IN (?, ?)
			AND (kept.created_at < losing.created_at OR (kept.created_at = losing.created_at AND kept.id < losing.id)))`,
		from, to, from, to, from, to); err != nil {
		return err
	}
	if err := moveReferences(ctx, tx, from, to, keyReference{table: "follows", column: "entity_id", keys: []string{"slot_definition_id"}, timestamp: true}); err != nil {
		return err
	}
	if err := moveIntents(ctx, tx, "entity_id", model.EntityTargetKey(from), model.EntityTargetKey(to), from, to); err != nil {
		return err
	}
	return MoveIdentities(ctx, tx, "entity", from, to, at)
}
