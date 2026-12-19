package minion

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/google/uuid"
)

// Outcome values shared with the protocol and workflow states.
const (
	OutcomeSucceeded = "succeeded"
	OutcomeFailed    = "failed"
	OutcomeUnknown   = "unknown"

	ActionClassRead  = "read"
	ActionClassWrite = "write"
)

// Dispatch is the minion-side view of a gateway Dispatch frame.
type Dispatch struct {
	JobID          string
	Attempt        uint32
	Action         string
	ParamsDigest   string
	TypedParams    []byte
	Deadline       time.Time
	ResourceFence  uint64
	BindingVersion uint64
}

// ExecutionResult is the minion-side result before wire encoding.
type ExecutionResult struct {
	JobID          string
	Attempt        uint32
	ParamsDigest   string
	ResultID       string
	Outcome        string
	ErrorCode      string
	EvidenceDigest string
	Payload        []byte
}

// ActionFunc executes one whitelisted action. It must never receive commands
// or credentials through TypedParams.
type ActionFunc func(ctx context.Context, d Dispatch) (outcome string, payload []byte, errorCode string, err error)

type actionSpec struct {
	Class string
	Fn    ActionFunc
}

// Executor persists job intent before execution, enforces the action whitelist
// and deduplicates repeated dispatches through the local journal.
type Executor struct {
	journal JobJournal
	actions map[string]actionSpec
	clock   func() time.Time
	logger  *slog.Logger
}

// NewExecutor builds an executor backed by journal.
func NewExecutor(journal JobJournal) *Executor {
	return &Executor{
		journal: journal,
		actions: map[string]actionSpec{},
		clock:   time.Now,
		logger:  slog.Default(),
	}
}

// Register adds a whitelisted action and its class (read or write).
func (e *Executor) Register(action, class string, fn ActionFunc) {
	if class != ActionClassWrite {
		class = ActionClassRead
	}
	e.actions[action] = actionSpec{Class: class, Fn: fn}
}

// Journal returns the executor's journal.
func (e *Executor) Journal() JobJournal { return e.journal }

func (e *Executor) now() time.Time {
	return e.clock().UTC().Truncate(time.Microsecond)
}

func evidenceDigest(payload []byte) string {
	if len(payload) == 0 {
		return ""
	}
	sum := sha256.Sum256(payload)
	return hex.EncodeToString(sum[:])
}

func resultFromRecord(rec *JournalRecord) ExecutionResult {
	return ExecutionResult{
		JobID:          rec.JobID,
		Attempt:        rec.Attempt,
		ParamsDigest:   rec.ParamsDigest,
		ResultID:       rec.ResultID,
		Outcome:        rec.Outcome,
		ErrorCode:      rec.ErrorCode,
		EvidenceDigest: rec.EvidenceDigest,
		Payload:        rec.Payload,
	}
}

// Handle processes one Dispatch. It returns the result and whether it was a
// duplicate replay. A repeated job ID with a different digest returns
// ErrDigestMismatch; disk-full journal writes return ErrDiskFull and never
// invoke the action.
func (e *Executor) Handle(ctx context.Context, d Dispatch) (res ExecutionResult, duplicate bool, err error) {
	if ctx == nil {
		ctx = context.Background()
	}
	spec, ok := e.actions[d.Action]
	if !ok {
		return ExecutionResult{
			JobID:        d.JobID,
			Attempt:      d.Attempt,
			ParamsDigest: d.ParamsDigest,
			Outcome:      OutcomeFailed,
			ErrorCode:    "ACTION_NOT_ALLOWED",
		}, false, nil
	}
	now := e.now()
	rec, shouldExecute, err := e.journal.Begin(ctx, d.JobID, d.Attempt, d.ParamsDigest, spec.Class, now)
	if err != nil {
		if errors.Is(err, ErrDigestMismatch) {
			return ExecutionResult{JobID: d.JobID, Attempt: d.Attempt, ParamsDigest: d.ParamsDigest, Outcome: OutcomeFailed, ErrorCode: "PARAMS_DIGEST_MISMATCH"}, false, ErrDigestMismatch
		}
		if errors.Is(err, ErrDiskFull) {
			return ExecutionResult{JobID: d.JobID, Attempt: d.Attempt, ParamsDigest: d.ParamsDigest, Outcome: OutcomeFailed, ErrorCode: "DISK_FULL"}, false, ErrDiskFull
		}
		return ExecutionResult{JobID: d.JobID, Attempt: d.Attempt, ParamsDigest: d.ParamsDigest, Outcome: OutcomeFailed, ErrorCode: "JOURNAL_UNAVAILABLE"}, false, err
	}
	if !shouldExecute {
		return resultFromRecord(rec), true, nil
	}
	// Deadline expired before any side effect: record failure and do not run.
	if !d.Deadline.IsZero() && !now.Before(d.Deadline) {
		resultID := uuid.NewString()
		res = ExecutionResult{
			JobID:        d.JobID,
			Attempt:      d.Attempt,
			ParamsDigest: d.ParamsDigest,
			ResultID:     resultID,
			Outcome:      OutcomeFailed,
			ErrorCode:    "DEADLINE_EXCEEDED",
		}
		if err := e.complete(ctx, d.JobID, resultID, res.Outcome, res.ErrorCode, "", nil); err != nil {
			return res, false, err
		}
		return res, false, nil
	}

	actx := ctx
	var cancel context.CancelFunc
	if !d.Deadline.IsZero() {
		actx, cancel = context.WithDeadline(ctx, d.Deadline)
		defer cancel()
	}
	outcome, payload, errorCode, actionErr := callActionSafely(actx, spec.Fn, d)
	if actionErr != nil {
		if outcome == "" {
			outcome = OutcomeFailed
		}
		if errorCode == "" {
			switch {
			case errors.Is(actx.Err(), context.DeadlineExceeded):
				errorCode = "DEADLINE_EXCEEDED"
			case errors.Is(actx.Err(), context.Canceled):
				errorCode = "CANCELED"
			default:
				errorCode = "ACTION_FAILED"
			}
		}
	}
	if outcome == "" {
		outcome = OutcomeSucceeded
	}
	if spec.Class == ActionClassWrite && outcome == OutcomeFailed && actx.Err() != nil {
		// A write-class timeout/cancellation may have taken effect: unknown,
		// never auto-replayed.
		outcome = OutcomeUnknown
		errorCode = "RESULT_UNKNOWN"
	}
	switch outcome {
	case OutcomeSucceeded, OutcomeFailed, OutcomeUnknown:
	default:
		outcome = OutcomeFailed
		if errorCode == "" {
			errorCode = "INVALID_OUTCOME"
		}
	}
	resultID := uuid.NewString()
	evDigest := evidenceDigest(payload)
	res = ExecutionResult{
		JobID:          d.JobID,
		Attempt:        d.Attempt,
		ParamsDigest:   d.ParamsDigest,
		ResultID:       resultID,
		Outcome:        outcome,
		ErrorCode:      errorCode,
		EvidenceDigest: evDigest,
		Payload:        payload,
	}
	if err := e.complete(ctx, d.JobID, resultID, outcome, errorCode, evDigest, payload); err != nil {
		return res, false, err
	}
	return res, false, nil
}

// complete detaches journal persistence from an execution context that may
// already be canceled or expired, while bounding the write.
func (e *Executor) complete(ctx context.Context, jobID, resultID, outcome, errorCode, evDigest string, payload []byte) error {
	if ctx == nil {
		ctx = context.Background()
	}
	pctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	return e.journal.Complete(pctx, jobID, resultID, outcome, errorCode, evDigest, payload, e.now())
}

func callActionSafely(ctx context.Context, fn ActionFunc, d Dispatch) (outcome string, payload []byte, errorCode string, err error) {
	defer func() {
		if r := recover(); r != nil {
			outcome = OutcomeFailed
			errorCode = "ACTION_PANIC"
			err = fmt.Errorf("action %q panicked", d.Action)
		}
	}()
	return fn(ctx, d)
}
