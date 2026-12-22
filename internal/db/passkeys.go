package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"
)

// Passkey is a stored WebAuthn credential record (one row of the passkeys
// table). It mirrors the fields of webauthn.Credential plus local metadata.
type Passkey struct {
	ID                int64
	UserID            int64
	RPID              string
	CredentialID      []byte
	PublicKey         []byte
	AttestationType   string
	AttestationFormat string
	AttestationJSON   []byte
	AAGUID            []byte
	SignCount         uint32
	CloneWarning      bool
	Attachment        string
	Flags             uint8
	Transports        []string
	ExtensionsJSON    []byte
	Name              string
	CreatedAt         time.Time
	LastUsedAt        *time.Time
}

const passkeyCols = `id, user_id, rp_id, credential_id, public_key, attestation_type,
	attestation_format, attestation_json, aaguid, sign_count, clone_warning, attachment,
	flags, transports, extensions_json, name, created_at, last_used_at`

func scanPasskey(s interface{ Scan(...any) error }) (*Passkey, error) {
	var (
		p         Passkey
		signCount int64
		flags     int64
		transJSON string
		lastUsed  sql.NullTime
	)
	if err := s.Scan(&p.ID, &p.UserID, &p.RPID, &p.CredentialID, &p.PublicKey,
		&p.AttestationType, &p.AttestationFormat, &p.AttestationJSON, &p.AAGUID,
		&signCount, &p.CloneWarning, &p.Attachment, &flags, &transJSON,
		&p.ExtensionsJSON, &p.Name, &p.CreatedAt, &lastUsed); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	if signCount < 0 || signCount > 0xffffffff || flags < 0 || flags > 0xff {
		return nil, errors.New("db: passkey counter or flags out of range")
	}
	p.SignCount = uint32(signCount)
	p.Flags = uint8(flags)
	p.CreatedAt = p.CreatedAt.UTC()
	if lastUsed.Valid {
		t := lastUsed.Time.UTC()
		p.LastUsedAt = &t
	}
	if err := json.Unmarshal([]byte(transJSON), &p.Transports); err != nil {
		return nil, err
	}
	if p.Transports == nil {
		p.Transports = []string{}
	}
	return &p, nil
}

// CreatePasskey inserts a passkey record; a duplicate (rp_id, credential_id) returns ErrConflict.
func (d *DB) CreatePasskey(ctx context.Context, p *Passkey) (*Passkey, error) {
	return d.CreatePasskeyLimited(ctx, p, 0)
}

// CreatePasskeyLimited inserts a passkey record in a single transaction. When
// maxPerUser > 0 the user's current passkey count is checked inside the same
// transaction and ErrLimit is returned once the limit is reached. The insert
// and read-back share the transaction so a canceled request cannot leave an
// inserted row while reporting failure.
func (d *DB) CreatePasskeyLimited(ctx context.Context, p *Passkey, maxPerUser int) (*Passkey, error) {
	if p == nil || p.UserID <= 0 || p.RPID == "" || len(p.CredentialID) == 0 || len(p.PublicKey) == 0 {
		return nil, errors.New("db: passkey user, rp id, credential id and public key required")
	}
	trans := p.Transports
	if trans == nil {
		trans = []string{}
	}
	rawTrans, err := json.Marshal(trans)
	if err != nil {
		return nil, err
	}
	att := p.AttestationJSON
	if len(att) == 0 {
		att = []byte("{}")
	}
	ext := p.ExtensionsJSON
	if len(ext) == 0 {
		ext = []byte("{}")
	}
	createdAt := p.CreatedAt
	if createdAt.IsZero() {
		createdAt = now()
	}
	tx, err := d.sql.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()
	if maxPerUser > 0 {
		var count int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM passkeys WHERE user_id = ?`, p.UserID).Scan(&count); err != nil {
			return nil, err
		}
		if count >= maxPerUser {
			return nil, ErrLimit
		}
	}
	res, err := tx.ExecContext(ctx,
		`INSERT INTO passkeys (user_id, rp_id, credential_id, public_key, attestation_type, attestation_format, attestation_json, aaguid, sign_count, clone_warning, attachment, flags, transports, extensions_json, name, created_at)
        VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		p.UserID, p.RPID, p.CredentialID, p.PublicKey, p.AttestationType, p.AttestationFormat,
		att, p.AAGUID, int64(p.SignCount), p.CloneWarning, p.Attachment, int64(p.Flags),
		string(rawTrans), ext, p.Name, createdAt)
	if err != nil {
		if isUniqueErr(err) {
			return nil, ErrConflict
		}
		return nil, err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return nil, err
	}
	row, err := scanPasskey(tx.QueryRowContext(ctx, `SELECT `+passkeyCols+` FROM passkeys WHERE id = ?`, id))
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return row, nil
}

// GetPasskeyByID fetches a passkey by primary key.
func (d *DB) GetPasskeyByID(ctx context.Context, id int64) (*Passkey, error) {
	return scanPasskey(d.sql.QueryRowContext(ctx, `SELECT `+passkeyCols+` FROM passkeys WHERE id = ?`, id))
}

// GetPasskeyByCredentialID looks up a passkey by relying party ID and credential ID.
func (d *DB) GetPasskeyByCredentialID(ctx context.Context, rpID string, credentialID []byte) (*Passkey, error) {
	return scanPasskey(d.sql.QueryRowContext(ctx, `SELECT `+passkeyCols+` FROM passkeys WHERE rp_id = ? AND credential_id = ?`, rpID, credentialID))
}

// ListPasskeysByUser returns all passkeys of a user ordered oldest first.
func (d *DB) ListPasskeysByUser(ctx context.Context, userID int64) ([]Passkey, error) {
	return d.listPasskeys(ctx, `SELECT `+passkeyCols+` FROM passkeys WHERE user_id = ? ORDER BY id`, userID)
}

// ListPasskeysByUserRP returns a user's passkeys registered for one relying party ID.
func (d *DB) ListPasskeysByUserRP(ctx context.Context, userID int64, rpID string) ([]Passkey, error) {
	return d.listPasskeys(ctx, `SELECT `+passkeyCols+` FROM passkeys WHERE user_id = ? AND rp_id = ? ORDER BY id`, userID, rpID)
}

func (d *DB) listPasskeys(ctx context.Context, query string, args ...any) ([]Passkey, error) {
	rows, err := d.sql.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]Passkey, 0)
	for rows.Next() {
		p, err := scanPasskey(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *p)
	}
	return out, rows.Err()
}

// UpdatePasskeyUsage persists the assertion-derived fields after a successful
// passkey login: signature counter, clone warning, credential flags and the
// last-used timestamp.
func (d *DB) UpdatePasskeyUsage(ctx context.Context, id int64, signCount uint32, cloneWarning bool, flags uint8, usedAt time.Time) error {
	res, err := d.sql.ExecContext(ctx, `UPDATE passkeys SET sign_count = ?, clone_warning = ?, flags = ?, last_used_at = ? WHERE id = ?`,
		int64(signCount), cloneWarning, int64(flags), usedAt.UTC(), id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// DeletePasskey removes a passkey owned by userID.
func (d *DB) DeletePasskey(ctx context.Context, id, userID int64) error {
	res, err := d.sql.ExecContext(ctx, `DELETE FROM passkeys WHERE id = ? AND user_id = ?`, id, userID)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// CountPasskeysByUser returns how many passkeys a user has registered.
func (d *DB) CountPasskeysByUser(ctx context.Context, userID int64) (int, error) {
	var n int
	err := d.sql.QueryRowContext(ctx, `SELECT COUNT(*) FROM passkeys WHERE user_id = ?`, userID).Scan(&n)
	return n, err
}
