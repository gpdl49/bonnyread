ALTER TABLE title_slots ADD COLUMN minimum_availability text NULL;
ALTER TABLE media_settings ADD COLUMN movie_availability_delay_days integer NOT NULL DEFAULT 0;
