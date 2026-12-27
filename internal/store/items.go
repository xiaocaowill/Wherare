package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"wherare/internal/protocol"
)

const workItemSelect = `SELECT i.id, i.kind, i.title, i.body_md, i.status, i.priority,
	i.assignee_user_id, COALESCE(a.username, ''), COALESCE(c.username, ''),
	COALESCE(u.username, ''), i.created_at, i.updated_at, i.version
	FROM work_items i
	LEFT JOIN users a ON a.id = i.assignee_user_id
	LEFT JOIN users c ON c.id = i.created_by
	LEFT JOIN users u ON u.id = i.updated_by`

func scanWorkItem(sc scanner) (protocol.WorkItem, error) {
	var it protocol.WorkItem
	var assignee sql.NullInt64
	var created, updated int64
	if err := sc.Scan(&it.ID, &it.Kind, &it.Title, &it.BodyMD, &it.Status, &it.Priority,
		&assignee, &it.Assignee, &it.CreatedBy, &it.UpdatedBy, &created, &updated, &it.Version); err != nil {
		return protocol.WorkItem{}, err
	}
	if assignee.Valid {
		v := assignee.Int64
		it.AssigneeUserID = &v
	}
	it.CreatedAt = fromUnix(created)
	it.UpdatedAt = fromUnix(updated)
	return it, nil
}

type queryRower interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

func getWorkItem(ctx context.Context, q queryRower, id int64) (protocol.WorkItem, error) {
	it, err := scanWorkItem(q.QueryRowContext(ctx, workItemSelect+` WHERE i.id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return protocol.WorkItem{}, ErrNotFound
	}
	if err != nil {
		return protocol.WorkItem{}, fmt.Errorf("get work item: %w", err)
	}
	return it, nil
}

func (s *Store) GetWorkItem(ctx context.Context, id int64) (protocol.WorkItem, error) {
	return getWorkItem(ctx, s.db, id)
}

func (s *Store) CreateWorkItem(ctx context.Context, groupID int64, kind, title, body, status, priority string, assignee *int64, actor int64, now time.Time) (protocol.WorkItem, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return protocol.WorkItem{}, err
	}
	defer func() { _ = tx.Rollback() }()
	res, err := tx.ExecContext(ctx,
		`INSERT INTO work_items
		    (group_id, kind, title, body_md, status, priority, assignee_user_id,
		     created_by, updated_by, created_at, updated_at, version)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 1)`,
		groupID, kind, title, body, status, priority, nullableInt64(assignee), actor, actor, unix(now), unix(now))
	if err != nil {
		return protocol.WorkItem{}, fmt.Errorf("create work item: %w", err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		return protocol.WorkItem{}, err
	}
	item, err := getWorkItem(ctx, tx, id)
	if err != nil {
		return protocol.WorkItem{}, err
	}
	if err := insertHistory(ctx, tx, item, actor, now); err != nil {
		return protocol.WorkItem{}, err
	}
	if err := tx.Commit(); err != nil {
		return protocol.WorkItem{}, err
	}
	return item, nil
}

func nullableInt64(v *int64) any {
	if v == nil {
		return nil
	}
	return *v
}

func insertHistory(ctx context.Context, tx *sql.Tx, item protocol.WorkItem, changedBy int64, now time.Time) error {
	raw, err := json.Marshal(item)
	if err != nil {
		return fmt.Errorf("marshal work item snapshot: %w", err)
	}
	_, err = tx.ExecContext(ctx,
		`INSERT INTO work_item_history (item_id, version, changed_by, snapshot_json, created_at)
		 VALUES (?, ?, ?, ?, ?)`,
		item.ID, item.Version, changedBy, string(raw), unix(now))
	if err != nil {
		return fmt.Errorf("insert work item history: %w", err)
	}
	return nil
}

// UpdateWorkItemCAS applies an update only when the caller's version still
// matches. On success it increments the version and records a full snapshot.
func (s *Store) UpdateWorkItemCAS(ctx context.Context, id int64, expectedVersion int, title, body, status, priority string, assignee *int64, changedBy int64, now time.Time) (protocol.WorkItem, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return protocol.WorkItem{}, err
	}
	defer func() { _ = tx.Rollback() }()
	res, err := tx.ExecContext(ctx,
		`UPDATE work_items SET title = ?, body_md = ?, status = ?, priority = ?,
		    assignee_user_id = ?, updated_by = ?, updated_at = ?, version = version + 1
		 WHERE id = ? AND version = ?`,
		title, body, status, priority, nullableInt64(assignee), changedBy, unix(now), id, expectedVersion)
	if err != nil {
		return protocol.WorkItem{}, fmt.Errorf("update work item: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		var exists int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM work_items WHERE id = ?`, id).Scan(&exists); err != nil {
			return protocol.WorkItem{}, err
		}
		if exists == 0 {
			return protocol.WorkItem{}, ErrNotFound
		}
		return protocol.WorkItem{}, ErrConflict
	}
	item, err := getWorkItem(ctx, tx, id)
	if err != nil {
		return protocol.WorkItem{}, err
	}
	if err := insertHistory(ctx, tx, item, changedBy, now); err != nil {
		return protocol.WorkItem{}, err
	}
	if err := tx.Commit(); err != nil {
		return protocol.WorkItem{}, err
	}
	return item, nil
}

type WorkItemFilter struct {
	GroupID    int64
	Kind       string
	Status     string
	Priority   string
	AssigneeID *int64
	CreatedBy  *int64
	Query      string
	Cursor     int64
	Limit      int
}

func (s *Store) ListWorkItems(ctx context.Context, f WorkItemFilter) ([]protocol.WorkItem, string, error) {
	if f.Limit <= 0 || f.Limit > 500 {
		f.Limit = 50
	}
	where := []string{"i.group_id = ?"}
	args := []any{f.GroupID}
	if f.Kind != "" {
		where = append(where, "i.kind = ?")
		args = append(args, f.Kind)
	}
	if f.Status != "" {
		where = append(where, "i.status = ?")
		args = append(args, f.Status)
	}
	if f.Priority != "" {
		where = append(where, "i.priority = ?")
		args = append(args, f.Priority)
	}
	if f.AssigneeID != nil {
		where = append(where, "i.assignee_user_id = ?")
		args = append(args, *f.AssigneeID)
	}
	if f.CreatedBy != nil {
		where = append(where, "i.created_by = ?")
		args = append(args, *f.CreatedBy)
	}
	if f.Query != "" {
		where = append(where, "(i.title LIKE ? OR i.body_md LIKE ?)")
		like := "%" + f.Query + "%"
		args = append(args, like, like)
	}
	if f.Cursor > 0 {
		where = append(where, "i.id < ?")
		args = append(args, f.Cursor)
	}
	query := workItemSelect + ` WHERE ` + strings.Join(where, " AND ") +
		` ORDER BY i.id DESC LIMIT ?`
	args = append(args, f.Limit)
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, "", fmt.Errorf("list work items: %w", err)
	}
	defer rows.Close()
	out := make([]protocol.WorkItem, 0)
	for rows.Next() {
		it, err := scanWorkItem(rows)
		if err != nil {
			return nil, "", fmt.Errorf("scan work item: %w", err)
		}
		out = append(out, it)
	}
	if err := rows.Err(); err != nil {
		return nil, "", err
	}
	next := ""
	if len(out) == f.Limit && len(out) > 0 {
		next = fmt.Sprintf("%d", out[len(out)-1].ID)
	}
	return out, next, nil
}

func (s *Store) ListWorkItemHistory(ctx context.Context, itemID int64) ([]protocol.WorkItemHistory, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT h.item_id, h.version, COALESCE(u.username, ''), h.created_at, h.snapshot_json
		 FROM work_item_history h LEFT JOIN users u ON u.id = h.changed_by
		 WHERE h.item_id = ? ORDER BY h.version DESC`, itemID)
	if err != nil {
		return nil, fmt.Errorf("list work item history: %w", err)
	}
	defer rows.Close()
	out := make([]protocol.WorkItemHistory, 0)
	for rows.Next() {
		var h protocol.WorkItemHistory
		var created int64
		var raw string
		if err := rows.Scan(&h.ItemID, &h.Version, &h.ChangedBy, &created, &raw); err != nil {
			return nil, err
		}
		h.CreatedAt = fromUnix(created)
		if err := json.Unmarshal([]byte(raw), &h.Snapshot); err != nil {
			return nil, fmt.Errorf("decode work item snapshot: %w", err)
		}
		out = append(out, h)
	}
	return out, rows.Err()
}
