-- Disable the enforcement of foreign-keys constraints
PRAGMA foreign_keys = off;
-- Drop "naming_assignments" table
DROP TABLE `naming_assignments`;
-- Enable back the enforcement of foreign-keys constraints
PRAGMA foreign_keys = on;
