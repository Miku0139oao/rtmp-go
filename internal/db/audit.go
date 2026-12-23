package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"time"
)

// Audit result values.
const (
	AuditResultSuccess = "success"
	AuditResultFailure = "failure"
)

// AuditLog is one audit trail entry. Actor/target fields are non-sensitive
// identifiers; Detail must only contain sanitized metadata (additional masking
// is enforced by the API layer before rows reach this package).
type AuditLog struct {
	ID            int64          `json:"id"`
	Time          time.Time      `json:"time"`
	ActorID       int64          `json:"actor_id"`
	ActorUsername string         `json:"actor_username"`
	ActorRole     string         `json:"actor_role"`
	Action        string         `json:"action"`
	TargetType    string         `json:"target_type"`
	TargetID      string         `json:"target_id"`
	TargetName    string         `json:"target_name"`
	IP            string         `json:"ip"`
	Result        string         `json:"result"`
	StatusCode    int            `json:"status_code,omitempty"`
	Detail        map[string]any `json:"detail,omitempty"`
}

// AuditQuery filters and paginates ListAuditLogs.
type AuditQuery struct {
	Action     string
	Actor      string
	Result     string
	TargetType string
	Search     string
	Limit      int
	Offset     int
}

const auditCols = `id, created_at, actor_id, actor_username, actor_role, action, target_type, target_id, target_name, ip, result, status_code, detail`

const insertAuditSQL = `INSERT INTO audit_logs (created_at, actor_id, actor_username, actor_role, action, target_type, target_id, target_name, ip, result, status_code, detail) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`

func scanAudit(row interface{ Scan(...any) error }) (*AuditLog, error) {
	var e AuditLog
	var detail string
	if err := row.Scan(&e.ID, &e.Time, &e.ActorID, &e.ActorUsername, &e.ActorRole, &e.Action,
		&e.TargetType, &e.TargetID, &e.TargetName, &e.IP, &e.Result, &e.StatusCode, &detail); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	e.Time = e.Time.UTC()
	if detail != "" {
		var m map[string]any
		if err := json.Unmarshal([]byte(detail), &m); err == nil && len(m) > 0 {
			e.Detail = m
		}
	}
	return &e, nil
}

// InsertAuditLog appends one audit entry.
// Detail is stored as JSON; nil or empty details are stored as "{}".
func (d *DB) InsertAuditLog(ctx context.Context, e *AuditLog) error {
	if e == nil {
		return errors.New("db: nil audit entry")
	}
	detail := "{}"
	if len(e.Detail) > 0 {
		b, err := json.Marshal(e.Detail)
		if err != nil {
			return err
		}
		detail = string(b)
	}
	_, err := d.sql.ExecContext(ctx, insertAuditSQL,
		now(), e.ActorID, e.ActorUsername, e.ActorRole, e.Action,
		e.TargetType, e.TargetID, e.TargetName, e.IP, e.Result, e.StatusCode, detail)
	return err
}

// ListAuditLogs returns audit entries matching q newest first, plus the total
// number of matching rows (ignoring Limit/Offset).
func (d *DB) ListAuditLogs(ctx context.Context, q AuditQuery) ([]AuditLog, int, error) {
	if q.Limit <= 0 || q.Limit > 200 {
		q.Limit = 50
	}
	if q.Offset < 0 {
		q.Offset = 0
	}
	where := make([]string, 0, 5)
	args := make([]any, 0, 6)
	if a := strings.TrimSpace(q.Action); a != "" {
		where = append(where, "action = ?")
		args = append(args, a)
	}
	if a := strings.TrimSpace(q.Actor); a != "" {
		where = append(where, "actor_username = ?")
		args = append(args, a)
	}
	if r := strings.TrimSpace(q.Result); r != "" {
		where = append(where, "result = ?")
		args = append(args, r)
	}
	if t := strings.TrimSpace(q.TargetType); t != "" {
		where = append(where, "target_type = ?")
		args = append(args, t)
	}
	if s := strings.TrimSpace(q.Search); s != "" {
		like := "%" + escapeLike(s) + "%"
		where = append(where, `(action LIKE ? ESCAPE '\' OR actor_username LIKE ? ESCAPE '\' OR target_type LIKE ? ESCAPE '\' OR target_id LIKE ? ESCAPE '\' OR target_name LIKE ? ESCAPE '\' OR ip LIKE ? ESCAPE '\')`)
		for i := 0; i < 6; i++ {
			args = append(args, like)
		}
	}
	clause := ""
	if len(where) > 0 {
		clause = " WHERE " + strings.Join(where, " AND ")
	}
	var total int
	if err := d.sql.QueryRowContext(ctx, "SELECT COUNT(*) FROM audit_logs"+clause, args...).Scan(&total); err != nil {
		return nil, 0, err
	}
	rows, err := d.sql.QueryContext(ctx, "SELECT "+auditCols+" FROM audit_logs"+clause+" ORDER BY id DESC LIMIT ? OFFSET ?",
		append(args, q.Limit, q.Offset)...)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	out := make([]AuditLog, 0, q.Limit)
	for rows.Next() {
		e, err := scanAudit(rows)
		if err != nil {
			return nil, 0, err
		}
		out = append(out, *e)
	}
	return out, total, rows.Err()
}

func escapeLike(s string) string {
	r := strings.NewReplacer(`\`, `\\`, "%", `\%`, "_", `\_`)
	return r.Replace(s)
}

// PruneAuditLogs enforces the retention policy: rows older than maxAgeDays
// (when > 0) are removed, then rows beyond the newest maxEntries (when > 0)
// are deleted. It returns how many rows were removed.
func (d *DB) PruneAuditLogs(ctx context.Context, maxAgeDays, maxEntries int) (int64, error) {
	var removed int64
	if maxAgeDays > 0 {
		cutoff := now().AddDate(0, 0, -maxAgeDays)
		res, err := d.sql.ExecContext(ctx, `DELETE FROM audit_logs WHERE created_at < ?`, cutoff)
		if err != nil {
			return removed, err
		}
		n, _ := res.RowsAffected()
		removed += n
	}
	if maxEntries > 0 {
		res, err := d.sql.ExecContext(ctx,
			`DELETE FROM audit_logs WHERE id <= (SELECT id FROM audit_logs ORDER BY id DESC LIMIT 1 OFFSET ?)`, maxEntries)
		if err != nil {
			return removed, err
		}
		n, _ := res.RowsAffected()
		removed += n
	}
	return removed, nil
}
