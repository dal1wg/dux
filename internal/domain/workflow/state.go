// Package workflow defines the pure run/step/job state machine. It has no
// database or transport dependencies.
package workflow

import (
	"errors"
	"fmt"
	"time"
)

// RunState is the lifecycle state of a workflow run.
type RunState string

// Run states from the workflow design.
const (
	RunQueued      RunState = "queued"
	RunRunning     RunState = "running"
	RunPausing     RunState = "pausing"
	RunPaused      RunState = "paused"
	RunCancelling  RunState = "cancelling"
	RunCancelled   RunState = "cancelled"
	RunSucceeded   RunState = "succeeded"
	RunPartial     RunState = "partial"
	RunFailed      RunState = "failed"
	RunNeedsReview RunState = "needs_review"
)

// StepState is the lifecycle state of a step within a run.
type StepState string

// Step states.
const (
	StepBlocked   StepState = "blocked"
	StepReady     StepState = "ready"
	StepRunning   StepState = "running"
	StepSucceeded StepState = "succeeded"
	StepFailed    StepState = "failed"
	StepSkipped   StepState = "skipped"
	StepUnknown   StepState = "unknown"
)

// JobState is the lifecycle state of one target job.
type JobState string

// Job states.
const (
	JobQueued     JobState = "queued"
	JobDispatched JobState = "dispatched"
	JobAccepted   JobState = "accepted"
	JobRunning    JobState = "running"
	JobSucceeded  JobState = "succeeded"
	JobFailed     JobState = "failed"
	JobUnknown    JobState = "unknown"
)

// EventKind identifies a state transition trigger.
type EventKind string

// Event kinds.
const (
	EventJobDispatch     EventKind = "job.dispatch"
	EventJobAccept       EventKind = "job.accept"
	EventJobProgress     EventKind = "job.progress"
	EventJobSucceed      EventKind = "job.succeed"
	EventJobFail         EventKind = "job.fail"
	EventJobUnknown      EventKind = "job.unknown"
	EventJobLeaseExpired EventKind = "job.lease_expired"

	EventStepReady   EventKind = "step.ready"
	EventStepStart   EventKind = "step.start"
	EventStepSucceed EventKind = "step.succeed"
	EventStepFail    EventKind = "step.fail"
	EventStepUnknown EventKind = "step.unknown"
	EventStepSkip    EventKind = "step.skip"

	EventRunStart       EventKind = "run.start"
	EventRunSucceed     EventKind = "run.succeed"
	EventRunPartial     EventKind = "run.partial"
	EventRunFail        EventKind = "run.fail"
	EventRunNeedsReview EventKind = "run.needs_review"
	EventRunPause       EventKind = "run.pause"
	EventRunPaused      EventKind = "run.paused"
	EventRunResume      EventKind = "run.resume"
	EventRunCancel      EventKind = "run.cancel"
	EventRunCancelled   EventKind = "run.cancelled"
)

// State bundles the three workflow layers.
type State struct {
	Run  RunState
	Step StepState
	Job  JobState
}

// Event describes a transition request.
type Event struct {
	Kind EventKind
	// Late marks a stale progress or result frame; it must never overwrite a
	// terminal state.
	Late bool
	// ReadOnly allows limited lease-expiry retry back to queued. Write-class
	// actions turn unknown instead of retrying.
	ReadOnly bool
	// AllowedPartial permits running -> partial.
	AllowedPartial bool
}

// State machine errors.
var (
	ErrInvalidTransition = errors.New("workflow: invalid transition")
	ErrTerminalState     = errors.New("workflow: state is already terminal")
	ErrLateEvent         = errors.New("workflow: late or stale event ignored")
)

// Terminal predicates.

func (s RunState) Terminal() bool {
	switch s {
	case RunCancelled, RunSucceeded, RunPartial, RunFailed, RunNeedsReview:
		return true
	}
	return false
}

func (s StepState) Terminal() bool {
	switch s {
	case StepSucceeded, StepFailed, StepSkipped, StepUnknown:
		return true
	}
	return false
}

func (s JobState) Terminal() bool {
	switch s {
	case JobSucceeded, JobFailed, JobUnknown:
		return true
	}
	return false
}

// Advance applies an event to the matching layer of state and returns the new
// state. Invalid transitions, terminal-state rewrites and late events return
// the original state with a typed error.
func Advance(state State, event Event) (State, error) {
	if event.Late {
		return state, ErrLateEvent
	}
	switch event.Kind {
	case EventJobDispatch, EventJobAccept, EventJobProgress, EventJobSucceed, EventJobFail, EventJobUnknown, EventJobLeaseExpired:
		next, err := advanceJob(state.Job, event)
		if err != nil {
			return state, err
		}
		state.Job = next
		return state, nil
	case EventStepReady, EventStepStart, EventStepSucceed, EventStepFail, EventStepUnknown, EventStepSkip:
		next, err := advanceStep(state.Step, event)
		if err != nil {
			return state, err
		}
		state.Step = next
		return state, nil
	case EventRunStart, EventRunSucceed, EventRunPartial, EventRunFail, EventRunNeedsReview, EventRunPause, EventRunPaused, EventRunResume, EventRunCancel, EventRunCancelled:
		next, err := advanceRun(state.Run, event)
		if err != nil {
			return state, err
		}
		state.Run = next
		return state, nil
	default:
		return state, fmt.Errorf("%w: unknown event %q", ErrInvalidTransition, event.Kind)
	}
}

func advanceJob(cur JobState, event Event) (JobState, error) {
	if cur.Terminal() {
		return cur, fmt.Errorf("%w: job in %q", ErrTerminalState, cur)
	}
	switch event.Kind {
	case EventJobDispatch:
		if cur == JobQueued {
			return JobDispatched, nil
		}
		return cur, fmt.Errorf("%w: dispatch from job %q", ErrInvalidTransition, cur)
	case EventJobAccept:
		if cur == JobDispatched {
			return JobAccepted, nil
		}
		if cur == JobAccepted {
			return JobAccepted, nil
		}
		return cur, fmt.Errorf("%w: accept from job %q", ErrInvalidTransition, cur)
	case EventJobProgress:
		switch cur {
		case JobDispatched, JobAccepted:
			return JobRunning, nil
		case JobRunning:
			return JobRunning, nil
		default:
			return cur, fmt.Errorf("%w: progress from job %q", ErrInvalidTransition, cur)
		}
	case EventJobSucceed:
		if cur == JobQueued || cur == JobDispatched || cur == JobAccepted || cur == JobRunning {
			return JobSucceeded, nil
		}
		return cur, fmt.Errorf("%w: succeed from job %q", ErrInvalidTransition, cur)
	case EventJobFail:
		if cur == JobQueued || cur == JobDispatched || cur == JobAccepted || cur == JobRunning {
			return JobFailed, nil
		}
		return cur, fmt.Errorf("%w: fail from job %q", ErrInvalidTransition, cur)
	case EventJobUnknown:
		if cur == JobQueued || cur == JobDispatched || cur == JobAccepted || cur == JobRunning {
			return JobUnknown, nil
		}
		return cur, fmt.Errorf("%w: unknown from job %q", ErrInvalidTransition, cur)
	case EventJobLeaseExpired:
		switch cur {
		case JobQueued:
			return JobQueued, nil
		case JobDispatched, JobAccepted, JobRunning:
			if event.ReadOnly {
				return JobQueued, nil
			}
			return JobUnknown, nil
		default:
			return cur, fmt.Errorf("%w: lease expiry from job %q", ErrInvalidTransition, cur)
		}
	default:
		return cur, fmt.Errorf("%w: event %q is not a job event", ErrInvalidTransition, event.Kind)
	}
}

func advanceStep(cur StepState, event Event) (StepState, error) {
	if cur.Terminal() {
		return cur, fmt.Errorf("%w: step in %q", ErrTerminalState, cur)
	}
	switch event.Kind {
	case EventStepReady:
		if cur == StepBlocked {
			return StepReady, nil
		}
		return cur, fmt.Errorf("%w: ready from step %q", ErrInvalidTransition, cur)
	case EventStepStart:
		if cur == StepReady || cur == StepRunning {
			return StepRunning, nil
		}
		return cur, fmt.Errorf("%w: start from step %q", ErrInvalidTransition, cur)
	case EventStepSucceed:
		if cur == StepRunning {
			return StepSucceeded, nil
		}
		return cur, fmt.Errorf("%w: succeed from step %q", ErrInvalidTransition, cur)
	case EventStepFail:
		if cur == StepReady || cur == StepRunning {
			return StepFailed, nil
		}
		return cur, fmt.Errorf("%w: fail from step %q", ErrInvalidTransition, cur)
	case EventStepUnknown:
		if cur == StepReady || cur == StepRunning {
			return StepUnknown, nil
		}
		return cur, fmt.Errorf("%w: unknown from step %q", ErrInvalidTransition, cur)
	case EventStepSkip:
		if cur == StepBlocked || cur == StepReady {
			return StepSkipped, nil
		}
		return cur, fmt.Errorf("%w: skip from step %q", ErrInvalidTransition, cur)
	default:
		return cur, fmt.Errorf("%w: event %q is not a step event", ErrInvalidTransition, event.Kind)
	}
}

func advanceRun(cur RunState, event Event) (RunState, error) {
	if cur.Terminal() {
		return cur, fmt.Errorf("%w: run in %q", ErrTerminalState, cur)
	}
	switch event.Kind {
	case EventRunStart:
		if cur == RunQueued || cur == RunPaused {
			return RunRunning, nil
		}
		return cur, fmt.Errorf("%w: start from run %q", ErrInvalidTransition, cur)
	case EventRunSucceed:
		if cur == RunRunning {
			return RunSucceeded, nil
		}
		return cur, fmt.Errorf("%w: succeed from run %q", ErrInvalidTransition, cur)
	case EventRunPartial:
		if cur != RunRunning {
			return cur, fmt.Errorf("%w: partial from run %q", ErrInvalidTransition, cur)
		}
		if !event.AllowedPartial {
			return cur, fmt.Errorf("%w: partial is not allowed for this workflow", ErrInvalidTransition)
		}
		return RunPartial, nil
	case EventRunFail:
		if cur == RunRunning || cur == RunQueued {
			return RunFailed, nil
		}
		return cur, fmt.Errorf("%w: fail from run %q", ErrInvalidTransition, cur)
	case EventRunNeedsReview:
		if cur == RunRunning {
			return RunNeedsReview, nil
		}
		return cur, fmt.Errorf("%w: needs_review from run %q", ErrInvalidTransition, cur)
	case EventRunPause:
		if cur == RunRunning || cur == RunQueued {
			return RunPausing, nil
		}
		return cur, fmt.Errorf("%w: pause from run %q", ErrInvalidTransition, cur)
	case EventRunPaused:
		if cur == RunPausing {
			return RunPaused, nil
		}
		return cur, fmt.Errorf("%w: paused from run %q", ErrInvalidTransition, cur)
	case EventRunResume:
		if cur == RunPaused || cur == RunPausing {
			return RunRunning, nil
		}
		return cur, fmt.Errorf("%w: resume from run %q", ErrInvalidTransition, cur)
	case EventRunCancel:
		if cur == RunRunning || cur == RunQueued || cur == RunPaused || cur == RunPausing {
			return RunCancelling, nil
		}
		return cur, fmt.Errorf("%w: cancel from run %q", ErrInvalidTransition, cur)
	case EventRunCancelled:
		if cur == RunCancelling {
			return RunCancelled, nil
		}
		return cur, fmt.Errorf("%w: cancelled from run %q", ErrInvalidTransition, cur)
	default:
		return cur, fmt.Errorf("%w: event %q is not a run event", ErrInvalidTransition, event.Kind)
	}
}

// DeadlineExpired reports whether a persistent run deadline has been reached.
// A nil deadline never expires; the exact deadline instant is expired
// (strictly before deadline required to continue).
func DeadlineExpired(deadline *time.Time, now time.Time) bool {
	if deadline == nil {
		return false
	}
	return !now.UTC().Before(deadline.UTC())
}
