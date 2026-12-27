package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"wherare/internal/protocol"
)

const repoSelect = `SELECT r.id, r.full_name, r.default_branch, r.private,
	COALESCE(u.username, ''), r.created_at, r.window_days, r.max_commits,
	s.last_attempt_at, s.last_success_at, COALESCE(s.last_error, ''),
	s.consecutive_failures, s.next_retry_at,
	s.api_remaining, s.api_reset_at,
	(SELECT COUNT(*) FROM branches b WHERE b.repo_id = r.id AND b.disappeared_at IS NULL),
	(SELECT COUNT(*) FROM branches b WHERE b.repo_id = r.id AND b.disappeared_at IS NOT NULL)
	FROM repos r
	LEFT JOIN users u ON u.id = r.added_by
	LEFT JOIN repo_sync_state s ON s.repo_id = r.id`

func scanRepo(sc scanner) (protocol.Repo, error) {
	var r protocol.Repo
	var private int
	var created int64
	var windowDays, maxCommits, lastAttempt, lastSuccess, remaining, reset, nextRetry sql.NullInt64
	var lastError sql.NullString
	if err := sc.Scan(&r.ID, &r.FullName, &r.DefaultBranch, &private, &r.AddedBy, &created,
		&windowDays, &maxCommits, &lastAttempt, &lastSuccess, &lastError,
		&r.ConsecutiveFailures, &nextRetry, &remaining, &reset,
		&r.BranchCount, &r.DisappearedBranches); err != nil {
		return protocol.Repo{}, err
	}
	r.Private = private != 0
	r.CreatedAt = fromUnix(created)
	if windowDays.Valid {
		v := int(windowDays.Int64)
		r.WindowDays = &v
	}
	if maxCommits.Valid {
		v := int(maxCommits.Int64)
		r.MaxCommits = &v
	}
	r.LastAttemptAt = fromNullUnix(lastAttempt)
	r.LastSuccessAt = fromNullUnix(lastSuccess)
	r.LastError = lastError.String
	r.NextRetryAt = fromNullUnix(nextRetry)
	if remaining.Valid {
		v := int(remaining.Int64)
		r.APIRemaining = &v
	}
	r.APIResetAt = fromNullUnix(reset)
	return r, nil
}

func (s *Store) CreateRepo(ctx context.Context, groupID int64, fullName, defaultBranch string, private bool, addedBy int64, windowDays, maxCommits *int, now time.Time) (protocol.Repo, error) {
	res, err := s.db.ExecContext(ctx,
		`INSERT INTO repos (group_id, full_name, default_branch, private, added_by, created_at, window_days, max_commits)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		groupID, fullName, defaultBranch, boolToInt(private), addedBy, unix(now),
		nullableInt(windowDays), nullableInt(maxCommits))
	if err != nil {
		if isUniqueViolation(err) {
			return protocol.Repo{}, ErrConflict
		}
		return protocol.Repo{}, fmt.Errorf("create repo: %w", err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		return protocol.Repo{}, fmt.Errorf("create repo: %w", err)
	}
	_, _ = s.db.ExecContext(ctx,
		`INSERT OR IGNORE INTO repo_sync_state (repo_id) VALUES (?)`, id)
	return s.GetRepo(ctx, id)
}

func nullableInt(v *int) any {
	if v == nil || *v == 0 {
		return nil
	}
	return *v
}

func intPtrValue(v *int) any {
	if v == nil {
		return nil
	}
	return *v
}

func (s *Store) GetRepo(ctx context.Context, id int64) (protocol.Repo, error) {
	r, err := scanRepo(s.db.QueryRowContext(ctx, repoSelect+` WHERE r.id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return protocol.Repo{}, ErrNotFound
	}
	if err != nil {
		return protocol.Repo{}, fmt.Errorf("get repo: %w", err)
	}
	return r, nil
}

func (s *Store) GetRepoByFullName(ctx context.Context, fullName string) (protocol.Repo, error) {
	r, err := scanRepo(s.db.QueryRowContext(ctx, repoSelect+` WHERE r.full_name = ?`, fullName))
	if errors.Is(err, sql.ErrNoRows) {
		return protocol.Repo{}, ErrNotFound
	}
	if err != nil {
		return protocol.Repo{}, fmt.Errorf("get repo: %w", err)
	}
	return r, nil
}

func (s *Store) ListRepos(ctx context.Context, groupID int64) ([]protocol.Repo, error) {
	rows, err := s.db.QueryContext(ctx, repoSelect+` WHERE r.group_id = ? ORDER BY r.full_name`, groupID)
	if err != nil {
		return nil, fmt.Errorf("list repos: %w", err)
	}
	defer rows.Close()
	out := make([]protocol.Repo, 0)
	for rows.Next() {
		r, err := scanRepo(rows)
		if err != nil {
			return nil, fmt.Errorf("scan repo: %w", err)
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func (s *Store) DeleteRepo(ctx context.Context, id int64) error {
	res, err := s.db.ExecContext(ctx, `DELETE FROM repos WHERE id = ?`, id)
	if err != nil {
		return fmt.Errorf("delete repo: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// UpdateRepoConfig updates per-repository overrides. A zero value clears the
// override so the repository falls back to the server-wide setting.
func (s *Store) UpdateRepoConfig(ctx context.Context, id int64, windowDays, maxCommits *int) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if windowDays != nil {
		if _, err := tx.ExecContext(ctx, `UPDATE repos SET window_days = ? WHERE id = ?`, nullableInt(windowDays), id); err != nil {
			return fmt.Errorf("update repo window: %w", err)
		}
	}
	if maxCommits != nil {
		if _, err := tx.ExecContext(ctx, `UPDATE repos SET max_commits = ? WHERE id = ?`, nullableInt(maxCommits), id); err != nil {
			return fmt.Errorf("update repo max commits: %w", err)
		}
	}
	var exists int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM repos WHERE id = ?`, id).Scan(&exists); err != nil {
		return err
	}
	if exists == 0 {
		return ErrNotFound
	}
	return tx.Commit()
}
