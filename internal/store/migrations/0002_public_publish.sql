-- Public publishes.
ALTER TABLE publishes ADD COLUMN public TINYINT NOT NULL DEFAULT 0;

ALTER TABLE publishes ADD KEY publishes_public (public);

-- The keys the platform's own processes share.
CREATE TABLE internal_keys (
  name  VARCHAR(128) NOT NULL,
  value VARCHAR(255) NOT NULL,
  PRIMARY KEY (name)
);
