ALTER TABLE downloads ADD COLUMN release_metadata jsonb NULL;
ALTER TABLE grab_decisions ADD COLUMN profile_generation bigint NOT NULL DEFAULT 0;

CREATE TABLE profile_generations (
  id bigint NOT NULL PRIMARY KEY,
  generation bigint NOT NULL
);
