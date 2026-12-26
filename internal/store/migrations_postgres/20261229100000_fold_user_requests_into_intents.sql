-- bonnyread: D25 tables=intents,intent_scope_entities,user_requests,request_children: user_request Intents move from user_requests into intents (DOM-065); request IDs are kept and the other intents are renumbered above the request ID high-water mark
-- Modify "intents" table
ALTER TABLE "intents" DROP CONSTRAINT "intent_origin", ADD COLUMN "fulfilment_root_id" character varying NULL, ADD COLUMN "withdrawn_by" character varying NULL, ADD CONSTRAINT "intents_users_withdrawer" FOREIGN KEY ("withdrawn_by") REFERENCES "users" ("id") ON UPDATE NO ACTION ON DELETE SET NULL;
-- Renumber the existing intents above every request ID, through negative IDs
-- so that no intermediate value collides.
ALTER TABLE "intent_scope_entities" DROP CONSTRAINT "intent_scope_entities_intents_intent";
UPDATE intents SET id = -id;
UPDATE intents SET id = -id + (SELECT GREATEST(COALESCE(pg_sequence_last_value(pg_get_serial_sequence('user_requests', 'id')::regclass), 0), COALESCE(MAX(id), 0)) FROM user_requests);
UPDATE intent_scope_entities SET intent_id = intent_id + (SELECT GREATEST(COALESCE(pg_sequence_last_value(pg_get_serial_sequence('user_requests', 'id')::regclass), 0), COALESCE(MAX(id), 0)) FROM user_requests);
ALTER TABLE "intent_scope_entities" ADD CONSTRAINT "intent_scope_entities_intents_intent" FOREIGN KEY ("intent_id") REFERENCES "intents" ("id") ON UPDATE NO ACTION ON DELETE CASCADE;
-- Requests keep their IDs, so API IDs, idempotency records, audit targets and
-- queued fulfilment jobs still name them. search_on_fulfil was NULL only on
-- requests that fulfilment refuses anyway.
INSERT INTO intents (id, created_at, updated_at, origin, status, target_key, preset, include_specials, search_on_fulfil, ignore_quota, is_auto, quota_units, decline_reason, decided_at, withdrawn_at, fulfilled_at, entity_id, item_id, slot_definition_id, requested_by, decided_by, withdrawn_by, fulfilment_root_id) SELECT id, created_at, updated_at, 'user_request', status, CASE WHEN entity_id IS NOT NULL THEN 'e:' || CAST(entity_id AS TEXT) ELSE 'i:' || CAST(item_id AS TEXT) END, preset, include_specials, COALESCE(search_on_fulfil, false), ignore_quota, false, quota_units, decline_reason, decided_at, withdrawn_at, fulfilled_at, entity_id, item_id, slot_id, requested_by, decided_by, withdrawn_by, fulfilment_root_id FROM user_requests;
INSERT INTO intent_scope_entities (intent_id, entity_id) SELECT request_id, entity_id FROM request_children;
-- A new intent never reuses the ID of a deleted request.
SELECT setval(pg_get_serial_sequence('intents', 'id'), GREATEST(COALESCE(MAX(id), 0), (SELECT GREATEST(COALESCE(pg_sequence_last_value(pg_get_serial_sequence('user_requests', 'id')::regclass), 0), COALESCE(MAX(id), 0)) FROM user_requests)) + 1, false) FROM intents;
DROP TABLE "request_children";
DROP TABLE "user_requests";
