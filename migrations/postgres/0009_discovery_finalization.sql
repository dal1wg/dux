ALTER TABLE workflow_run ADD COLUMN discovery_finalized_at TIMESTAMP(6) WITH TIME ZONE NULL;
CREATE INDEX idx_run_discovery_finalization ON workflow_run (template_id, discovery_finalized_at, completed_at, id);
CREATE INDEX idx_candidate_review_run ON candidate (review_run_id);
