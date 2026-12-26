-- Modify "delay_profiles" table
ALTER TABLE "delay_profiles" ADD COLUMN "only_protocol" boolean NOT NULL DEFAULT false;
