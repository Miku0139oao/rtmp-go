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

// User is an account row.
type User struct {
	ID           int64     `json:"id"`
	Username     string    `json:"username"`
	PasswordHash string    `json:"-"`
	Role         string    `json:"role"`
	IsActive     bool      `json:"is_active"`
	CreatedAt    time.Time `json:"created_at"`
}

const userCols = `id, username, password_hash, role, is_active, created_at`

func scanUser(s interface{ Scan(...any) error }) (*User, error) {
	var u User
	if err := s.Scan(&u.ID, &u.Username, &u.PasswordHash, &u.Role, &u.IsActive, &u.CreatedAt); err != nil {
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
		`UPDATE users SET username = ?, password_hash = ?, role = ?, is_active = ? WHERE id = ?`,
		u.Username, u.PasswordHash, u.Role, u.IsActive, u.ID)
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
