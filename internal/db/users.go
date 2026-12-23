package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
)

const (
	RoleAdmin = "admin"
	RoleUser  = "user"
)

var (
	// ErrSelfLockout is returned when an admin tries to deactivate or demote themselves.
	ErrSelfLockout = errors.New("would lock out own account")
	// ErrLastAdmin is returned when a mutation would leave no active admin.
	ErrLastAdmin = errors.New("cannot remove the last active admin")
)

// User is an account row.
type User struct {
	ID           int64     `json:"id"`
	Username     string    `json:"username"`
	PasswordHash string    `json:"-"`
	Role         string    `json:"role"`
	IsActive     bool      `json:"is_active"`
	CreatedAt    time.Time `json:"created_at"`
	// TokenVersion is bumped on password reset and logout, invalidating JWTs
	// that carry an older version.
	TokenVersion int64 `json:"-"`
}

const userCols = `id, username, password_hash, role, is_active, created_at, token_version`

func scanUser(s interface{ Scan(...any) error }) (*User, error) {
	var u User
	if err := s.Scan(&u.ID, &u.Username, &u.PasswordHash, &u.Role, &u.IsActive, &u.CreatedAt, &u.TokenVersion); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	u.CreatedAt = u.CreatedAt.UTC()
	return &u, nil
}

// CreateUser inserts a new account.
func (d *DB) CreateUser(ctx context.Context, username, passwordHash, role string) (*User, error) {
	username = strings.TrimSpace(username)
	if username == "" || passwordHash == "" {
		return nil, errors.New("db: username and password hash required")
	}
	if role == "" {
		role = RoleUser
	}
	res, err := d.sql.ExecContext(ctx,
		`INSERT INTO users (username, password_hash, role, is_active, created_at) VALUES (?, ?, ?, 1, ?)`,
		username, passwordHash, role, now())
	if err != nil {
		if isUniqueErr(err) {
			return nil, ErrConflict
		}
		return nil, err
	}
	id, _ := res.LastInsertId()
	return d.GetUserByID(ctx, id)
}

// CreateUserImported inserts a user with an explicit active flag and an
// unusable password hash (the caller supplies a placeholder such as "!"). It
// is used by configuration import, where password hashes are never exported.
func (d *DB) CreateUserImported(ctx context.Context, username, passwordHash, role string, active bool) (*User, error) {
	username = strings.TrimSpace(username)
	if username == "" || passwordHash == "" {
		return nil, errors.New("db: username and password hash required")
	}
	if role == "" {
		role = RoleUser
	}
	res, err := d.sql.ExecContext(ctx,
		`INSERT INTO users (username, password_hash, role, is_active, created_at) VALUES (?, ?, ?, ?, ?)`,
		username, passwordHash, role, active, now())
	if err != nil {
		if isUniqueErr(err) {
			return nil, ErrConflict
		}
		return nil, err
	}
	id, _ := res.LastInsertId()
	return d.GetUserByID(ctx, id)
}

// GetUserByID fetches a user by primary key.
func (d *DB) GetUserByID(ctx context.Context, id int64) (*User, error) {
	return scanUser(d.sql.QueryRowContext(ctx, `SELECT `+userCols+` FROM users WHERE id = ?`, id))
}

// GetUserByUsername fetches a user by username.
func (d *DB) GetUserByUsername(ctx context.Context, username string) (*User, error) {
	return scanUser(d.sql.QueryRowContext(ctx, `SELECT `+userCols+` FROM users WHERE username = ?`, username))
}

// ListUsers returns all users ordered by id.
func (d *DB) ListUsers(ctx context.Context) ([]User, error) {
	rows, err := d.sql.QueryContext(ctx, `SELECT `+userCols+` FROM users ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	users := make([]User, 0)
	for rows.Next() {
		u, err := scanUser(rows)
		if err != nil {
			return nil, err
		}
		users = append(users, *u)
	}
	return users, rows.Err()
}

// UpdateUser writes all mutable fields of an existing user.
func (d *DB) UpdateUser(ctx context.Context, u *User) (*User, error) {
	res, err := d.sql.ExecContext(ctx,
		`UPDATE users SET username = ?, password_hash = ?, role = ?, is_active = ?, token_version = ? WHERE id = ?`,
		u.Username, u.PasswordHash, u.Role, u.IsActive, u.TokenVersion, u.ID)
	if err != nil {
		if isUniqueErr(err) {
			return nil, ErrConflict
		}
		return nil, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return nil, ErrNotFound
	}
	return d.GetUserByID(ctx, u.ID)
}

// UserPatch is a partial user update. Nil fields stay unchanged. Providing
// PasswordHash invalidates all previously issued JWTs for the user.
type UserPatch struct {
	Username     *string
	PasswordHash *string
	Role         *string
	IsActive     *bool
}

// UpdateUserAtomic loads, validates and updates a user inside one transaction
// so concurrent admin requests cannot clobber each other and the last-active-
// admin invariant is checked atomically with the write. It returns
// ErrSelfLockout when callerID would deactivate or demote themselves and
// ErrLastAdmin when the change would leave no active admin.
func (d *DB) UpdateUserAtomic(ctx context.Context, id, callerID int64, patch UserPatch) (*User, error) {
	tx, err := d.sql.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()

	cur, err := scanUser(tx.QueryRowContext(ctx, `SELECT `+userCols+` FROM users WHERE id = ?`, id))
	if err != nil {
		return nil, err
	}
	wasActiveAdmin := cur.Role == RoleAdmin && cur.IsActive
	if patch.Username != nil {
		cur.Username = *patch.Username
	}
	if patch.Role != nil {
		cur.Role = *patch.Role
	}
	if patch.IsActive != nil {
		cur.IsActive = *patch.IsActive
	}
	if patch.PasswordHash != nil {
		cur.PasswordHash = *patch.PasswordHash
		cur.TokenVersion++
	}
	if cur.ID == callerID && (cur.Role != RoleAdmin || !cur.IsActive) {
		return nil, ErrSelfLockout
	}
	if wasActiveAdmin && (cur.Role != RoleAdmin || !cur.IsActive) {
		var n int
		if err := tx.QueryRowContext(ctx,
			`SELECT COUNT(*) FROM users WHERE role = ? AND is_active = 1`, RoleAdmin).Scan(&n); err != nil {
			return nil, err
		}
		if n <= 1 {
			return nil, ErrLastAdmin
		}
	}
	res, err := tx.ExecContext(ctx,
		`UPDATE users SET username = ?, password_hash = ?, role = ?, is_active = ?, token_version = ? WHERE id = ?`,
		cur.Username, cur.PasswordHash, cur.Role, cur.IsActive, cur.TokenVersion, cur.ID)
	if err != nil {
		if isUniqueErr(err) {
			return nil, ErrConflict
		}
		return nil, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return nil, ErrNotFound
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return cur, nil
}

// DeleteUserAtomic removes a user inside a transaction, refusing to delete the
// last active admin (ErrLastAdmin). Self-deletion is rejected by the API layer.
func (d *DB) DeleteUserAtomic(ctx context.Context, id int64) error {
	tx, err := d.sql.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	cur, err := scanUser(tx.QueryRowContext(ctx, `SELECT `+userCols+` FROM users WHERE id = ?`, id))
	if err != nil {
		return err
	}
	if cur.Role == RoleAdmin && cur.IsActive {
		var n int
		if err := tx.QueryRowContext(ctx,
			`SELECT COUNT(*) FROM users WHERE role = ? AND is_active = 1`, RoleAdmin).Scan(&n); err != nil {
			return err
		}
		if n <= 1 {
			return ErrLastAdmin
		}
	}
	res, err := tx.ExecContext(ctx, `DELETE FROM users WHERE id = ?`, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return tx.Commit()
}

// BumpTokenVersion invalidates every JWT previously issued for user id.
func (d *DB) BumpTokenVersion(ctx context.Context, id int64) error {
	res, err := d.sql.ExecContext(ctx, `UPDATE users SET token_version = token_version + 1 WHERE id = ?`, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// CountUsers returns the total number of accounts.
func (d *DB) CountUsers(ctx context.Context) (int, error) {
	var n int
	err := d.sql.QueryRowContext(ctx, `SELECT COUNT(*) FROM users`).Scan(&n)
	return n, err
}

// DeleteUser removes a user; stream keys and relay targets cascade.
func (d *DB) DeleteUser(ctx context.Context, id int64) error {
	res, err := d.sql.ExecContext(ctx, `DELETE FROM users WHERE id = ?`, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// CountActiveAdmins returns how many active admin accounts exist.
func (d *DB) CountActiveAdmins(ctx context.Context) (int, error) {
	var n int
	err := d.sql.QueryRowContext(ctx, `SELECT COUNT(*) FROM users WHERE role = ? AND is_active = 1`, RoleAdmin).Scan(&n)
	return n, err
}

// EnsureAdmin creates the initial admin account when no users exist.
// It returns (created, nil) if the account was created.
func (d *DB) EnsureAdmin(ctx context.Context, username, passwordHash string) (bool, error) {
	var n int
	if err := d.sql.QueryRowContext(ctx, `SELECT COUNT(*) FROM users`).Scan(&n); err != nil {
		return false, fmt.Errorf("db: count users: %w", err)
	}
	if n > 0 {
		return false, nil
	}
	if _, err := d.CreateUser(ctx, username, passwordHash, RoleAdmin); err != nil {
		return false, err
	}
	return true, nil
}
