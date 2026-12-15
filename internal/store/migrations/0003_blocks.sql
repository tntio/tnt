-- Blocks: logical disks owned by projects.
--
-- A block's metadata lives here; the bytes live in the object store. The
-- objects are immutable and keyed by lineage, ticket and UUID, and a
-- manifest describes the extents of one published version.

CREATE TABLE blocks (
  id                TEXT NOT NULL PRIMARY KEY,
  name              TEXT NOT NULL,
  project_id        TEXT NOT NULL REFERENCES projects (id) ON DELETE CASCADE,
  size_bytes        INTEGER NOT NULL CHECK (size_bytes > 0),
  fs                TEXT NOT NULL CHECK (fs IN ('ext4', 'xfs')),
  public            INTEGER NOT NULL DEFAULT 0 CHECK (public IN (0, 1)),
  parent_id         TEXT,
  box_id            TEXT REFERENCES boxes (id) ON DELETE SET NULL,
  state             TEXT NOT NULL DEFAULT 'detached'
    CHECK (state IN ('detached', 'attached')),
  lineage_id        TEXT NOT NULL,
  head_manifest_key TEXT NOT NULL DEFAULT '',
  writer_id         TEXT NOT NULL DEFAULT '',
  ticket            TEXT NOT NULL DEFAULT '',
  lease_expires_at  TEXT,
  -- Writer lease epoch: bumped on every claim, release, failure or recovery.
  lease_epoch       INTEGER NOT NULL DEFAULT 0,
  -- The last writer that failed or was fenced out, for inspection.
  failed_writer_id  TEXT NOT NULL DEFAULT '',
  failed_ticket     TEXT NOT NULL DEFAULT '',
  failed_at         TEXT,
  failed_reason     TEXT NOT NULL DEFAULT '',
  created_at        TEXT NOT NULL
);

CREATE INDEX blocks_project ON blocks (project_id);
CREATE INDEX blocks_public ON blocks (public);
CREATE INDEX blocks_box ON blocks (box_id);
CREATE INDEX blocks_lease ON blocks (lease_expires_at);

-- A published manifest.
--
-- The key is the object-store key of the manifest object. Fork shares the
-- parent's manifest, so the row is keyed by the manifest and not by the
-- block. A block's head is the manifest it currently points at.
CREATE TABLE block_manifests (
  key        TEXT NOT NULL PRIMARY KEY,
  block_id   TEXT NOT NULL,
  json       TEXT NOT NULL,
  size       INTEGER NOT NULL,
  sha256     TEXT NOT NULL DEFAULT '',
  created_at TEXT NOT NULL
);

CREATE INDEX block_manifests_block ON block_manifests (block_id);

-- The pack objects a manifest references.
CREATE TABLE block_manifest_objects (
  manifest_key  TEXT NOT NULL REFERENCES block_manifests (key) ON DELETE CASCADE,
  object_key    TEXT NOT NULL,
  size          INTEGER NOT NULL,
  sha256        TEXT NOT NULL DEFAULT '',
  -- The block that produced this pack. Inherited packs keep their
  -- producer so compaction never rewrites shared parent/sibling packs.
  owner_block_id TEXT NOT NULL DEFAULT '',
  PRIMARY KEY (manifest_key, object_key)
);

-- Objects a writer has staged for upload under its current ticket.
CREATE TABLE block_staged (
  block_id   TEXT NOT NULL REFERENCES blocks (id) ON DELETE CASCADE,
  ticket     TEXT NOT NULL,
  object_key TEXT NOT NULL,
  size       INTEGER NOT NULL,
  sha256     TEXT NOT NULL DEFAULT '',
  kind       TEXT NOT NULL DEFAULT 'pack',
  -- Multipart upload metadata for staged objects above the multipart threshold.
  mode       TEXT NOT NULL DEFAULT 'single' CHECK (mode IN ('single', 'multipart')),
  upload_id  TEXT NOT NULL DEFAULT '',
  part_size  INTEGER NOT NULL DEFAULT 0,
  created_at TEXT NOT NULL,
  PRIMARY KEY (block_id, ticket, object_key)
);

CREATE INDEX block_staged_ticket ON block_staged (block_id, ticket);

-- Persistent GC marks. first_unreferenced_at is preserved across restarts;
-- status is marked -> deleting -> deleted.
CREATE TABLE block_gc_objects (
  object_key            TEXT NOT NULL PRIMARY KEY,
  first_unreferenced_at TEXT NOT NULL,
  last_checked_at       TEXT NOT NULL,
  status                TEXT NOT NULL DEFAULT 'marked'
    CHECK (status IN ('marked', 'deleting', 'deleted')),
  deleted_at            TEXT
);

CREATE INDEX block_gc_objects_status ON block_gc_objects (status, first_unreferenced_at);

-- Retirement records and completion proofs for deleted blocks.
CREATE TABLE block_retirements (
  id           TEXT NOT NULL PRIMARY KEY,
  block_id     TEXT NOT NULL,
  block_name   TEXT NOT NULL,
  project_id   TEXT NOT NULL,
  deleted_at   TEXT NOT NULL,
  status       TEXT NOT NULL DEFAULT 'pending'
    CHECK (status IN ('pending', 'complete')),
  completed_at TEXT
);

CREATE INDEX block_retirements_status ON block_retirements (status, deleted_at);

CREATE TABLE block_retirement_objects (
  retirement_id TEXT NOT NULL REFERENCES block_retirements (id) ON DELETE CASCADE,
  object_key    TEXT NOT NULL,
  PRIMARY KEY (retirement_id, object_key)
);

-- Store-wide epoch, global fence flag and persisted maintenance timestamps.
CREATE TABLE block_store_meta (
  name  TEXT NOT NULL PRIMARY KEY,
  value TEXT NOT NULL
);

-- Read-only mounts pin a published head so GC and manifest pruning keep
-- the packs that mount is reading. A pin is an independent lease and is
-- not deleted when the block it came from is deleted.
CREATE TABLE block_readers (
  id                TEXT NOT NULL PRIMARY KEY,
  block_id          TEXT NOT NULL,
  -- The caller's project. A pin outlives the block it was created from,
  -- so this is what still authorizes refresh/release after deletion.
  project_id        TEXT NOT NULL DEFAULT '',
  head_manifest_key TEXT NOT NULL DEFAULT '',
  created_at        TEXT NOT NULL,
  expires_at        TEXT NOT NULL
);

CREATE INDEX block_readers_block ON block_readers (block_id);
CREATE INDEX block_readers_expires ON block_readers (expires_at);
