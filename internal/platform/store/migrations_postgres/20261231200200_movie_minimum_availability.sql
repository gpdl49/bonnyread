ALTER TABLE media_settings ADD COLUMN movie_availability_delay_days bigint NOT NULL DEFAULT 0;
ALTER TABLE title_slots ADD COLUMN minimum_availability character varying NULL;
