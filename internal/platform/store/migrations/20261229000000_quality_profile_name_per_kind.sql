-- bonnyread: D25 tables=quality_profiles: quality profile names become unique per media kind, so a PCD profile materialises one row per kind
-- Drop index "quality_profiles_name_key" from table: "quality_profiles"
DROP INDEX `quality_profiles_name_key`;
-- Create index "qualityprofile_media_kind_name" to table: "quality_profiles"
CREATE UNIQUE INDEX `qualityprofile_media_kind_name` ON `quality_profiles` (`media_kind`, `name`);
