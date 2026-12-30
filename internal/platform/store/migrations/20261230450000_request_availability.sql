-- NULL identifies existing requests for the startup backfill.
ALTER TABLE intents ADD COLUMN availability_notified boolean NULL;
