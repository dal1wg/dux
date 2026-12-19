-- 0007_run_deadline.sql · MySQL 8.0+
-- Persistent deadline for bounded read-only discovery/recheck runs.

ALTER TABLE workflow_run ADD COLUMN deadline_at DATETIME(6) NULL;

CREATE INDEX idx_workflow_run_deadline ON workflow_run (deadline_at, id);
