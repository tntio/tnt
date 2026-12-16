-- Blocks: logical disks owned by projects.

CREATE TABLE blocks (
  id                VARCHAR(128) NOT NULL,
  name              VARCHAR(255) NOT NULL,
  project_id        VARCHAR(128) NOT NULL,
  size_bytes        BIGINT NOT NULL,
  fs                ENUM('ext4', 'xfs') NOT NULL,
  public            TINYINT NOT NULL DEFAULT 0,
  parent_id         VARCHAR(128),
  box_id            VARCHAR(128),
  state             ENUM('detached', 'attached') NOT NULL DEFAULT 'detached',
  head_manifest_key VARCHAR(512) NOT NULL DEFAULT '',
  writer_id         VARCHAR(255) NOT NULL DEFAULT '',
  ticket            VARCHAR(255) NOT NULL DEFAULT '',
  lease_expires_at  VARCHAR(64),
  lease_epoch       BIGINT NOT NULL DEFAULT 0,
  failed_writer_id  VARCHAR(255) NOT NULL DEFAULT '',
  failed_at         VARCHAR(64),
  failed_reason     VARCHAR(1024) NOT NULL DEFAULT '',
  created_at        VARCHAR(64) NOT NULL,
  PRIMARY KEY (id),
  KEY blocks_project (project_id),
  KEY blocks_public (public),
  KEY blocks_box (box_id),
  KEY blocks_lease (lease_expires_at),
  FOREIGN KEY (project_id) REFERENCES projects (id) ON DELETE CASCADE,
  FOREIGN KEY (box_id) REFERENCES boxes (id) ON DELETE SET NULL
);

CREATE TABLE block_staged (
  block_id   VARCHAR(128) NOT NULL,
  ticket     VARCHAR(255) NOT NULL,
  object_key VARCHAR(255) NOT NULL,
  size       BIGINT NOT NULL,
  kind       VARCHAR(32) NOT NULL DEFAULT 'pack',
  mode       ENUM('single', 'multipart') NOT NULL DEFAULT 'single',
  upload_id  VARCHAR(512) NOT NULL DEFAULT '',
  part_size  BIGINT NOT NULL DEFAULT 0,
  created_at VARCHAR(64) NOT NULL,
  PRIMARY KEY (block_id, ticket, object_key),
  KEY block_staged_ticket (block_id, ticket),
  FOREIGN KEY (block_id) REFERENCES blocks (id) ON DELETE CASCADE
);

CREATE TABLE block_gc_objects (
  object_key            VARCHAR(255) NOT NULL,
  first_unreferenced_at VARCHAR(64) NOT NULL,
  last_checked_at       VARCHAR(64) NOT NULL,
  status                ENUM('marked', 'deleting', 'deleted') NOT NULL DEFAULT 'marked',
  deleted_at            VARCHAR(64),
  PRIMARY KEY (object_key),
  KEY block_gc_objects_status (status, first_unreferenced_at)
);

CREATE TABLE block_readers (
  id                VARCHAR(128) NOT NULL,
  block_id          VARCHAR(128) NOT NULL,
  project_id        VARCHAR(128) NOT NULL DEFAULT '',
  head_manifest_key VARCHAR(512) NOT NULL DEFAULT '',
  created_at        VARCHAR(64) NOT NULL,
  expires_at        VARCHAR(64) NOT NULL,
  PRIMARY KEY (id),
  KEY block_readers_block (block_id),
  KEY block_readers_expires (expires_at)
);
