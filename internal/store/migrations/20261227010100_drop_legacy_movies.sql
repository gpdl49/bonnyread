-- bonnyread: D25 tables=extra_files,media_files,movies: the legacy movie tables are dropped; movies live in items, title_slots, item_slots and catalog_files (RDM-005)
DROP TABLE `extra_files`;
DROP TABLE `media_files`;
DROP TABLE `movies`;
