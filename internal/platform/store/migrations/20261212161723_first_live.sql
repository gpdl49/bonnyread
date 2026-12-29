-- Create "downloads" table
CREATE TABLE `downloads` (`id` text NOT NULL, `movie_id` integer NOT NULL, `release_title` text NOT NULL, `release_id` text NOT NULL, `nzb_url` text NOT NULL, `phase` text NOT NULL DEFAULT ('submitting'), `detail` text NOT NULL DEFAULT ('queued'), `add_intent` bool NOT NULL DEFAULT (false), `client_id` text NULL, `held_client_id` text NULL, `library_path` text NULL, `source_path` text NULL, `sha256` text NULL, `size_bytes` integer NULL, `version` integer NOT NULL DEFAULT (1), PRIMARY KEY (`id`));
-- Create index "download_movie_id_release_id" to table: "downloads"
CREATE UNIQUE INDEX `download_movie_id_release_id` ON `downloads` (`movie_id`, `release_id`);
-- Create "events" table
CREATE TABLE `events` (`id` integer NOT NULL PRIMARY KEY AUTOINCREMENT, `type` text NOT NULL, `topic` text NOT NULL, `data` json NOT NULL, `created_at` datetime NOT NULL);
-- Create "media_files" table
CREATE TABLE `media_files` (`id` integer NOT NULL PRIMARY KEY AUTOINCREMENT, `movie_id` integer NOT NULL, `path` text NOT NULL, `size_bytes` integer NOT NULL, `source` text NOT NULL);
-- Create index "media_files_path_key" to table: "media_files"
CREATE UNIQUE INDEX `media_files_path_key` ON `media_files` (`path`);
-- Create "movies" table
CREATE TABLE `movies` (`id` integer NOT NULL PRIMARY KEY AUTOINCREMENT, `kind` text NOT NULL DEFAULT ('movie'), `metadata_id` text NOT NULL, `title` text NOT NULL, `year` integer NOT NULL, `slot` text NOT NULL);
-- Create index "movies_metadata_id_key" to table: "movies"
CREATE UNIQUE INDEX `movies_metadata_id_key` ON `movies` (`metadata_id`);
-- Create index "movie_kind" to table: "movies"
CREATE UNIQUE INDEX `movie_kind` ON `movies` (`kind`);
-- Create "operations" table
CREATE TABLE `operations` (`id` text NOT NULL, `request_hash` text NOT NULL, `status` integer NOT NULL, `location` text NULL, `response` json NOT NULL, `created_at` datetime NOT NULL, PRIMARY KEY (`id`));
-- Create "searches" table
CREATE TABLE `searches` (`id` text NOT NULL, `movie_id` integer NOT NULL, `state` text NOT NULL DEFAULT ('queued'), `releases` json NULL, `created_at` datetime NOT NULL, PRIMARY KEY (`id`));
-- Create "servers" table
CREATE TABLE `servers` (`id` integer NOT NULL PRIMARY KEY AUTOINCREMENT, `instance_id` text NOT NULL, `owner_name` text NOT NULL, `owner_hash` blob NOT NULL, `owner_salt` blob NOT NULL);
-- Create index "servers_instance_id_key" to table: "servers"
CREATE UNIQUE INDEX `servers_instance_id_key` ON `servers` (`instance_id`);
-- Create "sessions" table
CREATE TABLE `sessions` (`id` text NOT NULL, `expires_at` datetime NOT NULL, PRIMARY KEY (`id`));
-- Create "subjects" table
CREATE TABLE `subjects` (`id` text NOT NULL, `generation` integer NOT NULL, `job_id` integer NOT NULL, `attempt` integer NOT NULL, PRIMARY KEY (`id`));
