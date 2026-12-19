ALTER TABLE workflow_run ADD COLUMN discovery_finalized_at DATETIME(6) NULL;
CREATE INDEX idx_run_discovery_finalization ON workflow_run (template_id, discovery_finalized_at, completed_at, id);
CREATE INDEX idx_candidate_review_run ON candidate (review_run_id);
