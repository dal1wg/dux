package minion

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"
)

func openTestExecutor(t *testing.T) *Executor {
	t.Helper()
	j, err := OpenJournal(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatalf("open journal: %v", err)
	}
	t.Cleanup(func() { _ = j.Close() })
	return NewExecutor(j)
}

func TestExecutorDeduplicatesAndWhitelists(t *testing.T) {
	exec := openTestExecutor(t)
	var calls atomic.Int32
	exec.Register("discover", ActionClassRead, func(ctx context.Context, d Dispatch) (string, []byte, string, error) {
		calls.Add(1)
		return OutcomeSucceeded, []byte(`{"ok":true}`), "", nil
	})
	ctx := context.Background()
	d := Dispatch{JobID: "job-1", Attempt: 1, Action: "discover", ParamsDigest: "digest-1", TypedParams: []byte(`{}`)}

	first, dup, err := exec.Handle(ctx, d)
	if err != nil || dup || first.Outcome != OutcomeSucceeded || calls.Load() != 1 {
		t.Fatalf("first handle = %+v dup=%v err=%v calls=%d", first, dup, err, calls.Load())
	}
	sum := sha256.Sum256(first.Payload)
	if first.EvidenceDigest != hex.EncodeToString(sum[:]) || first.ResultID == "" {
		t.Fatalf("evidence/result id = %+v", first)
	}
	second, dup, err := exec.Handle(ctx, d)
	if err != nil || !dup || second.ResultID != first.ResultID || calls.Load() != 1 {
		t.Fatalf("duplicate handle = %+v dup=%v err=%v calls=%d", second, dup, err, calls.Load())
	}
	// Different digest for the same job id is a conflict, action not executed.
	mismatch, dup, err := exec.Handle(ctx, Dispatch{JobID: "job-1", Attempt: 1, Action: "discover", ParamsDigest: "digest-2"})
	if !errors.Is(err, ErrDigestMismatch) || dup || mismatch.ErrorCode != "PARAMS_DIGEST_MISMATCH" || calls.Load() != 1 {
		t.Fatalf("mismatch = %+v dup=%v err=%v", mismatch, dup, err)
	}
	// Unknown action is rejected before touching the journal.
	denied, dup, err := exec.Handle(ctx, Dispatch{JobID: "job-2", Attempt: 1, Action: "shell", ParamsDigest: "digest-3"})
	if err != nil || dup || denied.Outcome != OutcomeFailed || denied.ErrorCode != "ACTION_NOT_ALLOWED" {
		t.Fatalf("unknown action = %+v dup=%v err=%v", denied, dup, err)
	}
}

func TestExecutorDeadlinePanicAndWriteUnknown(t *testing.T) {
	exec := openTestExecutor(t)
	ctx := context.Background()
	var ran atomic.Bool
	exec.Register("slow", ActionClassRead, func(ctx context.Context, d Dispatch) (string, []byte, string, error) {
		ran.Store(true)
		return OutcomeSucceeded, nil, "", nil
	})
	past := time.Now().Add(-time.Second)
	res, _, err := exec.Handle(ctx, Dispatch{JobID: "deadline", Attempt: 1, Action: "slow", ParamsDigest: "d", Deadline: past})
	if err != nil || res.Outcome != OutcomeFailed || res.ErrorCode != "DEADLINE_EXCEEDED" || ran.Load() {
		t.Fatalf("expired deadline = %+v err=%v ran=%v", res, err, ran.Load())
	}
	exec.Register("panic", ActionClassRead, func(ctx context.Context, d Dispatch) (string, []byte, string, error) {
		panic("boom")
	})
	res, _, err = exec.Handle(ctx, Dispatch{JobID: "panic", Attempt: 1, Action: "panic", ParamsDigest: "d2"})
	if err != nil || res.Outcome != OutcomeFailed || res.ErrorCode != "ACTION_PANIC" {
		t.Fatalf("panic = %+v err=%v", res, err)
	}
	exec.Register("write-timeout", ActionClassWrite, func(ctx context.Context, d Dispatch) (string, []byte, string, error) {
		<-ctx.Done()
		return OutcomeFailed, nil, "", ctx.Err()
	})
	short, cancel := context.WithTimeout(ctx, 100*time.Millisecond)
	defer cancel()
	res, _, err = exec.Handle(short, Dispatch{JobID: "write-timeout", Attempt: 1, Action: "write-timeout", ParamsDigest: "d3"})
	if err != nil || res.Outcome != OutcomeUnknown || res.ErrorCode != "RESULT_UNKNOWN" {
		t.Fatalf("write timeout = %+v err=%v", res, err)
	}
}

type failingJournal struct {
	err error
}

func (f failingJournal) Begin(ctx context.Context, jobID string, attempt uint32, digest, actionClass string, now time.Time) (*JournalRecord, bool, error) {
	return nil, false, f.err
}
func (f failingJournal) Complete(ctx context.Context, jobID, resultID, outcome, errorCode, evidenceDigest string, payload []byte, now time.Time) error {
	return f.err
}
func (f failingJournal) Ack(ctx context.Context, resultID string, now time.Time) (bool, error) {
	return false, f.err
}
func (f failingJournal) Pending(ctx context.Context) ([]JournalRecord, error) { return nil, f.err }
func (f failingJournal) Get(ctx context.Context, jobID string) (*JournalRecord, error) {
	return nil, f.err
}

func TestExecutorDiskFullRejectsWithoutExecution(t *testing.T) {
	exec := NewExecutor(failingJournal{err: ErrDiskFull})
	var calls atomic.Int32
	exec.Register("discover", ActionClassRead, func(ctx context.Context, d Dispatch) (string, []byte, string, error) {
		calls.Add(1)
		return OutcomeSucceeded, nil, "", nil
	})
	res, dup, err := exec.Handle(context.Background(), Dispatch{JobID: "job-full", Attempt: 1, Action: "discover", ParamsDigest: "d"})
	if !errors.Is(err, ErrDiskFull) || dup {
		t.Fatalf("disk full handle dup=%v err=%v", dup, err)
	}
	if res.Outcome != OutcomeFailed || res.ErrorCode != "DISK_FULL" || calls.Load() != 0 {
		t.Fatalf("disk full result = %+v calls=%d", res, calls.Load())
	}
}
