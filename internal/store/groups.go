package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"wherare/internal/protocol"
)

func (s *Store) CreateGroup(ctx context.Context, name string, now time.Time) (protocol.Group, error) {
	res, err := s.db.ExecContext(ctx,
		`INSERT INTO groups (name, created_at) VALUES (?, ?)`, name, unix(now))
	if err != nil {
		return protocol.Group{}, fmt.Errorf("create group: %w", err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		return protocol.Group{}, fmt.Errorf("create group: %w", err)
	}
	return protocol.Group{ID: id, Name: name, CreatedAt: now.UTC()}, nil
}

func (s *Store) GetGroup(ctx context.Context) (protocol.Group, error) {
	var g protocol.Group
	var created int64
	err := s.db.QueryRowContext(ctx,
		`SELECT id, name, created_at FROM groups ORDER BY id LIMIT 1`).Scan(&g.ID, &g.Name, &created)
	if errors.Is(err, sql.ErrNoRows) {
		return protocol.Group{}, ErrNotFound
	}
	if err != nil {
		return protocol.Group{}, fmt.Errorf("get group: %w", err)
	}
	g.CreatedAt = fromUnix(created)
	return g, nil
}
