-- A box reports intermediate states while a start or stop request is being
-- carried out by its machine: the API answers at once and the box says so.

ALTER TABLE boxes
  MODIFY COLUMN state ENUM('starting', 'running', 'stopping', 'suspend', 'error', 'waiting_capacity') NOT NULL;
