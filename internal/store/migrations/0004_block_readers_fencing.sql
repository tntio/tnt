-- Read-only mounts pin a published head so GC and manifest pruning keep
-- the packs that mount is reading.
CREATE TABLE block_readers (
  id                TEXT NOT NULL PRIMARY KEY,
  block_id          TEXT NOT NULL REFERENCES blocks (id) ON DELETE CASCADE,
  head_manifest_key TEXT NOT NULL DEFAULT '',
  created_at        TEXT NOT NULL,
  expires_at        TEXT NOT NULL
);

CREATE INDEX block_readers_block ON block_readers (block_id);
CREATE INDEX block_readers_expires ON block_readers (expires_at);

-- Writer lease epoch: bumped on every claim, release, failure or recovery.
-- A writer's lease carries the epoch it was granted.
ALTER TABLE blocks ADD COLUMN lease_epoch INTEGER NOT NULL DEFAULT 0;
-- The last writer that failed or was fenced out, for inspection.
ALTER TABLE blocks ADD COLUMN failed_writer_id TEXT NOT NULL DEFAULT '';
ALTER TABLE blocks ADD COLUMN failed_ticket TEXT NOT NULL DEFAULT '';
ALTER TABLE blocks ADD COLUMN failed_at TEXT;
ALTER TABLE blocks ADD COLUMN failed_reason TEXT NOT NULL DEFAULT '';
