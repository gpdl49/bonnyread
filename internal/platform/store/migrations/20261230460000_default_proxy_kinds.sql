ALTER TABLE "egress_proxies" ADD COLUMN "default_kinds" json NOT NULL DEFAULT '["trackers"]';
