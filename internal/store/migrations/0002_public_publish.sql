-- Public publishes.
--
-- A publish was one client's way in: a name the gateway resolved back to
-- a box and a port, and a client certificate said who was asking. A
-- public publish is a way in for anybody: the gateway terminates TLS
-- with the wildcard certificate, does not ask for a client certificate,
-- and forwards the bytes.
--
-- The name is the address, not a credential. `public` says which kind of
-- publish this is; the name itself is in `id`, because it is the label
-- the gateway sees in SNI.
ALTER TABLE publishes ADD COLUMN public INTEGER NOT NULL DEFAULT 0
  CHECK (public IN (0, 1));

CREATE INDEX publishes_public ON publishes (public);

-- The keys the platform's own processes share.
--
-- The gateway wakes a box by asking the platform, and the platform has
-- to know the request is the gateway's and not a stranger's. The key is
-- in the database both processes already share, which keeps it off the
-- wire and out of a config file.
CREATE TABLE internal_keys (
  name  TEXT NOT NULL PRIMARY KEY,
  value TEXT NOT NULL
);
