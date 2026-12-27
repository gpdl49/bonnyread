-- Create "concurrency_slots" table
CREATE TABLE "concurrency_slots" ("id" character varying NOT NULL, "lock_holder" character varying NULL, "lock_until_ms" bigint NOT NULL DEFAULT 0, PRIMARY KEY ("id"));
