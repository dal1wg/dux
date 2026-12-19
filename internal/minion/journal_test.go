package minion

import (
	"bytes"
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"
)

func openTestJournal(t *testing.T) *Journal {
	t.Helper()
	j, err := OpenJournal(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatalf("open journal: %v", err)
	}
	t.Cleanup(func() { _ = j.Close() })
	return j
}

func TestJournalBeginDedupAndDigestMismatch(t *testing.T) {
	j := openTestJournal(t)
	ctx := context.Background()
	now := time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)

	rec, run, err := j.Begin(ctx, "job-1", 1, "digest-a", "read", now)
	if err != nil || !run || rec.State != JournalStateRunning {
		t.Fatalf("first begin = %+v run=%v err=%v", rec, run, err)
	}
	// Different digest for the same job ID is rejected.
	if _, _, err := j.Begin(ctx, "job-1", 1, "digest-b", "read", now); !errors.Is(err, ErrDigestMismatch) {
		t.Fatalf("digest mismatch err = %v", err)
	}
	if err := j.Complete(ctx, "job-1", "res-1", OutcomeSucceeded, "", "ev-1", []byte("payload"), now); err != nil {
		t.Fatalf("complete: %v", err)
	}
	// Terminal duplicate returns existing result and does not re-execute.
	rec, run, err = j.Begin(ctx, "job-1", 2, "digest-a", "read", now)
	if err != nil || run || rec.State != JournalStateSucceeded || rec.ResultID != "res-1" || !bytes.Equal(rec.Payload, []byte("payload")) {
		t.Fatalf("duplicate begin = %+v run=%v err=%v", rec, run, err)
	}
}

func TestJournalCrashRecoveryByActionClass(t *testing.T) {
	j := openTestJournal(t)
	ctx := context.Background()
	now := time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)

	// A read job left running (crash) may recompute.
	if _, run, err := j.Begin(ctx, "read-job", 1, "d1", "read", now); err != nil || !run {
		t.Fatalf("begin read: run=%v err=%v", run, err)
	}
	if _, run, err := j.Begin(ctx, "read-job", 2, "d1", "read", now.Add(time.Second)); err != nil || !run {
		t.Fatalf("recompute read: run=%v err=%v", run, err)
	}
	// A write job left running (crash) becomes unknown and never re-runs.
	if _, run, err := j.Begin(ctx, "write-job", 1, "d2", "write", now); err != nil || !run {
		t.Fatalf("begin write: run=%v err=%v", run, err)
	}
	rec, run, err := j.Begin(ctx, "write-job", 2, "d2", "write", now.Add(time.Second))
	if err != nil || run || rec.State != JournalStateUnknown || rec.ErrorCode != "UNKNOWN_AFTER_CRASH" {
		t.Fatalf("crashed write begin = %+v run=%v err=%v", rec, run, err)
	}
}

func TestJournalAckClearsPayloadAndPending(t *testing.T) {
	j := openTestJournal(t)
	ctx := context.Background()
	now := time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)

	if _, _, err := j.Begin(ctx, "job-a", 1, "da", "read", now); err != nil {
		t.Fatalf("begin: %v", err)
	}
	if err := j.Complete(ctx, "job-a", "res-a", OutcomeSucceeded, "", "ev", []byte(`{"secret":"value"}`), now); err != nil {
		t.Fatalf("complete: %v", err)
	}
	pending, err := j.Pending(ctx)
	if err != nil || len(pending) != 1 || pending[0].ResultID != "res-a" || len(pending[0].Payload) == 0 {
		t.Fatalf("pending before ack = %+v err=%v", pending, err)
	}
	acked, err := j.Ack(ctx, "res-a", now.Add(time.Second))
	if err != nil || !acked {
		t.Fatalf("ack = %v err=%v", acked, err)
	}
	pending, err = j.Pending(ctx)
	if err != nil || len(pending) != 0 {
		t.Fatalf("pending after ack = %+v err=%v", pending, err)
	}
	rec, err := j.Get(ctx, "job-a")
	if err != nil || !rec.Acked || rec.Payload != nil || rec.Outcome != OutcomeSucceeded || rec.ResultID != "res-a" {
		t.Fatalf("acked record = %+v err=%v", rec, err)
	}
	// Acking an unknown result id is a no-op.
	acked, err = j.Ack(ctx, "missing", now)
	if err != nil || acked {
		t.Fatalf("ack missing = %v err=%v", acked, err)
	}
}
