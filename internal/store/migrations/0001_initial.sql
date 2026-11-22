-- The platform's first database schema.
--
-- This is the shape the state takes: the records the platform keeps, with
-- the types and the constraints the code already relies on.
--
-- The migration format is the one Loop uses: numbered .sql files, applied
-- in order, each one recorded in schema_migrations.
--
-- Times are RFC 3339 text, because that is what the API hands out.
-- SQLite has no date type of its own.
--
-- The connection must enable foreign keys: `PRAGMA foreign_keys = ON`.
-- The platform and the gateway open the same file, and the schema is the
-- last line of defence for the rules they enforce.

CREATE TABLE schema_migrations (
  version    TEXT NOT NULL,
  name       TEXT NOT NULL,
  applied_at TEXT NOT NULL,
  PRIMARY KEY (version)
);

-- A project.
--
-- A project is a key pair. The platform keeps the public half and
-- nothing else — the private key never comes here — and the id is
-- derived from that public key, so the same key always names the same
-- project.
--
-- The name is what a person calls the project. It is not identity, and
-- a project is not a user: there is no login, no OS account and no
-- password, because the key is the whole credential.
--
-- System marks the platform's own project — tnt itself. It is the one
-- project that may run the fleet commands; an operator sets the flag in
-- the database.
CREATE TABLE projects (
  id         TEXT NOT NULL PRIMARY KEY,
  name       TEXT NOT NULL,
  public_key TEXT NOT NULL,
  system     INTEGER NOT NULL DEFAULT 0 CHECK (system IN (0, 1)),
  created_at TEXT NOT NULL
);

CREATE INDEX projects_name ON projects (name);

-- A pool of machines.
--
-- Nothing is keyed by the name: a person reads it, and the name is how a
-- fleet is addressed by the commands. Created_at is the creation order,
-- and it decides which fleet a new box goes into: a non-public fleet
-- first, and the newest of those; only when every fleet the project may
-- use is public does a public one get the box. The choice is made once —
-- a fleet without room leaves the box waiting rather than falling back
-- to another fleet.
--
-- The oversubscription ratio is how full a machine of this fleet may get.
-- Zero means the default — one — and the platform reads it that way.
CREATE TABLE fleets (
  id                    TEXT NOT NULL PRIMARY KEY,
  name                  TEXT NOT NULL,
  public                INTEGER NOT NULL DEFAULT 0 CHECK (public IN (0, 1)),
  created_at            TEXT NOT NULL,
  idle_minutes          INTEGER NOT NULL DEFAULT 0 CHECK (idle_minutes >= 0),
  cpus                  INTEGER NOT NULL DEFAULT 0 CHECK (cpus >= 0),
  memory_mib            INTEGER NOT NULL DEFAULT 0 CHECK (memory_mib >= 0),
  oversubscription_ratio REAL NOT NULL DEFAULT 1.0
    CHECK (oversubscription_ratio >= 0)
);

CREATE UNIQUE INDEX fleets_name ON fleets (name);
CREATE INDEX fleets_created ON fleets (created_at);

-- The projects that may use a fleet.
--
-- A fleet belongs to the platform, not to a project, so membership is a
-- relation of its own rather than a column on either side.
CREATE TABLE fleet_members (
  fleet_id   TEXT NOT NULL REFERENCES fleets (id) ON DELETE CASCADE,
  project_id TEXT NOT NULL REFERENCES projects (id) ON DELETE CASCADE,
  PRIMARY KEY (fleet_id, project_id)
);

CREATE INDEX fleet_members_project ON fleet_members (project_id);

-- A machine serving a fleet.
--
-- A node is known by the fleet and its host name, so joining twice is the
-- same machine coming back rather than a second one. Disconnected_at is
-- empty while the machine holds its connection; it is when the platform
-- started the grace period before taking the machine's boxes away.
CREATE TABLE nodes (
  id              TEXT NOT NULL PRIMARY KEY,
  fleet_id        TEXT NOT NULL REFERENCES fleets (id) ON DELETE RESTRICT,
  host            TEXT NOT NULL,
  state           TEXT NOT NULL CHECK (state IN ('ready', 'lost')),
  last_seen       TEXT NOT NULL,
  disconnected_at TEXT,
  cpus            INTEGER NOT NULL DEFAULT 0 CHECK (cpus >= 0),
  memory_mib      INTEGER NOT NULL DEFAULT 0 CHECK (memory_mib >= 0),
  shared_fs       INTEGER NOT NULL DEFAULT 0 CHECK (shared_fs IN (0, 1)),
  UNIQUE (fleet_id, host)
);

CREATE INDEX nodes_fleet ON nodes (fleet_id);

-- A sandbox.
--
-- A box belongs to one project and lives in one fleet; it runs on one
-- machine of that fleet, or on none while it waits for capacity.
--
-- The name is a label the project gave the box, and it is not unique: two
-- boxes of the same project may carry the same name, and the id is what
-- tells them apart. The client asks for the id when a name is not enough.
CREATE TABLE boxes (
  id         TEXT NOT NULL PRIMARY KEY,
  name       TEXT NOT NULL,
  state      TEXT NOT NULL
    CHECK (state IN ('running', 'suspend', 'error', 'waiting_capacity')),
  project_id TEXT NOT NULL REFERENCES projects (id) ON DELETE RESTRICT,
  fleet_id   TEXT NOT NULL REFERENCES fleets (id) ON DELETE RESTRICT,
  node_id    TEXT REFERENCES nodes (id) ON DELETE RESTRICT
);

CREATE INDEX boxes_project ON boxes (project_id);
CREATE INDEX boxes_fleet ON boxes (fleet_id);
CREATE INDEX boxes_node ON boxes (node_id);
CREATE INDEX boxes_state ON boxes (state);

-- What happened to a box.
--
-- The state says where the box is; these say how it got there. The store
-- keeps the last ten per box, and the table holds those: created_at says
-- in which order they happened.
CREATE TABLE box_events (
  box_id     TEXT NOT NULL REFERENCES boxes (id) ON DELETE CASCADE,
  created_at TEXT NOT NULL,
  kind       TEXT NOT NULL,
  message    TEXT NOT NULL DEFAULT '',
  PRIMARY KEY (box_id, created_at)
);

-- A way into a port of a box.
--
-- A publish is a name the gateway resolves back to a box and a port. It
-- belongs to the project that asked for it. Which machine carries the
-- box is the box's own business: the machine is read from boxes.node_id,
-- so a publish follows the box when it moves.
-- A publish is one client's way in: a name the gateway can resolve.
--
-- Two kinds: a port of the box, or the box itself. A shell publish has no
-- port -- the session runs in the box, not in a port of it.
CREATE TABLE publishes (
  id         TEXT NOT NULL PRIMARY KEY,
  box_id     TEXT NOT NULL REFERENCES boxes (id) ON DELETE CASCADE,
  port       INTEGER,
  kind       TEXT NOT NULL DEFAULT 'port' CHECK (kind IN ('port', 'shell')),
  project_id TEXT NOT NULL REFERENCES projects (id) ON DELETE RESTRICT,
  created_at TEXT NOT NULL,
  CHECK (
    (kind = 'port' AND port BETWEEN 1 AND 65535) OR
    (kind = 'shell' AND port IS NULL)
  )
);

CREATE INDEX publishes_box ON publishes (box_id);
CREATE INDEX publishes_project ON publishes (project_id);

-- A client certificate the platform signed.
--
-- The gateway looks a certificate up by serial number on every handshake,
-- which is how a revoked one stops working before it expires. An expired
-- record is kept for a day and then dropped; a revocation of it still
-- means something while it is alive.
CREATE TABLE certificates (
  serial     TEXT NOT NULL PRIMARY KEY,
  project_id TEXT NOT NULL REFERENCES projects (id) ON DELETE CASCADE,
  issued_at  TEXT NOT NULL,
  expires_at TEXT NOT NULL,
  revoked_at TEXT
);

CREATE INDEX certificates_project ON certificates (project_id, expires_at);
CREATE INDEX certificates_expiry ON certificates (expires_at);

-- A client connection into a box, right now.
--
-- This is not an event: an event is history, and a connection is now. The
-- gateway writes these and says it is still there; a connection whose
-- gateway has been silent too long is dropped by the platform.
CREATE TABLE connections (
  id         TEXT NOT NULL PRIMARY KEY,
  box_id     TEXT NOT NULL REFERENCES boxes (id) ON DELETE CASCADE,
  publish_id TEXT REFERENCES publishes (id) ON DELETE CASCADE,
  project_id TEXT REFERENCES projects (id) ON DELETE SET NULL,
  client     TEXT NOT NULL DEFAULT '',
  since      TEXT NOT NULL,
  last_seen  TEXT NOT NULL,
  gateway    TEXT NOT NULL DEFAULT ''
);

CREATE INDEX connections_box ON connections (box_id);
CREATE INDEX connections_publish ON connections (publish_id);
CREATE INDEX connections_gateway ON connections (gateway);

-- The nonces that have been used.
--
-- A request carries a nonce, and the platform refuses one it has seen
-- before: that is what makes a signature single use. The rows are short
-- lived — as long as the signature they belong to could still be
-- accepted — and are dropped after that.
CREATE TABLE request_nonces (
  project_id TEXT NOT NULL REFERENCES projects (id) ON DELETE CASCADE,
  nonce      TEXT NOT NULL,
  at         TEXT NOT NULL,
  PRIMARY KEY (project_id, nonce)
);

CREATE INDEX request_nonces_at ON request_nonces (at);
