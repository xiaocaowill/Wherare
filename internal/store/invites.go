package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"wherare/internal/protocol"
)

func (s *Store) CreateInvite(ctx context.Context, id string, groupID int64, codeHash string, createdBy *int64, expiresAt time.Time, maxUses int, now time.Time) error {
	var creator any
	if createdBy != nil {
		creator = *createdBy
	}
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO invites (id, group_id, code_hash, created_by, expires_at, max_uses, created_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?)`,
		id, groupID, codeHash, creator, unix(expiresAt), maxUses, unix(now))
	if err != nil {
		return fmt.Errorf("create invite: %w", err)
	}
	return nil
}

func (s *Store) GetInviteByHash(ctx context.Context, codeHash string) (protocol.Invite, error) {
	var inv protocol.Invite
	var expires, created int64
	var revoked sql.NullInt64
	var creator sql.NullString
	err := s.db.QueryRowContext(ctx,
		`SELECT i.id, i.expires_at, i.max_uses, i.used_count, i.revoked_at, i.created_at,
		        COALESCE(u.username, '')
		 FROM invites i LEFT JOIN users u ON u.id = i.created_by
		 WHERE i.code_hash = ?`, codeHash).
		Scan(&inv.ID, &expires, &inv.MaxUses, &inv.UsedCount, &revoked, &created, &creator)
	if errors.Is(err, sql.ErrNoRows) {
		return protocol.Invite{}, ErrNotFound
	}
	if err != nil {
		return protocol.Invite{}, fmt.Errorf("get invite: %w", err)
	}
	inv.ExpiresAt = fromUnix(expires)
	inv.CreatedAt = fromUnix(created)
	inv.RevokedAt = fromNullUnix(revoked)
	inv.CreatedBy = creator.String
	return inv, nil
}

func (s *Store) ListInvites(ctx context.Context) ([]protocol.Invite, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT i.id, i.expires_at, i.max_uses, i.used_count, i.revoked_at, i.created_at,
		        COALESCE(u.username, '')
		 FROM invites i LEFT JOIN users u ON u.id = i.created_by
		 ORDER BY i.created_at DESC, i.id DESC`)
	if err != nil {
		return nil, fmt.Errorf("list invites: %w", err)
	}
	defer rows.Close()
	out := make([]protocol.Invite, 0)
	for rows.Next() {
		var inv protocol.Invite
		var expires, created int64
		var revoked sql.NullInt64
		if err := rows.Scan(&inv.ID, &expires, &inv.MaxUses, &inv.UsedCount, &revoked,
			&created, &inv.CreatedBy); err != nil {
			return nil, fmt.Errorf("scan invite: %w", err)
		}
		inv.ExpiresAt = fromUnix(expires)
		inv.CreatedAt = fromUnix(created)
		inv.RevokedAt = fromNullUnix(revoked)
		out = append(out, inv)
	}
	return out, rows.Err()
}

func (s *Store) RevokeInvite(ctx context.Context, id string, now time.Time) error {
	res, err := s.db.ExecContext(ctx,
		`UPDATE invites SET revoked_at = ?
		 WHERE id = ? AND revoked_at IS NULL AND used_count < max_uses AND expires_at > ?`,
		unix(now), id, unix(now))
	if err != nil {
		return fmt.Errorf("revoke invite: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}
