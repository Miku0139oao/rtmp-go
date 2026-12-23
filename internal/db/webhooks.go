package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"
)

// AlertWebhook is one outbound alert webhook destination. Only admins can
// manage webhooks. URL, Secret and BotToken are secrets that API responses
// must mask.
type AlertWebhook struct {
	ID        int64
	Name      string
	Kind      string // generic | discord | telegram
	URL       string
	Secret    string
	BotToken  string
	ChatID    string
	Events    []string
	IsEnabled bool
	CreatedAt time.Time
	UpdatedAt time.Time
}

const webhookCols = `id, name, kind, url, secret, bot_token, chat_id, events, is_enabled, created_at, updated_at`

func scanWebhook(s interface{ Scan(...any) error }) (*AlertWebhook, error) {
	var w AlertWebhook
	var eventsJSON string
	if err := s.Scan(&w.ID, &w.Name, &w.Kind, &w.URL, &w.Secret, &w.BotToken, &w.ChatID,
		&eventsJSON, &w.IsEnabled, &w.CreatedAt, &w.UpdatedAt); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	w.CreatedAt = w.CreatedAt.UTC()
	w.UpdatedAt = w.UpdatedAt.UTC()
	w.Events = []string{}
	if eventsJSON != "" {
		var ev []string
		if err := json.Unmarshal([]byte(eventsJSON), &ev); err == nil && ev != nil {
			w.Events = ev
		}
	}
	return &w, nil
}

func encodeWebhookEvents(events []string) (string, error) {
	if events == nil {
		events = []string{}
	}
	b, err := json.Marshal(events)
	if err != nil {
		return "", err
	}
	return string(b), nil
}

// ListWebhooks returns every alert webhook ordered by id.
func (d *DB) ListWebhooks(ctx context.Context) ([]AlertWebhook, error) {
	rows, err := d.sql.QueryContext(ctx, `SELECT `+webhookCols+` FROM alert_webhooks ORDER BY id ASC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]AlertWebhook, 0)
	for rows.Next() {
		w, err := scanWebhook(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *w)
	}
	return out, rows.Err()
}

// GetWebhook returns one alert webhook by id.
func (d *DB) GetWebhook(ctx context.Context, id int64) (*AlertWebhook, error) {
	return scanWebhook(d.sql.QueryRowContext(ctx, `SELECT `+webhookCols+` FROM alert_webhooks WHERE id = ?`, id))
}

// CountWebhooks returns the number of configured webhooks.
func (d *DB) CountWebhooks(ctx context.Context) (int, error) {
	var n int
	err := d.sql.QueryRowContext(ctx, `SELECT COUNT(*) FROM alert_webhooks`).Scan(&n)
	return n, err
}

// CreateWebhook inserts w and returns the stored row. The read-back happens in
// the same transaction so a committed insert is never reported as a failure.
func (d *DB) CreateWebhook(ctx context.Context, w *AlertWebhook) (*AlertWebhook, error) {
	eventsJSON, err := encodeWebhookEvents(w.Events)
	if err != nil {
		return nil, err
	}
	tx, err := d.sql.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()
	ts := now()
	res, err := tx.ExecContext(ctx,
		`INSERT INTO alert_webhooks (name, kind, url, secret, bot_token, chat_id, events, is_enabled, created_at, updated_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		w.Name, w.Kind, w.URL, w.Secret, w.BotToken, w.ChatID, eventsJSON, w.IsEnabled, ts, ts)
	if err != nil {
		return nil, err
	}
	id, _ := res.LastInsertId()
	created, err := scanWebhook(tx.QueryRowContext(ctx, `SELECT `+webhookCols+` FROM alert_webhooks WHERE id = ?`, id))
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return created, nil
}

// UpdateWebhook replaces the mutable fields of the webhook with w.ID and
// returns the stored row (read back inside the same transaction).
func (d *DB) UpdateWebhook(ctx context.Context, w *AlertWebhook) (*AlertWebhook, error) {
	eventsJSON, err := encodeWebhookEvents(w.Events)
	if err != nil {
		return nil, err
	}
	tx, err := d.sql.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()
	res, err := tx.ExecContext(ctx,
		`UPDATE alert_webhooks SET name = ?, url = ?, secret = ?, bot_token = ?, chat_id = ?, events = ?, is_enabled = ?, updated_at = ? WHERE id = ?`,
		w.Name, w.URL, w.Secret, w.BotToken, w.ChatID, eventsJSON, w.IsEnabled, now(), w.ID)
	if err != nil {
		return nil, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return nil, ErrNotFound
	}
	updated, err := scanWebhook(tx.QueryRowContext(ctx, `SELECT `+webhookCols+` FROM alert_webhooks WHERE id = ?`, w.ID))
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return updated, nil
}

// DeleteWebhook removes a webhook by id. It returns ErrNotFound when no row
// was deleted.
func (d *DB) DeleteWebhook(ctx context.Context, id int64) error {
	res, err := d.sql.ExecContext(ctx, `DELETE FROM alert_webhooks WHERE id = ?`, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// ListEnabledWebhooksForEvent returns every enabled webhook subscribed to
// event, ordered by id.
func (d *DB) ListEnabledWebhooksForEvent(ctx context.Context, event string) ([]AlertWebhook, error) {
	rows, err := d.sql.QueryContext(ctx,
		`SELECT `+webhookCols+` FROM alert_webhooks WHERE is_enabled = 1 ORDER BY id ASC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]AlertWebhook, 0)
	for rows.Next() {
		w, err := scanWebhook(rows)
		if err != nil {
			return nil, err
		}
		for _, ev := range w.Events {
			if ev == event {
				out = append(out, *w)
				break
			}
		}
	}
	return out, rows.Err()
}
