-- Create "import_ops" table
CREATE TABLE `import_ops` (`id` text NOT NULL, `owner` text NOT NULL, `plan` json NOT NULL, `state` text NOT NULL, `evidence` json NULL, PRIMARY KEY (`id`));
-- Create index "importop_owner" to table: "import_ops"
CREATE INDEX `importop_owner` ON `import_ops` (`owner`);
-- Create index "importop_state" to table: "import_ops"
CREATE INDEX `importop_state` ON `import_ops` (`state`);
