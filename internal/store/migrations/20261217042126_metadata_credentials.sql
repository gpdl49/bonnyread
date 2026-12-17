-- Create "credentials" table
CREATE TABLE `credentials` (`id` integer NOT NULL PRIMARY KEY AUTOINCREMENT, `source` text NOT NULL, `origin` text NOT NULL, `kind` text NOT NULL, `secret` text NOT NULL DEFAULT (''), `expires_at` datetime NULL, `status` text NOT NULL DEFAULT ('unknown'), `last_validated_at` datetime NULL);
-- Create index "credential_source_origin_kind" to table: "credentials"
CREATE UNIQUE INDEX `credential_source_origin_kind` ON `credentials` (`source`, `origin`, `kind`);
