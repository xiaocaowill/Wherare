package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"wherare/internal/protocol"
)

type UserAuth struct {
	User         protocol.User
	PasswordHash string
	Role         string
}

func scanUser(sc scanner) (protocol.User, error) {
	var u protocol.User
	var isAdmin, disabled int
	var created int64
	if err := sc.Scan(&u.ID, &u.Username, &u.DisplayName, &isAdmin, &disabled, &created); err != nil {
		return protocol.User{}, err
	}
	u.IsAdmin = isAdmin != 0
	u.Disabled = disabled != 0
	u.CreatedAt = fromUnix(created)
	return u, nil
}

func (s *Store) CreateUser(ctx context.Context, groupID int64, username, displayName, passwordHash string, isAdmin bool, role string, now time.Time) (protocol.User, error) {
	if displayName == "" {
		displayName = username
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return protocol.User{}, fmt.Errorf("begin create user: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	res, err := tx.ExecContext(ctx,
		`INSERT INTO users (username, display_name, password_hash, is_admin, created_at)
		 VALUES (?, ?, ?, ?, ?)`,
		username, displayName, passwordHash, boolToInt(isAdmin), unix(now))
	if err != nil {
		if isUniqueViolation(err) {
			return protocol.User{}, ErrUsernameTaken
		}
		return protocol.User{}, fmt.Errorf("create user: %w", err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		return protocol.User{}, fmt.Errorf("create user: %w", err)
	}
	if role == "" {
		role = protocol.RoleMember
	}
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO memberships (group_id, user_id, role, joined_at) VALUES (?, ?, ?, ?)`,
		groupID, id, role, unix(now)); err != nil {
		return protocol.User{}, fmt.Errorf("create membership: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return protocol.User{}, fmt.Errorf("commit create user: %w", err)
	}
	return protocol.User{
		ID: id, Username: username, DisplayName: displayName, IsAdmin: isAdmin, CreatedAt: now.UTC(),
	}, nil
}

// CreateUserWithInvite atomically consumes an invite and creates a member account.
func (s *Store) CreateUserWithInvite(ctx context.Context, username, displayName, passwordHash, inviteHash string, now time.Time) (protocol.User, int64, error) {
	if displayName == "" {
		displayName = username
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return protocol.User{}, 0, fmt.Errorf("begin register: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	var inviteID string
	var groupID int64
	err = tx.QueryRowContext(ctx,
		`SELECT id, group_id FROM invites
		 WHERE code_hash = ? AND revoked_at IS NULL AND expires_at > ? AND used_count < max_uses`,
		inviteHash, unix(now)).Scan(&inviteID, &groupID)
	if errors.Is(err, sql.ErrNoRows) {
		return protocol.User{}, 0, ErrInviteInvalid
	}
	if err != nil {
		return protocol.User{}, 0, fmt.Errorf("look up invite: %w", err)
	}
	res, err := tx.ExecContext(ctx,
		`UPDATE invites SET used_count = used_count + 1
		 WHERE id = ? AND revoked_at IS NULL AND expires_at > ? AND used_count < max_uses`,
		inviteID, unix(now))
	if err != nil {
		return protocol.User{}, 0, fmt.Errorf("consume invite: %w", err)
	}
	if n, _ := res.RowsAffected(); n != 1 {
		return protocol.User{}, 0, ErrInviteInvalid
	}
	res, err = tx.ExecContext(ctx,
		`INSERT INTO users (username, display_name, password_hash, is_admin, created_at)
		 VALUES (?, ?, ?, 0, ?)`,
		username, displayName, passwordHash, unix(now))
	if err != nil {
		if isUniqueViolation(err) {
			return protocol.User{}, 0, ErrUsernameTaken
		}
		return protocol.User{}, 0, fmt.Errorf("create user: %w", err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		return protocol.User{}, 0, fmt.Errorf("create user: %w", err)
	}
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO memberships (group_id, user_id, role, joined_at) VALUES (?, ?, 'member', ?)`,
		groupID, id, unix(now)); err != nil {
		return protocol.User{}, 0, fmt.Errorf("create membership: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return protocol.User{}, 0, fmt.Errorf("commit register: %w", err)
	}
	return protocol.User{
		ID: id, Username: username, DisplayName: displayName, CreatedAt: now.UTC(),
	}, groupID, nil
}

func (s *Store) GetUserByID(ctx context.Context, id int64) (protocol.User, error) {
	u, err := scanUser(s.db.QueryRowContext(ctx,
		`SELECT id, username, display_name, is_admin, disabled_at IS NOT NULL, created_at
		 FROM users WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return protocol.User{}, ErrNotFound
	}
	if err != nil {
		return protocol.User{}, fmt.Errorf("get user: %w", err)
	}
	return u, nil
}

func (s *Store) getUserAuth(ctx context.Context, where string, arg any) (UserAuth, error) {
	var out UserAuth
	var isAdmin, disabled int
	var created int64
	var role sql.NullString
	err := s.db.QueryRowContext(ctx,
		`SELECT u.id, u.username, u.display_name, u.password_hash, u.is_admin,
		        u.disabled_at IS NOT NULL, u.created_at, m.role
		 FROM users u
		 LEFT JOIN groups g ON g.id = (SELECT id FROM groups ORDER BY id LIMIT 1)
		 LEFT JOIN memberships m ON m.user_id = u.id AND m.group_id = g.id
		 WHERE `+where, arg).
		Scan(&out.User.ID, &out.User.Username, &out.User.DisplayName, &out.PasswordHash,
			&isAdmin, &disabled, &created, &role)
	if errors.Is(err, sql.ErrNoRows) {
		return UserAuth{}, ErrNotFound
	}
	if err != nil {
		return UserAuth{}, fmt.Errorf("get user auth: %w", err)
	}
	out.User.IsAdmin = isAdmin != 0
	out.User.Disabled = disabled != 0
	out.User.CreatedAt = fromUnix(created)
	if out.User.IsAdmin {
		out.Role = protocol.RoleAdmin
	} else if role.Valid {
		out.Role = role.String
	} else {
		out.Role = protocol.RoleMember
	}
	return out, nil
}

func (s *Store) GetUserAuthByUsername(ctx context.Context, username string) (UserAuth, error) {
	return s.getUserAuth(ctx, "u.username = ?", username)
}

func (s *Store) GetUserAuthByID(ctx context.Context, id int64) (UserAuth, error) {
	return s.getUserAuth(ctx, "u.id = ?", id)
}

func (s *Store) GetUserAuthBySession(ctx context.Context, tokenHash string, now time.Time) (UserAuth, string, time.Time, error) {
	var out UserAuth
	var sessionID string
	var isAdmin, disabled int
	var created, expires int64
	var role sql.NullString
	err := s.db.QueryRowContext(ctx,
		`SELECT s.id, s.expires_at, u.id, u.username, u.display_name, u.password_hash,
		        u.is_admin, u.disabled_at IS NOT NULL, u.created_at, m.role
		 FROM sessions s
		 JOIN users u ON u.id = s.user_id
		 LEFT JOIN groups g ON g.id = (SELECT id FROM groups ORDER BY id LIMIT 1)
		 LEFT JOIN memberships m ON m.user_id = u.id AND m.group_id = g.id
		 WHERE s.token_hash = ? AND s.revoked_at IS NULL AND s.expires_at > ? AND u.disabled_at IS NULL`,
		tokenHash, unix(now)).
		Scan(&sessionID, &expires, &out.User.ID, &out.User.Username, &out.User.DisplayName,
			&out.PasswordHash, &isAdmin, &disabled, &created, &role)
	if errors.Is(err, sql.ErrNoRows) {
		return UserAuth{}, "", time.Time{}, ErrNotFound
	}
	if err != nil {
		return UserAuth{}, "", time.Time{}, fmt.Errorf("get session: %w", err)
	}
	out.User.IsAdmin = isAdmin != 0
	out.User.Disabled = disabled != 0
	out.User.CreatedAt = fromUnix(created)
	if out.User.IsAdmin {
		out.Role = protocol.RoleAdmin
	} else if role.Valid {
		out.Role = role.String
	} else {
		out.Role = protocol.RoleMember
	}
	return out, sessionID, fromUnix(expires), nil
}

func (s *Store) UpdatePasswordHash(ctx context.Context, userID int64, hash string) error {
	res, err := s.db.ExecContext(ctx, `UPDATE users SET password_hash = ? WHERE id = ?`, hash, userID)
	if err != nil {
		return fmt.Errorf("update password: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

func (s *Store) SetUserDisabled(ctx context.Context, userID int64, disabled bool, now time.Time) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	var isAdmin int
	var alreadyDisabled sql.NullInt64
	err = tx.QueryRowContext(ctx,
		`SELECT is_admin, disabled_at FROM users WHERE id = ?`, userID).Scan(&isAdmin, &alreadyDisabled)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return fmt.Errorf("load user: %w", err)
	}
	if disabled && isAdmin != 0 && !alreadyDisabled.Valid {
		var count int
		if err := tx.QueryRowContext(ctx,
			`SELECT COUNT(*) FROM users WHERE is_admin = 1 AND disabled_at IS NULL`).Scan(&count); err != nil {
			return fmt.Errorf("count admins: %w", err)
		}
		if count <= 1 {
			return ErrLastAdmin
		}
	}
	if disabled {
		if _, err := tx.ExecContext(ctx,
			`UPDATE users SET disabled_at = COALESCE(disabled_at, ?) WHERE id = ?`, unix(now), userID); err != nil {
			return fmt.Errorf("disable user: %w", err)
		}
		if _, err := tx.ExecContext(ctx,
			`UPDATE sessions SET revoked_at = ? WHERE user_id = ? AND revoked_at IS NULL`,
			unix(now), userID); err != nil {
			return fmt.Errorf("revoke sessions: %w", err)
		}
	} else if _, err := tx.ExecContext(ctx, `UPDATE users SET disabled_at = NULL WHERE id = ?`, userID); err != nil {
		return fmt.Errorf("enable user: %w", err)
	}
	return tx.Commit()
}

func (s *Store) SetUserAdmin(ctx context.Context, userID int64, isAdmin bool) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	var current, disabled sql.NullInt64
	err = tx.QueryRowContext(ctx,
		`SELECT is_admin, disabled_at FROM users WHERE id = ?`, userID).Scan(&current, &disabled)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return fmt.Errorf("load user: %w", err)
	}
	if !isAdmin && current.Int64 == 1 && !disabled.Valid {
		var count int
		if err := tx.QueryRowContext(ctx,
			`SELECT COUNT(*) FROM users WHERE is_admin = 1 AND disabled_at IS NULL`).Scan(&count); err != nil {
			return fmt.Errorf("count admins: %w", err)
		}
		if count <= 1 {
			return ErrLastAdmin
		}
	}
	if _, err := tx.ExecContext(ctx, `UPDATE users SET is_admin = ? WHERE id = ?`, boolToInt(isAdmin), userID); err != nil {
		return fmt.Errorf("set admin: %w", err)
	}
	return tx.Commit()
}

func (s *Store) ListMembers(ctx context.Context) ([]protocol.Member, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT u.id, u.username, u.display_name, u.is_admin, u.disabled_at IS NOT NULL,
		        u.created_at, m.role, m.joined_at
		 FROM memberships m
		 JOIN users u ON u.id = m.user_id
		 ORDER BY u.id`)
	if err != nil {
		return nil, fmt.Errorf("list members: %w", err)
	}
	defer rows.Close()
	members := make([]protocol.Member, 0)
	for rows.Next() {
		var m protocol.Member
		var isAdmin, disabled int
		var created, joined int64
		if err := rows.Scan(&m.ID, &m.Username, &m.DisplayName, &isAdmin, &disabled,
			&created, &m.Role, &joined); err != nil {
			return nil, fmt.Errorf("scan member: %w", err)
		}
		m.IsAdmin = isAdmin != 0
		m.Disabled = disabled != 0
		m.CreatedAt = fromUnix(created)
		m.JoinedAt = fromUnix(joined)
		if m.IsAdmin {
			m.Role = protocol.RoleAdmin
		}
		members = append(members, m)
	}
	return members, rows.Err()
}

func (s *Store) SetMemberRole(ctx context.Context, userID int64, role string) error {
	res, err := s.db.ExecContext(ctx,
		`UPDATE memberships SET role = ?
		 WHERE user_id = ? AND group_id = (SELECT id FROM groups ORDER BY id LIMIT 1)`,
		role, userID)
	if err != nil {
		return fmt.Errorf("set member role: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

func (s *Store) CountActiveAdmins(ctx context.Context) (int, error) {
	var n int
	if err := s.db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM users WHERE is_admin = 1 AND disabled_at IS NULL`).Scan(&n); err != nil {
		return 0, err
	}
	return n, nil
}

func (s *Store) IsActiveMember(ctx context.Context, userID int64) (bool, error) {
	var n int
	err := s.db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM memberships m JOIN users u ON u.id = m.user_id
		 WHERE m.user_id = ? AND u.disabled_at IS NULL`, userID).Scan(&n)
	if err != nil {
		return false, err
	}
	return n > 0, nil
}
