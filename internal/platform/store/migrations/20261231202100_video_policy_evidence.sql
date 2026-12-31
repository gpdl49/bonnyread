ALTER TABLE downloads ADD COLUMN release_metadata json NULL;
ALTER TABLE grab_decisions ADD COLUMN profile_generation integer NOT NULL DEFAULT 0;

CREATE TABLE profile_generations (
  id integer NOT NULL PRIMARY KEY,
  generation integer NOT NULL
);
