-- The store no longer keeps a snapshot of the platform in memory, so the
-- version counter that guarded that snapshot is not needed any more.

DROP TABLE IF EXISTS state_version;
