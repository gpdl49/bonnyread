ALTER TABLE "egress_proxies" ADD COLUMN "default_kinds" jsonb NOT NULL DEFAULT '["trackers"]';
