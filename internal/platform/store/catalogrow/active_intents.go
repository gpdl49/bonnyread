package catalogrow

import (
	"context"
	"database/sql"
)

// IntentTargetsTitle matches an intents row r whose target lies under Title
// t: the Title's node, one of its seasons, or one of their episodes. Requests
// name a season or episode without a title_id.
const IntentTargetsTitle = `(r.title_id = t.id OR r.item_id = t.item_id OR r.entity_id = t.entity_id
	OR r.entity_id IN (SELECT e.id FROM entities e WHERE e.parent_id = t.entity_id)
	OR r.item_id IN (SELECT i.id FROM items i JOIN entities season ON season.id = i.container_id WHERE season.parent_id = t.entity_id))`

// titleHasActiveIntent is true for a Title t with a pending or approved
// Intent (DOM-052).
const titleHasActiveIntent = `EXISTS (SELECT 1 FROM intents r WHERE r.status IN ('pending','approved') AND ` + IntentTargetsTitle + `)`

// TitlesWithoutActiveIntent returns the IDs of Titles with no pending or
// approved Intent: the derived "no active intent" filter of DOM-052, which
// replaces Sonarr's KeepAndTag.
func TitlesWithoutActiveIntent(ctx context.Context, db interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}) ([]int64, error) {
	rows, err := db.QueryContext(ctx, "SELECT t.id FROM titles t WHERE NOT "+titleHasActiveIntent+" ORDER BY t.id")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}
