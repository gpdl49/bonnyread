-- Create "probe_results" table
CREATE TABLE `probe_results` (`id` integer NOT NULL PRIMARY KEY AUTOINCREMENT, `content_key` text NOT NULL, `schema_version` integer NOT NULL, `result` json NOT NULL, `probed_at` datetime NOT NULL);
-- Create index "proberesult_content_key" to table: "probe_results"
CREATE UNIQUE INDEX `proberesult_content_key` ON `probe_results` (`content_key`);
-- Create index "proberesult_probed_at" to table: "probe_results"
CREATE INDEX `proberesult_probed_at` ON `probe_results` (`probed_at`);
