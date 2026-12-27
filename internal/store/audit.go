package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"time"

	"wherare/internal/protocol"
)

func (s *Store) AddAudit(ctx context.Context, actorType string, actorID *int64, action, targetType, targetID string, details any, now time.Time) error {
	raw := []byte("{}")
	if details != nil {
		var err error
		raw, err = json.Marshal(details)
		if err != nil {
			return fmt.Errorf("marshal audit details: %w", err)
		}
	}
	var actor any
	if actorID != nil {
		actor = *actorID
	}
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO audit_log (actor_type, actor_id, action, target_type, target_id, details_json, created_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?)`,
		actorType, actor, action, targetType, targetID, string(raw), unix(now))
	if err != nil {
		return fmt.Errorf("add audit entry: %w", err)
	}
	return nil
}

func (s *Store) ListAudit(ctx context.Context, limit int, cursor int64) ([]protocol.AuditEntry, string, error) {
	if limit <= 0 || limit > 500 {
		limit = 50
	}
	query := `SELECT a.id, a.actor_type, a.actor_id, COALESCE(u.username, ''), a.action,
		a.target_type, a.target_id, a.details_json, a.created_at
		FROM audit_log a LEFT JOIN users u ON u.id = a.actor_id`
	args := []any{}
	if cursor > 0 {
		query += ` WHERE a.id < ?`
		args = append(args, cursor)
	}
	query += ` ORDER BY a.id DESC LIMIT ?`
	args = append(args, limit)
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, "", fmt.Errorf("list audit: %w", err)
	}
	defer rows.Close()
	out := make([]protocol.AuditEntry, 0)
	for rows.Next() {
		var e protocol.AuditEntry
		var actorID sql.NullInt64
		var details string
		var created int64
		if err := rows.Scan(&e.ID, &e.ActorType, &actorID, &e.Actor, &e.Action,
			&e.TargetType, &e.TargetID, &details, &created); err != nil {
			return nil, "", fmt.Errorf("scan audit: %w", err)
		}
		if actorID.Valid {
			v := actorID.Int64
			e.ActorID = &v
		}
		e.CreatedAt = fromUnix(created)
		if details != "" {
			_ = json.Unmarshal([]byte(details), &e.Details)
		}
		out = append(out, e)
	}
	if err := rows.Err(); err != nil {
		return nil, "", err
	}
	next := ""
	if len(out) == limit && len(out) > 0 {
		next = fmt.Sprintf("%d", out[len(out)-1].ID)
	}
	return out, next, nil
}
