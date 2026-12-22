-- Modify "user_requests" table
ALTER TABLE "user_requests" ADD COLUMN "ignore_quota" boolean NOT NULL DEFAULT false;
