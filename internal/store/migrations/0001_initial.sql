-- The platform's first database schema.
--
-- This is the shape the state takes: the records the platform keeps, with
-- the types and the constraints the code already relies on.
--
-- The migration format is the one Loop uses: numbered .sql files, applied
-- in order, each one recorded in schema_migrations.
--
-- Times are RFC 3339 text, because that is what the API hands out and a
-- fixed-width string sorts the same way everywhere.
--
-- The schema targets MySQL 8 and TiDB. Indexes are declared in the table
-- so the whole schema is one short DDL batch.

CREATE TABLE schema_migrations (
  version    VARCHAR(64) NOT NULL,
  name       VARCHAR(255) NOT NULL,
  applied_at VARCHAR(64) NOT NULL,
  PRIMARY KEY (version)
);

-- A project.
CREATE TABLE projects (
  id         VARCHAR(128) NOT NULL,
  name       VARCHAR(255) NOT NULL,
  public_key VARCHAR(1024) NOT NULL,
  `system`   TINYINT NOT NULL DEFAULT 0,
  created_at VARCHAR(64) NOT NULL,
  PRIMARY KEY (id),
  KEY projects_name (name)
);

-- A pool of machines.
--
-- Seq is the insertion order, a tie-breaker for fleets created in the
-- same second.
CREATE TABLE fleets (
  id                     VARCHAR(128) NOT NULL,
  seq                    BIGINT NOT NULL AUTO_INCREMENT UNIQUE,
  name                   VARCHAR(255) NOT NULL,
  public                 TINYINT NOT NULL DEFAULT 0,
  created_at             VARCHAR(64) NOT NULL,
  idle_minutes           BIGINT NOT NULL DEFAULT 0,
  cpus                   BIGINT NOT NULL DEFAULT 0,
  memory_mib             BIGINT NOT NULL DEFAULT 0,
  oversubscription_ratio DOUBLE NOT NULL DEFAULT 1.0,
  PRIMARY KEY (id),
  UNIQUE KEY fleets_name (name),
  KEY fleets_created (created_at)
);

-- The projects that may use a fleet.
CREATE TABLE fleet_members (
  fleet_id   VARCHAR(128) NOT NULL,
  project_id VARCHAR(128) NOT NULL,
  PRIMARY KEY (fleet_id, project_id),
  KEY fleet_members_project (project_id),
  FOREIGN KEY (fleet_id) REFERENCES fleets (id) ON DELETE CASCADE,
  FOREIGN KEY (project_id) REFERENCES projects (id) ON DELETE CASCADE
);

-- A machine serving a fleet.
CREATE TABLE nodes (
  id              VARCHAR(128) NOT NULL,
  fleet_id        VARCHAR(128) NOT NULL,
  host            VARCHAR(255) NOT NULL,
  state           ENUM('ready', 'lost') NOT NULL,
  last_seen       VARCHAR(64) NOT NULL,
  disconnected_at VARCHAR(64),
  cpus            BIGINT NOT NULL DEFAULT 0,
  memory_mib      BIGINT NOT NULL DEFAULT 0,
  shared_fs       TINYINT NOT NULL DEFAULT 0,
  PRIMARY KEY (id),
  UNIQUE KEY nodes_fleet_host (fleet_id, host),
  KEY nodes_fleet (fleet_id),
  FOREIGN KEY (fleet_id) REFERENCES fleets (id) ON DELETE RESTRICT
);

-- A sandbox.
CREATE TABLE boxes (
  id         VARCHAR(128) NOT NULL,
  name       VARCHAR(255) NOT NULL,
  state      ENUM('starting', 'running', 'stopping', 'suspend', 'error', 'waiting_capacity') NOT NULL,
  project_id VARCHAR(128) NOT NULL,
  fleet_id   VARCHAR(128) NOT NULL,
  node_id    VARCHAR(128),
  PRIMARY KEY (id),
  KEY boxes_project (project_id),
  KEY boxes_fleet (fleet_id),
  KEY boxes_node (node_id),
  KEY boxes_state (state),
  FOREIGN KEY (project_id) REFERENCES projects (id) ON DELETE RESTRICT,
  FOREIGN KEY (fleet_id) REFERENCES fleets (id) ON DELETE RESTRICT,
  FOREIGN KEY (node_id) REFERENCES nodes (id) ON DELETE RESTRICT
);

-- What happened to a box.
CREATE TABLE box_events (
  box_id     VARCHAR(128) NOT NULL,
  created_at VARCHAR(64) NOT NULL,
  kind       VARCHAR(128) NOT NULL,
  message    TEXT NOT NULL,
  PRIMARY KEY (box_id, created_at),
  FOREIGN KEY (box_id) REFERENCES boxes (id) ON DELETE CASCADE
);

-- A way into a port of a box.
CREATE TABLE publishes (
  id         VARCHAR(128) NOT NULL,
  box_id     VARCHAR(128) NOT NULL,
  port       INT,
  kind       ENUM('port', 'shell') NOT NULL DEFAULT 'port',
  project_id VARCHAR(128) NOT NULL,
  created_at VARCHAR(64) NOT NULL,
  PRIMARY KEY (id),
  KEY publishes_box (box_id),
  KEY publishes_project (project_id),
  FOREIGN KEY (box_id) REFERENCES boxes (id) ON DELETE CASCADE,
  FOREIGN KEY (project_id) REFERENCES projects (id) ON DELETE RESTRICT
);

-- A client certificate the platform signed.
CREATE TABLE certificates (
  serial     VARCHAR(128) NOT NULL,
  project_id VARCHAR(128) NOT NULL,
  issued_at  VARCHAR(64) NOT NULL,
  expires_at VARCHAR(64) NOT NULL,
  revoked_at VARCHAR(64),
  PRIMARY KEY (serial),
  KEY certificates_project (project_id, expires_at),
  KEY certificates_expiry (expires_at),
  FOREIGN KEY (project_id) REFERENCES projects (id) ON DELETE CASCADE
);

-- A client connection into a box, right now.
CREATE TABLE connections (
  id         VARCHAR(128) NOT NULL,
  box_id     VARCHAR(128) NOT NULL,
  publish_id VARCHAR(128),
  project_id VARCHAR(128),
  client     VARCHAR(255) NOT NULL DEFAULT '',
  since      VARCHAR(64) NOT NULL,
  last_seen  VARCHAR(64) NOT NULL,
  gateway    VARCHAR(255) NOT NULL DEFAULT '',
  PRIMARY KEY (id),
  KEY connections_box (box_id),
  KEY connections_publish (publish_id),
  KEY connections_gateway (gateway),
  FOREIGN KEY (box_id) REFERENCES boxes (id) ON DELETE CASCADE,
  FOREIGN KEY (publish_id) REFERENCES publishes (id) ON DELETE CASCADE,
  FOREIGN KEY (project_id) REFERENCES projects (id) ON DELETE SET NULL
);

-- The nonces that have been used.
CREATE TABLE request_nonces (
  project_id VARCHAR(128) NOT NULL,
  nonce      VARCHAR(255) NOT NULL,
  at         VARCHAR(64) NOT NULL,
  PRIMARY KEY (project_id, nonce),
  KEY request_nonces_at (at),
  FOREIGN KEY (project_id) REFERENCES projects (id) ON DELETE CASCADE
);
