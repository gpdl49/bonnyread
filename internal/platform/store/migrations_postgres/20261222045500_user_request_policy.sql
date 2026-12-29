-- Modify "user_requests" table
ALTER TABLE "user_requests" ADD COLUMN "preset" character varying NULL, ADD COLUMN "search_on_fulfil" boolean NULL;
