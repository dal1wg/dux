package worker

import (
	"testing"

	"dux/internal/domain/workflow"
	"dux/internal/store"
)

func TestJobExpiryDisposition(t *testing.T) {
	state, outcome, code := jobExpiryDisposition(store.JobClassRead)
	if state != string(workflow.JobFailed) || outcome != string(workflow.JobFailed) || code != "RUN_DEADLINE_EXCEEDED" {
		t.Fatalf("read disposition = %s/%s/%s", state, outcome, code)
	}
	state, outcome, code = jobExpiryDisposition(store.JobClassWrite)
	if state != string(workflow.JobUnknown) || outcome != string(workflow.JobUnknown) || code != "RUN_DEADLINE_EXCEEDED" {
		t.Fatalf("write disposition = %s/%s/%s", state, outcome, code)
	}
}
