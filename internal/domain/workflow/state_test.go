package workflow

import (
	"errors"
	"testing"
	"time"
)

func TestJobLifecycle(t *testing.T) {
	st := State{Run: RunRunning, Step: StepRunning, Job: JobQueued}
	next, err := Advance(st, Event{Kind: EventJobDispatch})
	if err != nil || next.Job != JobDispatched {
		t.Fatalf("dispatch = %+v, %v", next, err)
	}
	// Duplicate dispatch rejected; state unchanged.
	if got, err := Advance(next, Event{Kind: EventJobDispatch}); !errors.Is(err, ErrInvalidTransition) || got.Job != JobDispatched {
		t.Fatalf("duplicate dispatch = %+v, %v", got, err)
	}
	next, err = Advance(next, Event{Kind: EventJobAccept})
	if err != nil || next.Job != JobAccepted {
		t.Fatalf("accept = %+v, %v", next, err)
	}
	if next, err = Advance(next, Event{Kind: EventJobProgress}); err != nil || next.Job != JobRunning {
		t.Fatalf("progress = %+v, %v", next, err)
	}
	// Repeated progress is allowed while running.
	if next, err = Advance(next, Event{Kind: EventJobProgress}); err != nil || next.Job != JobRunning {
		t.Fatalf("second progress = %+v, %v", next, err)
	}
	next, err = Advance(next, Event{Kind: EventJobSucceed})
	if err != nil || next.Job != JobSucceeded {
		t.Fatalf("succeed = %+v, %v", next, err)
	}
	// Late progress cannot overwrite terminal state.
	got, err := Advance(next, Event{Kind: EventJobProgress, Late: true})
	if !errors.Is(err, ErrLateEvent) || got.Job != JobSucceeded {
		t.Fatalf("late progress = %+v, %v", got, err)
	}
	got, err = Advance(next, Event{Kind: EventJobFail})
	if !errors.Is(err, ErrTerminalState) || got.Job != JobSucceeded {
		t.Fatalf("terminal rewrite = %+v, %v", got, err)
	}
}

func TestLeaseExpiryPolicy(t *testing.T) {
	running := State{Job: JobRunning}
	// Read-only jobs may be retried.
	got, err := Advance(running, Event{Kind: EventJobLeaseExpired, ReadOnly: true})
	if err != nil || got.Job != JobQueued {
		t.Fatalf("readonly lease expiry = %+v, %v", got, err)
	}
	// Write-class jobs turn unknown for manual review.
	got, err = Advance(running, Event{Kind: EventJobLeaseExpired, ReadOnly: false})
	if err != nil || got.Job != JobUnknown {
		t.Fatalf("write lease expiry = %+v, %v", got, err)
	}
}

func TestStepAndRunTransitions(t *testing.T) {
	// Full happy path plus partial and needs_review.
	st := State{Run: RunQueued, Step: StepBlocked, Job: JobQueued}
	st, err := Advance(st, Event{Kind: EventStepReady})
	if err != nil || st.Step != StepReady {
		t.Fatalf("step ready = %+v, %v", st, err)
	}
	st, err = Advance(st, Event{Kind: EventRunStart})
	if err != nil || st.Run != RunRunning {
		t.Fatalf("run start = %+v, %v", st, err)
	}
	st, err = Advance(st, Event{Kind: EventStepStart})
	if err != nil || st.Step != StepRunning {
		t.Fatalf("step start = %+v, %v", st, err)
	}
	st, err = Advance(st, Event{Kind: EventStepSucceed})
	if err != nil || st.Step != StepSucceeded {
		t.Fatalf("step succeed = %+v, %v", st, err)
	}
	if _, err := Advance(st, Event{Kind: EventStepSucceed}); !errors.Is(err, ErrTerminalState) {
		t.Fatalf("terminal step rewrite = %v", err)
	}
	// Partial requires explicit permission.
	running := State{Run: RunRunning, Step: StepRunning, Job: JobRunning}
	if _, err := Advance(running, Event{Kind: EventRunPartial}); !errors.Is(err, ErrInvalidTransition) {
		t.Fatalf("partial without permission = %v", err)
	}
	partial, err := Advance(running, Event{Kind: EventRunPartial, AllowedPartial: true})
	if err != nil || partial.Run != RunPartial {
		t.Fatalf("partial = %+v, %v", partial, err)
	}
	review, err := Advance(running, Event{Kind: EventRunNeedsReview})
	if err != nil || review.Run != RunNeedsReview {
		t.Fatalf("needs_review = %+v, %v", review, err)
	}
	// Pause / resume / cancel.
	p, err := Advance(running, Event{Kind: EventRunPause})
	if err != nil || p.Run != RunPausing {
		t.Fatalf("pause = %+v, %v", p, err)
	}
	p, err = Advance(p, Event{Kind: EventRunPaused})
	if err != nil || p.Run != RunPaused {
		t.Fatalf("paused = %+v, %v", p, err)
	}
	p, err = Advance(p, Event{Kind: EventRunResume})
	if err != nil || p.Run != RunRunning {
		t.Fatalf("resume = %+v, %v", p, err)
	}
	c, err := Advance(p, Event{Kind: EventRunCancel})
	if err != nil || c.Run != RunCancelling {
		t.Fatalf("cancel = %+v, %v", c, err)
	}
	c, err = Advance(c, Event{Kind: EventRunCancelled})
	if err != nil || c.Run != RunCancelled {
		t.Fatalf("cancelled = %+v, %v", c, err)
	}
	// Errors do not mutate state.
	if got, err := Advance(running, Event{Kind: EventStepStart}); errors.Is(err, ErrInvalidTransition) {
		t.Fatalf("step start from running should be idempotent, got %+v %v", got, err)
	}
	if _, err := Advance(running, Event{Kind: "bogus"}); !errors.Is(err, ErrInvalidTransition) {
		t.Fatalf("unknown event error = %v", err)
	}
}

func TestDeadlineExpiredStrictBoundary(t *testing.T) {
	base := time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)
	if DeadlineExpired(nil, base) {
		t.Fatalf("nil deadline must not expire")
	}
	deadline := base.Add(5 * time.Minute)
	if DeadlineExpired(&deadline, base.Add(5*time.Minute-time.Microsecond)) {
		t.Fatalf("just before deadline expired")
	}
	if !DeadlineExpired(&deadline, base.Add(5*time.Minute)) {
		t.Fatalf("exact deadline must be expired")
	}
	if !DeadlineExpired(&deadline, base.Add(5*time.Minute+time.Second)) {
		t.Fatalf("after deadline must be expired")
	}
}
