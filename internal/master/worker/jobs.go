// Package worker advances workflow steps and finalizes runs from persisted
// job results. It runs as a master role (worker or all) and never connects to
// managed databases.
package worker

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"dux/internal/domain/workflow"
	"dux/internal/store"
)

// DBProvider resolves a healthy metadata database handle.
type DBProvider interface {
	Driver() store.Driver
	Resolve(ctx context.Context) (*sql.DB, error)
}

// Config configures the worker loop.
type Config struct {
	Owner        string
	Lease        time.Duration
	PollInterval time.Duration
	RetryDelay   time.Duration
	Clock        func() time.Time
	Logger       *slog.Logger
	// FinalizeRuns materializes terminal discovery runs, including any whose
	// previous background attempt was interrupted.
	FinalizeRuns func(ctx context.Context) error
}

// Worker claims step leases and advances runs.
type Worker struct {
	db  DBProvider
	cfg Config
}

// New builds a worker with defaults.
func New(db DBProvider, cfg Config) *Worker {
	if cfg.Owner == "" {
		cfg.Owner = "worker-1"
	}
	if cfg.Lease <= 0 {
		cfg.Lease = 30 * time.Second
	}
	if cfg.PollInterval <= 0 {
		cfg.PollInterval = 250 * time.Millisecond
	}
	if cfg.RetryDelay <= 0 {
		cfg.RetryDelay = 250 * time.Millisecond
	}
	if cfg.Clock == nil {
		cfg.Clock = time.Now
	}
	if cfg.Logger == nil {
		cfg.Logger = slog.Default()
	}
	return &Worker{db: db, cfg: cfg}
}

func (w *Worker) now() time.Time {
	return w.cfg.Clock().UTC().Truncate(time.Microsecond)
}

// Run polls for claimable steps until ctx is cancelled.
func (w *Worker) Run(ctx context.Context) error {
	ticker := time.NewTicker(w.cfg.PollInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
			if _, err := w.ProcessOnce(ctx); err != nil && !errors.Is(err, context.Canceled) {
				w.cfg.Logger.Warn("worker step processing failed", "error", "database or state error")
			}
		}
	}
}

// ProcessOnce claims a batch of steps and processes each.
func (w *Worker) ProcessOnce(ctx context.Context) (int, error) {
	db, err := w.db.Resolve(ctx)
	if err != nil {
		return 0, err
	}
	now := w.now()
	steps, err := store.ClaimSteps(ctx, db, w.db.Driver(), w.cfg.Owner, 10, now, w.cfg.Lease)
	if err != nil {
		return 0, err
	}
	processed := 0
	for _, step := range steps {
		done, err := w.ProcessStep(ctx, step)
		if err != nil {
			return processed, err
		}
		if done {
			processed++
		}
	}
	if w.cfg.FinalizeRuns != nil {
		if err := w.cfg.FinalizeRuns(ctx); err != nil {
			return processed, err
		}
	}

	return processed, nil
}

// ProcessStep evaluates jobs for a claimed step and advances step/run state.
// It returns true when the step reached a terminal state.
func (w *Worker) ProcessStep(ctx context.Context, step store.StepRun) (bool, error) {
	db, err := w.db.Resolve(ctx)
	if err != nil {
		return false, err
	}
	driver := w.db.Driver()
	now := w.now()
	tx, err := db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return false, err
	}
	defer func() { _ = tx.Rollback() }()

	run, err := store.GetRunForUpdate(ctx, tx, driver, step.RunID)
	if err != nil {
		return false, err
	}
	current, err := store.GetStep(ctx, tx, driver, step.ID)
	if err != nil {
		return false, err
	}
	if current.LeaseOwner != step.LeaseOwner || current.LeaseEpoch != step.LeaseEpoch {
		// Lease lost; do not advance.
		return false, nil
	}
	if workflow.StepState(current.State).Terminal() {
		return true, nil
	}
	jobs, err := store.ListJobsByStep(ctx, tx, driver, step.ID)
	if err != nil {
		return false, err
	}
	if len(jobs) == 0 {
		// A step without target jobs cannot succeed.
		if ok, err := store.CompleteStep(ctx, tx, driver, step.ID, step.LeaseOwner, step.LeaseEpoch, string(workflow.StepFailed), now); err != nil {
			return false, err
		} else if !ok {
			return false, nil
		}
		if _, err := ensureRunStarted(ctx, tx, driver, run, now); err != nil {
			return false, err
		}
		if err := finalizeRunIfDone(ctx, tx, driver, run.ID, now); err != nil {
			return false, err
		}
		return true, tx.Commit()
	}
	if workflow.DeadlineExpired(run.DeadlineAt, now) {
		// Expire read-only jobs as failed and write-class jobs as unknown
		// (never silently convert an unknown write into a failure). Succeeded
		// jobs keep their outcomes so success+timeout finalizes as partial.
		var expireErr error
		for _, j := range jobs {
			if workflow.JobState(j.State).Terminal() {
				continue
			}
			state, outcome, errorCode := jobExpiryDisposition(j.ActionClass)
			if _, expireErr = store.ExpireJob(ctx, tx, driver, j.ID, state, outcome, errorCode, now); expireErr != nil {
				return false, expireErr
			}
		}
		updatedJobs, err := store.ListJobsByStep(ctx, tx, driver, step.ID)
		if err != nil {
			return false, err
		}
		var stepSucceeded, stepFailed, stepUnknown int
		for _, j := range updatedJobs {
			switch workflow.JobState(j.State) {
			case workflow.JobSucceeded:
				stepSucceeded++
			case workflow.JobFailed:
				stepFailed++
			case workflow.JobUnknown:
				stepUnknown++
			}
		}
		stepState := workflow.StepSucceeded
		switch {
		case stepUnknown > 0:
			stepState = workflow.StepUnknown
		case stepFailed > 0:
			stepState = workflow.StepFailed
		}
		if ok, err := store.CompleteStep(ctx, tx, driver, step.ID, step.LeaseOwner, step.LeaseEpoch, string(stepState), now); err != nil {
			return false, err
		} else if !ok {
			return false, nil
		}
		if _, err := ensureRunStarted(ctx, tx, driver, run, now); err != nil {
			return false, err
		}
		if err := finalizeRunIfDone(ctx, tx, driver, run.ID, now); err != nil {
			return false, err
		}
		if err := tx.Commit(); err != nil {
			return false, err
		}
		_ = stepSucceeded
		return true, nil
	}
	var pending, succeeded, failed, unknown int
	for _, j := range jobs {
		switch workflow.JobState(j.State) {
		case workflow.JobQueued, workflow.JobDispatched, workflow.JobAccepted, workflow.JobRunning:
			pending++
		case workflow.JobSucceeded:
			succeeded++
		case workflow.JobFailed:
			failed++
		case workflow.JobUnknown:
			unknown++
		default:
			pending++
		}
	}
	if pending > 0 {
		// Wait for jobs; release lease with a short retry delay.
		if _, err := store.ReleaseStep(ctx, tx, driver, step.ID, step.LeaseOwner, step.LeaseEpoch, now.Add(w.cfg.RetryDelay), now); err != nil {
			return false, err
		}
		if err := tx.Commit(); err != nil {
			return false, err
		}
		return false, nil
	}

	stepState := workflow.StepSucceeded
	switch {
	case unknown > 0:
		stepState = workflow.StepUnknown
	case failed > 0:
		stepState = workflow.StepFailed
	}
	if ok, err := store.CompleteStep(ctx, tx, driver, step.ID, step.LeaseOwner, step.LeaseEpoch, string(stepState), now); err != nil {
		return false, err
	} else if !ok {
		return false, nil
	}
	if run, err = ensureRunStarted(ctx, tx, driver, run, now); err != nil {
		return false, err
	}
	if err := finalizeRunIfDone(ctx, tx, driver, run.ID, now); err != nil {
		return false, err
	}
	if err := tx.Commit(); err != nil {
		return false, err
	}
	return true, nil
}

// jobExpiryDisposition maps a job's action class to its outcome when a run
// deadline expires. Write-class actions become unknown (their side effects are
// uncertain) and are never downgraded to failed.
func jobExpiryDisposition(actionClass string) (state, outcome, errorCode string) {
	if actionClass == store.JobClassWrite {
		return string(workflow.JobUnknown), string(workflow.JobUnknown), "RUN_DEADLINE_EXCEEDED"
	}
	return string(workflow.JobFailed), string(workflow.JobFailed), "RUN_DEADLINE_EXCEEDED"
}

func ensureRunStarted(ctx context.Context, tx store.DBTX, driver store.Driver, run *store.WorkflowRun, now time.Time) (*store.WorkflowRun, error) {
	if run.State != string(workflow.RunQueued) {
		return run, nil
	}
	next, err := workflow.Advance(workflow.State{Run: workflow.RunState(run.State)}, workflow.Event{Kind: workflow.EventRunStart})
	if err != nil {
		return run, err
	}
	if _, err := store.TransitionRunState(ctx, tx, driver, run.ID, run.State, string(next.Run), &now, nil, now); err != nil {
		return run, err
	}
	run.State = string(next.Run)
	if run.StartedAt == nil {
		t := now
		run.StartedAt = &t
	}
	return run, nil
}

func finalizeRunIfDone(ctx context.Context, tx store.DBTX, driver store.Driver, runID string, now time.Time) error {
	run, err := store.GetRunForUpdate(ctx, tx, driver, runID)
	if err != nil {
		return err
	}
	if workflow.RunState(run.State).Terminal() {
		return nil
	}
	steps, err := store.ListStepsByRun(ctx, tx, driver, runID)
	if err != nil {
		return err
	}
	var stepSucceeded, stepFailed, stepUnknown int
	var jobSucceeded, jobFailed, jobUnknown int
	for _, s := range steps {
		switch workflow.StepState(s.State) {
		case workflow.StepSucceeded, workflow.StepSkipped:
			stepSucceeded++
		case workflow.StepFailed:
			stepFailed++
		case workflow.StepUnknown:
			stepUnknown++
		default:
			// Not all steps are done yet.
			return nil
		}
		jobs, err := store.ListJobsByStep(ctx, tx, driver, s.ID)
		if err != nil {
			return err
		}
		for _, j := range jobs {
			switch workflow.JobState(j.State) {
			case workflow.JobSucceeded:
				jobSucceeded++
			case workflow.JobFailed:
				jobFailed++
			case workflow.JobUnknown:
				jobUnknown++
			}
		}
	}
	if jobFailed == 0 && stepFailed > 0 {
		jobFailed = stepFailed
	}
	if jobUnknown == 0 && stepUnknown > 0 {
		jobUnknown = stepUnknown
	}
	if run.State == string(workflow.RunQueued) {
		next, err := workflow.Advance(workflow.State{Run: workflow.RunState(run.State)}, workflow.Event{Kind: workflow.EventRunStart})
		if err != nil {
			return err
		}
		if _, err := store.TransitionRunState(ctx, tx, driver, runID, run.State, string(next.Run), &now, nil, now); err != nil {
			return err
		}
		run.State = string(next.Run)
	}
	var event workflow.Event
	switch {
	case jobUnknown > 0:
		event = workflow.Event{Kind: workflow.EventRunNeedsReview}
	case jobFailed > 0:
		// Partial applies when at least one independent target succeeded and
		// the template allows partial success (e.g. per-host discovery).
		if jobSucceeded > 0 && run.AllowedPartial {
			event = workflow.Event{Kind: workflow.EventRunPartial, AllowedPartial: true}
		} else {
			event = workflow.Event{Kind: workflow.EventRunFail}
		}
	case jobSucceeded > 0 || stepSucceeded == len(steps):
		event = workflow.Event{Kind: workflow.EventRunSucceed}
	default:
		event = workflow.Event{Kind: workflow.EventRunFail}
	}
	next, err := workflow.Advance(workflow.State{Run: workflow.RunState(run.State)}, event)
	if err != nil {
		return fmt.Errorf("worker: advance run: %w", err)
	}
	if _, err := store.TransitionRunState(ctx, tx, driver, runID, run.State, string(next.Run), nil, &now, now); err != nil {
		return err
	}
	return nil
}
