package db

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

// States of a cloud recording upload (recording_uploads.state).
const (
	// RecordingUploadPending means the file is queued for upload (or waiting
	// for a retry after a failed attempt).
	RecordingUploadPending = "pending"
	// RecordingUploadUploading means an rclone copy is currently running.
	RecordingUploadUploading = "uploading"
	// RecordingUploadUploaded means the remote copy succeeded.
	RecordingUploadUploaded = "uploaded"
	// RecordingUploadFailed means every configured attempt failed and the
	// upload needs a manual retry (or the local file is gone).
	RecordingUploadFailed = "failed"
)

// RecordingUpload is one finalized local recording file tracked for cloud
// upload. Stream key identity is snapshotted at finalization so deleted keys
// keep their history and owners. RemotePath is the rclone destination spec; it
// never contains credentials.
type RecordingUpload struct {
	ID             int64
	StreamKeyID    int64
	UserID         int64
	Username       string
	StreamKeyTitle string
	AppName        string
	StreamID       uint64
	Filename       string
	SizeBytes      int64
	StartedAt      time.Time
	EndedAt        time.Time
	State          string
	RemotePath     string
	Error          string
	Attempts       int
	UploadedAt     *time.Time
	LocalDeleted   bool
	// KeepLocal snapshots the RECORD_CLOUD_KEEP_LOCAL value that was in
	// effect when the upload ran. Rows uploaded with KeepLocal=true keep their
	// local file even if the setting is later switched to false.
	KeepLocal bool
	CreatedAt time.Time
}

// RecordingUploadQuery filters ListRecordingUploads. OwnerID 0 means every
// owner (admin); State empty means every state.
type RecordingUploadQuery struct {
	OwnerID int64
	State   string
	Limit   int
	Offset  int
}

const recordingUploadCols = `id, stream_key_id, user_id, username, stream_key_title, app_name, stream_id, filename, size_bytes, started_at, ended_at, state, remote_path, error, attempts, uploaded_at, local_deleted, keep_local, created_at`

func scanRecordingUpload(s interface{ Scan(...any) error }) (*RecordingUpload, error) {
	var u RecordingUpload
	var uploaded sql.NullTime
	if err := s.Scan(&u.ID, &u.StreamKeyID, &u.UserID, &u.Username, &u.StreamKeyTitle, &u.AppName,
		&u.StreamID, &u.Filename, &u.SizeBytes, &u.StartedAt, &u.EndedAt, &u.State,
		&u.RemotePath, &u.Error, &u.Attempts, &uploaded, &u.LocalDeleted, &u.KeepLocal, &u.CreatedAt); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	u.StartedAt = u.StartedAt.UTC()
	u.EndedAt = u.EndedAt.UTC()
	u.CreatedAt = u.CreatedAt.UTC()
	if uploaded.Valid {
		t := uploaded.Time.UTC()
		u.UploadedAt = &t
	}
	return &u, nil
}

// CreateRecordingUpload inserts u, assigning its ID and CreatedAt. Times are
// stored in UTC.
func (d *DB) CreateRecordingUpload(ctx context.Context, u *RecordingUpload) error {
	if u.CreatedAt.IsZero() {
		u.CreatedAt = now()
	}
	u.StartedAt = u.StartedAt.UTC()
	u.EndedAt = u.EndedAt.UTC()
	u.CreatedAt = u.CreatedAt.UTC()
	var uploaded any
	if u.UploadedAt != nil {
		t := u.UploadedAt.UTC()
		u.UploadedAt = &t
		uploaded = t
	}
	res, err := d.sql.ExecContext(ctx, `INSERT INTO recording_uploads
		(stream_key_id, user_id, username, stream_key_title, app_name, stream_id, filename, size_bytes, started_at, ended_at, state, remote_path, error, attempts, uploaded_at, local_deleted, keep_local, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		u.StreamKeyID, u.UserID, u.Username, u.StreamKeyTitle, u.AppName, u.StreamID,
		u.Filename, u.SizeBytes, u.StartedAt, u.EndedAt, u.State,
		u.RemotePath, u.Error, u.Attempts, uploaded, u.LocalDeleted, u.KeepLocal, u.CreatedAt)
	if err != nil {
		if isUniqueErr(err) {
			return ErrConflict
		}
		return err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return err
	}
	u.ID = id
	return nil
}

// GetRecordingUploadByFilename returns the upload row for filename.
func (d *DB) GetRecordingUploadByFilename(ctx context.Context, filename string) (*RecordingUpload, error) {
	return scanRecordingUpload(d.sql.QueryRowContext(ctx, `SELECT `+recordingUploadCols+` FROM recording_uploads WHERE filename = ?`, filename))
}

// GetRecordingUpload returns one upload row by id.
func (d *DB) GetRecordingUpload(ctx context.Context, id int64) (*RecordingUpload, error) {
	return scanRecordingUpload(d.sql.QueryRowContext(ctx, `SELECT `+recordingUploadCols+` FROM recording_uploads WHERE id = ?`, id))
}

// UpdateRecordingUpload persists the mutable upload state fields of u (state,
// error, attempts, uploaded_at, local_deleted, size_bytes). It returns
// ErrNotFound when the row no longer exists.
func (d *DB) UpdateRecordingUpload(ctx context.Context, u *RecordingUpload) error {
	var uploaded any
	if u.UploadedAt != nil {
		t := u.UploadedAt.UTC()
		u.UploadedAt = &t
		uploaded = t
	}
	res, err := d.sql.ExecContext(ctx, `UPDATE recording_uploads
		SET state = ?, error = ?, attempts = ?, uploaded_at = ?, local_deleted = ?, size_bytes = ?,
		    remote_path = ?, keep_local = ?
		WHERE id = ?`,
		u.State, u.Error, u.Attempts, uploaded, u.LocalDeleted, u.SizeBytes, u.RemotePath, u.KeepLocal, u.ID)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

// ResetRecordingUploadForRetry atomically moves a failed upload back to
// pending with attempts/error cleared. It reports whether the row was in the
// failed state and has been claimed.
func (d *DB) ResetRecordingUploadForRetry(ctx context.Context, id int64) (bool, error) {
	res, err := d.sql.ExecContext(ctx, `UPDATE recording_uploads
		SET state = ?, attempts = 0, error = '', uploaded_at = NULL, local_deleted = 0
		WHERE id = ? AND state = ?`,
		RecordingUploadPending, id, RecordingUploadFailed)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, err
	}
	return n > 0, nil
}

// ListRecordingUploads returns upload rows newest first plus the total number
// of rows matching the filter (ignoring Limit/Offset).
func (d *DB) ListRecordingUploads(ctx context.Context, q RecordingUploadQuery) ([]RecordingUpload, int, error) {
	if q.Limit <= 0 {
		q.Limit = 50
	}
	where := "WHERE 1=1"
	args := make([]any, 0, 4)
	if q.OwnerID > 0 {
		where += " AND user_id = ?"
		args = append(args, q.OwnerID)
	}
	if q.State != "" {
		where += " AND state = ?"
		args = append(args, q.State)
	}
	var total int
	if err := d.sql.QueryRowContext(ctx, `SELECT COUNT(*) FROM recording_uploads `+where, args...).Scan(&total); err != nil {
		return nil, 0, err
	}
	queryArgs := append(append([]any{}, args...), q.Limit, q.Offset)
	rows, err := d.sql.QueryContext(ctx, `SELECT `+recordingUploadCols+` FROM recording_uploads `+where+`
		ORDER BY id DESC LIMIT ? OFFSET ?`, queryArgs...)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	out := make([]RecordingUpload, 0)
	for rows.Next() {
		u, err := scanRecordingUpload(rows)
		if err != nil {
			return nil, 0, err
		}
		out = append(out, *u)
	}
	return out, total, rows.Err()
}

// RecordingUploadCounts returns the number of upload rows per state for an
// owner (OwnerID 0 = all owners). Every state key is always present.
func (d *DB) RecordingUploadCounts(ctx context.Context, ownerID int64) (map[string]int, error) {
	counts := map[string]int{
		RecordingUploadPending:   0,
		RecordingUploadUploading: 0,
		RecordingUploadUploaded:  0,
		RecordingUploadFailed:    0,
	}
	query := `SELECT state, COUNT(*) FROM recording_uploads`
	var args []any
	if ownerID > 0 {
		query += ` WHERE user_id = ?`
		args = append(args, ownerID)
	}
	query += ` GROUP BY state`
	rows, err := d.sql.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var state string
		var n int
		if err := rows.Scan(&state, &n); err != nil {
			return nil, err
		}
		if _, ok := counts[state]; ok {
			counts[state] = n
		}
	}
	return counts, rows.Err()
}

// ListPendingRecordingUploads returns rows that are pending or were left in
// the uploading state (for example by a crash or shutdown) ordered by id.
func (d *DB) ListPendingRecordingUploads(ctx context.Context) ([]RecordingUpload, error) {
	rows, err := d.sql.QueryContext(ctx, `SELECT `+recordingUploadCols+`
		FROM recording_uploads WHERE state IN (?, ?) ORDER BY id ASC`,
		RecordingUploadPending, RecordingUploadUploading)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]RecordingUpload, 0)
	for rows.Next() {
		u, err := scanRecordingUpload(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *u)
	}
	return out, rows.Err()
}

// ListUploadedLocalRecordingUploads returns uploaded rows whose local file has
// not been deleted yet (for cleanup after a crash between upload success and
// local deletion when RECORD_CLOUD_KEEP_LOCAL=false).
func (d *DB) ListUploadedLocalRecordingUploads(ctx context.Context) ([]RecordingUpload, error) {
	rows, err := d.sql.QueryContext(ctx, `SELECT `+recordingUploadCols+`
		FROM recording_uploads WHERE state = ? AND local_deleted = 0 AND keep_local = 0 ORDER BY id ASC`,
		RecordingUploadUploaded)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]RecordingUpload, 0)
	for rows.Next() {
		u, err := scanRecordingUpload(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *u)
	}
	return out, rows.Err()
}

// RecordingUploadFilenames returns the set of filenames already tracked in
// recording_uploads (any state), used to reconcile untracked local recordings
// at startup.
func (d *DB) RecordingUploadFilenames(ctx context.Context) (map[string]struct{}, error) {
	rows, err := d.sql.QueryContext(ctx, `SELECT filename FROM recording_uploads`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make(map[string]struct{})
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, err
		}
		out[name] = struct{}{}
	}
	return out, rows.Err()
}
