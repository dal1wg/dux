-- 0007_run_deadline.sql · PostgreSQL 14+
-- Persistent deadline for bounded read-only discovery/recheck runs.

ALTER TABLE workflow_run ADD COLUMN deadline_at TIMESTAMPTZ(6) NULL;

CREATE INDEX IF NOT EXISTS idx_workflow_run_deadline ON workflow_run (deadline_at, id);
