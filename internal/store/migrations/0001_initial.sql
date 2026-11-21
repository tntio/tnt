-- The platform's first database schema.
--
-- tnt keeps its state in one JSON file today. This is the shape that file
-- becomes when it moves to SQLite: the same records, with the types and
-- the constraints the code already relies on.
--
-- The migration format is the one Loop uses: numbered .sql files, applied
-- in order, each one recorded in schema_migrations. Nothing applies this
-- file yet — it is the contract the store will migrate to.
--
-- Times are RFC 3339 text, because that is what the current state file
-- stores and what the API hands out. SQLite has no date type of its own.
--
-- The connection must enable foreign keys: `PRAGMA foreign_keys = ON`.
-- The server is the only writer, and the schema is the last line of
-- defence for the rules it enforces.

CREATE TABLE schema_migrations (
  version    TEXT NOT NULL,
  name       TEXT NOT NULL,
  applied_at TEXT NOT NULL,
  PRIMARY KEY (version)
);

-- An account.
--
-- The id is identity. The token is the credential that names the account,
-- and a token is always the same account — that is why it is unique.
-- The login and the email are display names: two tokens opened by the same
-- person are two accounts that share them.
CREATE TABLE users (
  id     TEXT NOT NULL PRIMARY KEY,
  login  TEXT NOT NULL,
  email  TEXT NOT NULL,
  token  TEXT NOT NULL,
  admin  INTEGER NOT NULL DEFAULT 0 CHECK (admin IN (0, 1))
);

CREATE UNIQUE INDEX users_token ON users (token);
CREATE INDEX users_login ON users (login);

-- A pool of machines.
--
-- Nothing is keyed by the name: a person reads it, and the name is how a
-- fleet is addressed by the commands. Seq is the creation order, and it
-- decides which fleet a new box goes into — the newest one.
CREATE TABLE fleets (
  id                    TEXT NOT NULL PRIMARY KEY,
  name                  TEXT NOT NULL,
  public                INTEGER NOT NULL DEFAULT 0 CHECK (public IN (0, 1)),
  seq                   INTEGER NOT NULL,
  created_at            TEXT NOT NULL,
  idle_minutes          INTEGER NOT NULL DEFAULT 0 CHECK (idle_minutes >= 0),
  cpus                  INTEGER NOT NULL DEFAULT 0 CHECK (cpus >= 0),
  memory_mib            INTEGER NOT NULL DEFAULT 0 CHECK (memory_mib >= 0),
  oversubscription_ratio REAL NOT NULL DEFAULT 1.0
    CHECK (oversubscription_ratio > 0)
);

CREATE UNIQUE INDEX fleets_name ON fleets (name);
CREATE UNIQUE INDEX fleets_seq ON fleets (seq);

-- The accounts that may use a fleet.
--
-- A fleet belongs to the platform, not to an account, so membership is a
-- relation of its own rather than a column on either side.
CREATE TABLE fleet_members (
  fleet_id TEXT NOT NULL REFERENCES fleets (id) ON DELETE CASCADE,
  user_id  TEXT NOT NULL REFERENCES users (id) ON DELETE CASCADE,
  PRIMARY KEY (fleet_id, user_id)
);

CREATE INDEX fleet_members_user ON fleet_members (user_id);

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
-- A box belongs to one account and lives in one fleet; it runs on one
-- machine of that fleet, or on none while it waits for capacity. The
-- release_node is the machine that still has to let the box go after a
-- move: two machines must not write to one box's files.
CREATE TABLE boxes (
  id              TEXT NOT NULL PRIMARY KEY,
  name            TEXT NOT NULL,
  state           TEXT NOT NULL
    CHECK (state IN ('running', 'suspend', 'error', 'waiting_capacity')),
  owner_id        TEXT NOT NULL REFERENCES users (id) ON DELETE RESTRICT,
  fleet_id        TEXT NOT NULL REFERENCES fleets (id) ON DELETE RESTRICT,
  node_id         TEXT REFERENCES nodes (id) ON DELETE RESTRICT,
  release_node_id TEXT REFERENCES nodes (id) ON DELETE RESTRICT,
  UNIQUE (owner_id, name)
);

CREATE INDEX boxes_owner ON boxes (owner_id);
CREATE INDEX boxes_fleet ON boxes (fleet_id);
CREATE INDEX boxes_node ON boxes (node_id);
CREATE INDEX boxes_state ON boxes (state);

-- What happened to a box.
--
-- The state says where the box is; these say how it got there. The store
-- keeps the last ten per box today; the table keeps them all, and the
-- reader takes what it wants. Seq is the order within the box.
CREATE TABLE box_events (
  box_id  TEXT NOT NULL REFERENCES boxes (id) ON DELETE CASCADE,
  seq     INTEGER NOT NULL,
  at      TEXT NOT NULL,
  kind    TEXT NOT NULL,
  message TEXT NOT NULL DEFAULT '',
  PRIMARY KEY (box_id, seq)
);

CREATE INDEX box_events_at ON box_events (box_id, at);

-- A way into a port of a box.
--
-- A publish is a name the gateway resolves back to a box and a port. It
-- belongs to the account that asked for it and to the machine carrying the
-- box at the time.
CREATE TABLE publishes (
  id         TEXT NOT NULL PRIMARY KEY,
  box_id     TEXT NOT NULL REFERENCES boxes (id) ON DELETE CASCADE,
  port       INTEGER NOT NULL CHECK (port BETWEEN 1 AND 65535),
  owner_id   TEXT NOT NULL REFERENCES users (id) ON DELETE RESTRICT,
  node_id    TEXT NOT NULL REFERENCES nodes (id) ON DELETE RESTRICT,
  created_at TEXT NOT NULL
);

CREATE INDEX publishes_box ON publishes (box_id);
CREATE INDEX publishes_node ON publishes (node_id);

-- A client certificate the platform signed.
--
-- The gateway looks a certificate up by serial number on every handshake,
-- which is how a revoked one stops working before it expires. An expired
-- record is kept for a day and then dropped; a revocation of it still
-- means something while it is alive.
CREATE TABLE certificates (
  serial     TEXT NOT NULL PRIMARY KEY,
  account_id TEXT NOT NULL REFERENCES users (id) ON DELETE CASCADE,
  login      TEXT NOT NULL,
  issued_at  TEXT NOT NULL,
  expires_at TEXT NOT NULL,
  revoked_at TEXT
);

CREATE INDEX certificates_account ON certificates (account_id, expires_at);
CREATE INDEX certificates_expiry ON certificates (expires_at);

-- A client connection into a box, right now.
--
-- This is not an event: an event is history, and a connection is now. The
-- gateway writes these and says it is still there; a connection whose
-- gateway has been silent too long is dropped by the platform.
CREATE TABLE connections (
  id         TEXT NOT NULL PRIMARY KEY,
  box_id     TEXT NOT NULL REFERENCES boxes (id) ON DELETE CASCADE,
  box_name   TEXT NOT NULL DEFAULT '',
  publish_id TEXT REFERENCES publishes (id) ON DELETE CASCADE,
  account_id TEXT REFERENCES users (id) ON DELETE SET NULL,
  client     TEXT NOT NULL DEFAULT '',
  since      TEXT NOT NULL,
  last_seen  TEXT NOT NULL,
  gateway    TEXT NOT NULL DEFAULT ''
);

CREATE INDEX connections_box ON connections (box_id);
CREATE INDEX connections_publish ON connections (publish_id);
CREATE INDEX connections_gateway ON connections (gateway);
