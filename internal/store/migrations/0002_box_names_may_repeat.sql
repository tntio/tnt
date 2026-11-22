-- Box names may repeat.
--
-- A name is a label a person gives a box; the id is what the API takes.
-- Two boxes of the same project may carry the same name now, and the
-- client says so when a name is used: it asks for the id.
--
-- SQLite cannot drop a table-level UNIQUE constraint, so the table is
-- built again. The three tables that point at the boxes are built again
-- with it, so that no row is lost on the way: the rows are copied into
-- the new tables first, and the old ones are emptied and dropped after.
--
-- The old tables are emptied from the inside out — the connections
-- first, the boxes last — because a row that is deleted takes its
-- children with it, and the children have to be there to be taken.

CREATE TABLE boxes_new (
  id         TEXT NOT NULL PRIMARY KEY,
  name       TEXT NOT NULL,
  state      TEXT NOT NULL
    CHECK (state IN ('running', 'suspend', 'error', 'waiting_capacity')),
  project_id TEXT NOT NULL REFERENCES projects (id) ON DELETE RESTRICT,
  fleet_id   TEXT NOT NULL REFERENCES fleets (id) ON DELETE RESTRICT,
  node_id    TEXT REFERENCES nodes (id) ON DELETE RESTRICT
);

CREATE TABLE box_events_new (
  box_id     TEXT NOT NULL REFERENCES boxes_new (id) ON DELETE CASCADE,
  created_at TEXT NOT NULL,
  kind       TEXT NOT NULL,
  message    TEXT NOT NULL DEFAULT '',
  PRIMARY KEY (box_id, created_at)
);

CREATE TABLE publishes_new (
  id         TEXT NOT NULL PRIMARY KEY,
  box_id     TEXT NOT NULL REFERENCES boxes_new (id) ON DELETE CASCADE,
  port       INTEGER NOT NULL CHECK (port BETWEEN 1 AND 65535),
  project_id TEXT NOT NULL REFERENCES projects (id) ON DELETE RESTRICT,
  created_at TEXT NOT NULL
);

CREATE TABLE connections_new (
  id         TEXT NOT NULL PRIMARY KEY,
  box_id     TEXT NOT NULL REFERENCES boxes_new (id) ON DELETE CASCADE,
  publish_id TEXT REFERENCES publishes_new (id) ON DELETE CASCADE,
  project_id TEXT REFERENCES projects (id) ON DELETE SET NULL,
  client     TEXT NOT NULL DEFAULT '',
  since      TEXT NOT NULL,
  last_seen  TEXT NOT NULL,
  gateway    TEXT NOT NULL DEFAULT ''
);

INSERT INTO boxes_new (id, name, state, project_id, fleet_id, node_id)
  SELECT id, name, state, project_id, fleet_id, node_id FROM boxes;

INSERT INTO box_events_new (box_id, created_at, kind, message)
  SELECT box_id, created_at, kind, message FROM box_events;

INSERT INTO publishes_new (id, box_id, port, project_id, created_at)
  SELECT id, box_id, port, project_id, created_at FROM publishes;

INSERT INTO connections_new (id, box_id, publish_id, project_id, client,
                              since, last_seen, gateway)
  SELECT id, box_id, publish_id, project_id, client, since, last_seen, gateway
  FROM connections;

DELETE FROM connections;
DELETE FROM box_events;
DELETE FROM publishes;
DELETE FROM boxes;

DROP TABLE connections;
DROP TABLE box_events;
DROP TABLE publishes;
DROP TABLE boxes;

ALTER TABLE boxes_new RENAME TO boxes;
ALTER TABLE box_events_new RENAME TO box_events;
ALTER TABLE publishes_new RENAME TO publishes;
ALTER TABLE connections_new RENAME TO connections;

CREATE INDEX boxes_project ON boxes (project_id);
CREATE INDEX boxes_fleet ON boxes (fleet_id);
CREATE INDEX boxes_node ON boxes (node_id);
CREATE INDEX boxes_state ON boxes (state);
CREATE INDEX publishes_box ON publishes (box_id);
CREATE INDEX publishes_project ON publishes (project_id);
CREATE INDEX connections_box ON connections (box_id);
CREATE INDEX connections_publish ON connections (publish_id);
CREATE INDEX connections_gateway ON connections (gateway);
