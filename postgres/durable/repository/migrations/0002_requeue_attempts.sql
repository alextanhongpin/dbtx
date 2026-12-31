-- Remembers how many attempts an execution was submitted with, so that every
-- requeue grants the same number. An execution that was requeued before this
-- migration keeps its current max_attempts as the grant.
ALTER TABLE durable.executions ADD COLUMN IF NOT EXISTS requeue_attempts integer;
