-- Add column "fulfilled_at" to table: "user_requests"
ALTER TABLE "user_requests" ADD COLUMN "fulfilled_at" timestamptz NULL;
