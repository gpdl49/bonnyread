ALTER TABLE item_slots ADD COLUMN search_hold boolean NOT NULL DEFAULT false;
ALTER TABLE recycle_bin_settings ADD COLUMN unmonitor_on_delete boolean NOT NULL DEFAULT false;
ALTER TABLE intents ADD COLUMN withdrawal_reason character varying NULL;
