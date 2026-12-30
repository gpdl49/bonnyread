package store

import "context"

func PublishChange(ctx context.Context, tx *Tx, topic, kind, id, action string, version int64) error {
	return tx.Publish(ctx, topic, "resource.changed", map[string]any{
		"type": "resource.changed", "resource": kind, "id": id, "action": action, "version": version,
	})
}
