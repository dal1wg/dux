package store

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
)

// Audit results.
const (
	AuditSuccess = "success"
	AuditDenied  = "denied"
	AuditFailure = "failure"
)

// AuditEvent is an append-only, redacted audit record. It deliberately has no
// free-form payload so credentials, raw configuration and business values can
// never be stored by accident.
type AuditEvent struct {
	ID         string
	RequestID  string
	ActorID    string
	ActorName  string
	Action     string
	TargetID   string
	TargetType string
	IDC        string `json:"idc_id"`
	ProjectID  string
	Result     string
	ReasonCode string
	OccurredAt time.Time
}

// AuditClause is one OR branch restricting visible audit rows. Empty fields
// are wildcards.
type AuditClause struct {
	IDC       string
	ProjectID string
	TargetID  string
}

// AuditScope restricts audit rows to the caller's authorized scope.
type AuditScope struct {
	Unrestricted bool
	Clauses      []AuditClause
}

// AuditFilter filters and paginates audit rows (newest first).
type AuditFilter struct {
	RequestID  string
	TargetID   string
	Limit      int
	BeforeTime *time.Time
	BeforeID   string
	Scope      AuditScope
}

// NormalizeAuditEvent fills defaults and truncates timestamps to UTC micros.
func NormalizeAuditEvent(e *AuditEvent) {
	if e.ID == "" {
		e.ID = uuid.NewString()
	}
	if e.OccurredAt.IsZero() {
		e.OccurredAt = time.Now().UTC()
	}
	e.OccurredAt = normalizeMicro(e.OccurredAt)
	if e.Result == "" {
		e.Result = AuditFailure
	}
}

// InsertAuditEvent writes an audit row on the caller's transaction or
// connection. Successful business mutations must call this inside the same
// transaction so a rollback leaves no success record.
func InsertAuditEvent(ctx context.Context, q DBTX, driver Driver, e *AuditEvent) error {
	NormalizeAuditEvent(e)
	query := Rebind(driver, `INSERT INTO audit_event (id, request_id, actor_id, actor_name, action, target_id, target_type, idc_id, project_id, result, reason_code, occurred_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`)
	_, err := q.ExecContext(ctx, query, e.ID, e.RequestID, e.ActorID, e.ActorName, e.Action, e.TargetID, e.TargetType, e.IDC, e.ProjectID, e.Result, e.ReasonCode, e.OccurredAt)
	if err != nil {
		return fmt.Errorf("store: insert audit event: %w", err)
	}
	return nil
}

// InsertAuditEventSeparate records a denial or failure event in its own
// transaction, so rolling back a business transaction never swallows the
// rejection record.
func InsertAuditEventSeparate(ctx context.Context, db *sql.DB, driver Driver, e *AuditEvent) error {
	if db == nil {
		return fmt.Errorf("%w: nil database handle", ErrUnavailable)
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("%w: begin audit transaction: %v", ErrUnavailable, err)
	}
	if err := InsertAuditEvent(ctx, tx, driver, e); err != nil {
		_ = tx.Rollback()
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("%w: commit audit transaction: %v", ErrUnavailable, err)
	}
	return nil
}

// ListAuditEvents returns audit rows newest first.
func ListAuditEvents(ctx context.Context, q DBTX, driver Driver, f AuditFilter) ([]AuditEvent, error) {
	var (
		conds []string
		args  []any
	)
	conds = append(conds, "1=1")
	if f.RequestID != "" {
		conds = append(conds, "request_id = ?")
		args = append(args, f.RequestID)
	}
	if f.TargetID != "" {
		conds = append(conds, "target_id = ?")
		args = append(args, f.TargetID)
	}
	if !f.Scope.Unrestricted {
		var branches []string
		unrestricted := false
		for _, c := range f.Scope.Clauses {
			var parts []string
			if c.IDC != "" && c.IDC != "*" {
				parts = append(parts, "idc_id = ?")
				args = append(args, c.IDC)
			}
			if c.ProjectID != "" {
				parts = append(parts, "project_id = ?")
				args = append(args, c.ProjectID)
			}
			if c.TargetID != "" {
				parts = append(parts, "target_id = ?")
				args = append(args, c.TargetID)
			}
			if len(parts) == 0 {
				unrestricted = true
				break
			}
			branches = append(branches, "("+strings.Join(parts, " AND ")+")")
		}
		if !unrestricted {
			if len(branches) == 0 {
				return []AuditEvent{}, nil
			}
			conds = append(conds, "("+strings.Join(branches, " OR ")+")")
		}
	}
	if f.BeforeTime != nil {
		conds = append(conds, "(occurred_at < ? OR (occurred_at = ? AND id < ?))")
		t := normalizeMicro(*f.BeforeTime)
		args = append(args, t, t, f.BeforeID)
	}
	limit := f.Limit
	if limit <= 0 {
		limit = 50
	}
	if limit > 201 {
		limit = 201
	}
	query := Rebind(driver, `SELECT id, request_id, actor_id, actor_name, action, target_id, target_type, idc_id, project_id, result, reason_code, occurred_at
		FROM audit_event WHERE `+strings.Join(conds, " AND ")+` ORDER BY occurred_at DESC, id DESC LIMIT ?`)
	args = append(args, limit)
	rows, err := q.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("store: list audit events: %w", err)
	}
	defer rows.Close()
	var out []AuditEvent
	for rows.Next() {
		var e AuditEvent
		if err := rows.Scan(&e.ID, &e.RequestID, &e.ActorID, &e.ActorName, &e.Action, &e.TargetID, &e.TargetType, &e.IDC, &e.ProjectID, &e.Result, &e.ReasonCode, &e.OccurredAt); err != nil {
			return nil, fmt.Errorf("store: scan audit event: %w", err)
		}
		e.OccurredAt = e.OccurredAt.UTC()
		out = append(out, e)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: iterate audit events: %w", err)
	}
	if out == nil {
		out = []AuditEvent{}
	}
	return out, nil
}
