package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"wherare/internal/protocol"
)

type RepoState struct {
	LastAttemptAt       *time.Time
	LastSuccessAt       *time.Time
	LastError           string
	ConsecutiveFailures int
	NextRetryAt         *time.Time
	APIRemaining        *int
	APIResetAt          *time.Time
}

func (s *Store) SaveRepoState(ctx context.Context, repoID int64, st RepoState) error {
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO repo_sync_state
		    (repo_id, last_attempt_at, last_success_at, last_error, consecutive_failures,
		     next_retry_at, api_remaining, api_reset_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?)
		 ON CONFLICT(repo_id) DO UPDATE SET
		    last_attempt_at = excluded.last_attempt_at,
		    last_success_at = excluded.last_success_at,
		    last_error = excluded.last_error,
		    consecutive_failures = excluded.consecutive_failures,
		    next_retry_at = excluded.next_retry_at,
		    api_remaining = excluded.api_remaining,
		    api_reset_at = excluded.api_reset_at`,
		repoID, unixPtr(st.LastAttemptAt), unixPtr(st.LastSuccessAt), st.LastError,
		st.ConsecutiveFailures, unixPtr(st.NextRetryAt), intPtrValue(st.APIRemaining), unixPtr(st.APIResetAt))
	if err != nil {
		return fmt.Errorf("save repo state: %w", err)
	}
	return nil
}

func (s *Store) GetRepoState(ctx context.Context, repoID int64) (RepoState, error) {
	var st RepoState
	var lastAttempt, lastSuccess, nextRetry, remaining, reset sql.NullInt64
	err := s.db.QueryRowContext(ctx,
		`SELECT last_attempt_at, last_success_at, last_error, consecutive_failures,
		        next_retry_at, api_remaining, api_reset_at
		 FROM repo_sync_state WHERE repo_id = ?`, repoID).
		Scan(&lastAttempt, &lastSuccess, &st.LastError, &st.ConsecutiveFailures,
			&nextRetry, &remaining, &reset)
	if errors.Is(err, sql.ErrNoRows) {
		return RepoState{}, nil
	}
	if err != nil {
		return RepoState{}, fmt.Errorf("get repo state: %w", err)
	}
	st.LastAttemptAt = fromNullUnix(lastAttempt)
	st.LastSuccessAt = fromNullUnix(lastSuccess)
	st.NextRetryAt = fromNullUnix(nextRetry)
	if remaining.Valid {
		v := int(remaining.Int64)
		st.APIRemaining = &v
	}
	st.APIResetAt = fromNullUnix(reset)
	return st, nil
}

func (s *Store) CreateSyncRun(ctx context.Context, run protocol.SyncRun, triggeredBy *int64) error {
	var actor any
	if triggeredBy != nil {
		actor = *triggeredBy
	}
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO sync_runs
		    (id, repo_id, mode, trigger, triggered_by, status, started_at, finished_at,
		     pages, fetched, upserted, error_message, since_at, until_at, branch_filter,
		     truncated, branches_processed, branches_skipped, checkpoint)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		run.ID, run.RepoID, run.Mode, run.Trigger, actor, run.Status, unix(run.StartedAt),
		unixPtr(run.FinishedAt), run.Pages, run.Fetched, run.Upserted, run.ErrorMessage,
		unixPtr(run.Since), unixPtr(run.Until), run.BranchFilter, boolToInt(run.Truncated),
		run.BranchesProcessed, run.BranchesSkipped, run.Checkpoint)
	if err != nil {
		return fmt.Errorf("create sync run: %w", err)
	}
	return nil
}

func (s *Store) UpdateSyncRunProgress(ctx context.Context, run protocol.SyncRun) error {
	_, err := s.db.ExecContext(ctx,
		`UPDATE sync_runs SET pages = ?, fetched = ?, upserted = ?, truncated = ?,
		    branches_processed = ?, branches_skipped = ?, checkpoint = ?, error_message = ?
		 WHERE id = ?`,
		run.Pages, run.Fetched, run.Upserted, boolToInt(run.Truncated),
		run.BranchesProcessed, run.BranchesSkipped, run.Checkpoint, run.ErrorMessage, run.ID)
	if err != nil {
		return fmt.Errorf("update sync run progress: %w", err)
	}
	return nil
}

func (s *Store) FinishSyncRun(ctx context.Context, run protocol.SyncRun) error {
	_, err := s.db.ExecContext(ctx,
		`UPDATE sync_runs SET status = ?, finished_at = ?, pages = ?, fetched = ?, upserted = ?,
		    error_message = ?, truncated = ?, branches_processed = ?, branches_skipped = ?,
		    checkpoint = ?
		 WHERE id = ?`,
		run.Status, unixPtr(run.FinishedAt), run.Pages, run.Fetched, run.Upserted,
		run.ErrorMessage, boolToInt(run.Truncated), run.BranchesProcessed,
		run.BranchesSkipped, run.Checkpoint, run.ID)
	if err != nil {
		return fmt.Errorf("finish sync run: %w", err)
	}
	return nil
}

const syncRunSelect = `SELECT s.id, s.repo_id, COALESCE(r.full_name, ''), s.mode, s.trigger,
	COALESCE(u.username, ''), s.status, s.started_at, s.finished_at, s.pages, s.fetched,
	s.upserted, s.error_message, s.since_at, s.until_at, s.branch_filter, s.truncated,
	s.branches_processed, s.branches_skipped, s.checkpoint
	FROM sync_runs s
	LEFT JOIN repos r ON r.id = s.repo_id
	LEFT JOIN users u ON u.id = s.triggered_by`

func scanSyncRun(sc scanner) (protocol.SyncRun, error) {
	var run protocol.SyncRun
	var started int64
	var finished, since, until sql.NullInt64
	var truncated int
	if err := sc.Scan(&run.ID, &run.RepoID, &run.Repo, &run.Mode, &run.Trigger,
		&run.TriggeredBy, &run.Status, &started, &finished, &run.Pages, &run.Fetched,
		&run.Upserted, &run.ErrorMessage, &since, &until, &run.BranchFilter, &truncated,
		&run.BranchesProcessed, &run.BranchesSkipped, &run.Checkpoint); err != nil {
		return protocol.SyncRun{}, err
	}
	run.StartedAt = fromUnix(started)
	run.FinishedAt = fromNullUnix(finished)
	run.Since = fromNullUnix(since)
	run.Until = fromNullUnix(until)
	run.Truncated = truncated != 0
	return run, nil
}

func (s *Store) GetSyncRun(ctx context.Context, id string) (protocol.SyncRun, error) {
	run, err := scanSyncRun(s.db.QueryRowContext(ctx, syncRunSelect+` WHERE s.id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return protocol.SyncRun{}, ErrNotFound
	}
	if err != nil {
		return protocol.SyncRun{}, fmt.Errorf("get sync run: %w", err)
	}
	return run, nil
}

func (s *Store) ListRecentSyncRuns(ctx context.Context, repoID int64, limit int) ([]protocol.SyncRun, error) {
	rows, err := s.db.QueryContext(ctx, syncRunSelect+`
		WHERE (? = 0 OR s.repo_id = ?) ORDER BY s.started_at DESC LIMIT ?`, repoID, repoID, limit)
	if err != nil {
		return nil, fmt.Errorf("list sync runs: %w", err)
	}
	defer rows.Close()
	out := make([]protocol.SyncRun, 0)
	for rows.Next() {
		run, err := scanSyncRun(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, run)
	}
	return out, rows.Err()
}

const branchSelect = `SELECT id, repo_id, name, head_sha, first_seen_at, last_incremental_at, disappeared_at FROM branches`

func scanBranch(sc scanner) (protocol.Branch, error) {
	var b protocol.Branch
	var firstSeen int64
	var inc, disappeared sql.NullInt64
	if err := sc.Scan(&b.ID, &b.RepoID, &b.Name, &b.HeadSHA, &firstSeen, &inc, &disappeared); err != nil {
		return protocol.Branch{}, err
	}
	b.FirstSeenAt = fromUnix(firstSeen)
	b.LastIncrementalAt = fromNullUnix(inc)
	b.DisappearedAt = fromNullUnix(disappeared)
	return b, nil
}

func (s *Store) ListBranches(ctx context.Context, repoID int64) ([]protocol.Branch, error) {
	rows, err := s.db.QueryContext(ctx, branchSelect+` WHERE repo_id = ? ORDER BY name`, repoID)
	if err != nil {
		return nil, fmt.Errorf("list branches: %w", err)
	}
	defer rows.Close()
	out := make([]protocol.Branch, 0)
	for rows.Next() {
		b, err := scanBranch(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, b)
	}
	return out, rows.Err()
}

func (s *Store) UpsertBranch(ctx context.Context, repoID int64, name, headSHA string, now time.Time) (protocol.Branch, error) {
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO branches (repo_id, name, head_sha, first_seen_at)
		 VALUES (?, ?, ?, ?)
		 ON CONFLICT(repo_id, name) DO UPDATE SET
		    head_sha = excluded.head_sha,
		    disappeared_at = NULL`,
		repoID, name, headSHA, unix(now))
	if err != nil {
		return protocol.Branch{}, fmt.Errorf("upsert branch: %w", err)
	}
	b, err := scanBranch(s.db.QueryRowContext(ctx, branchSelect+` WHERE repo_id = ? AND name = ?`, repoID, name))
	if errors.Is(err, sql.ErrNoRows) {
		return protocol.Branch{}, ErrNotFound
	}
	if err != nil {
		return protocol.Branch{}, fmt.Errorf("get branch: %w", err)
	}
	return b, nil
}

func (s *Store) SetBranchDisappeared(ctx context.Context, branchID int64, now time.Time) error {
	_, err := s.db.ExecContext(ctx,
		`UPDATE branches SET disappeared_at = ? WHERE id = ? AND disappeared_at IS NULL`, unix(now), branchID)
	return err
}

func (s *Store) SetBranchIncrementalAt(ctx context.Context, branchID int64, at time.Time) error {
	_, err := s.db.ExecContext(ctx,
		`UPDATE branches SET last_incremental_at = ? WHERE id = ?`, unix(at), branchID)
	return err
}

// UpsertCommit stores commit metadata and links it to a branch. It reports
// whether this commit was newly inserted for the repository.
func (s *Store) UpsertCommit(ctx context.Context, repoID, branchID int64, c protocol.Commit) (bool, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer func() { _ = tx.Rollback() }()
	fetched := c.FetchedAt
	if fetched.IsZero() {
		fetched = time.Now().UTC()
	}
	res, err := tx.ExecContext(ctx,
		`INSERT INTO commits
		    (repo_id, sha, author_name, author_email, committer_name, committer_email,
		     committed_at, summary, message, html_url, fetched_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		 ON CONFLICT(repo_id, sha) DO NOTHING`,
		repoID, c.SHA, c.AuthorName, c.AuthorEmail, c.CommitterName, c.CommitterEmail,
		unix(c.CommittedAt), c.Summary, c.Message, c.HTMLURL, unix(fetched))
	if err != nil {
		return false, fmt.Errorf("insert commit: %w", err)
	}
	n, _ := res.RowsAffected()
	inserted := n > 0
	var commitID int64
	if err := tx.QueryRowContext(ctx,
		`SELECT id FROM commits WHERE repo_id = ? AND sha = ?`, repoID, c.SHA).Scan(&commitID); err != nil {
		return false, fmt.Errorf("find commit: %w", err)
	}
	if _, err := tx.ExecContext(ctx,
		`INSERT OR IGNORE INTO commit_branches (commit_id, branch_id) VALUES (?, ?)`,
		commitID, branchID); err != nil {
		return false, fmt.Errorf("link commit branch: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return false, err
	}
	return inserted, nil
}

type CommitFilter struct {
	RepoID int64
	Branch string
	Since  *time.Time
	Until  *time.Time
	Author string
	Query  string
	Cursor string
	Limit  int
}

func encodeCommitCursor(t time.Time, id int64) string {
	return fmt.Sprintf("%d:%d", t.UTC().Unix(), id)
}

func decodeCommitCursor(cursor string) (time.Time, int64, error) {
	parts := strings.Split(cursor, ":")
	if len(parts) != 2 {
		return time.Time{}, 0, fmt.Errorf("invalid cursor")
	}
	sec, err := strconv.ParseInt(parts[0], 10, 64)
	if err != nil {
		return time.Time{}, 0, fmt.Errorf("invalid cursor")
	}
	id, err := strconv.ParseInt(parts[1], 10, 64)
	if err != nil {
		return time.Time{}, 0, fmt.Errorf("invalid cursor")
	}
	return time.Unix(sec, 0).UTC(), id, nil
}

func (s *Store) QueryCommits(ctx context.Context, f CommitFilter) ([]protocol.Commit, string, error) {
	if f.Limit <= 0 || f.Limit > 500 {
		f.Limit = 50
	}
	where := []string{"1=1"}
	args := []any{}
	if f.RepoID != 0 {
		where = append(where, "c.repo_id = ?")
		args = append(args, f.RepoID)
	}
	if f.Branch != "" {
		where = append(where,
			`EXISTS (SELECT 1 FROM commit_branches cb2 JOIN branches b2 ON b2.id = cb2.branch_id
			          WHERE cb2.commit_id = c.id AND b2.name = ?)`)
		args = append(args, f.Branch)
	}
	if f.Since != nil {
		where = append(where, "c.committed_at >= ?")
		args = append(args, unix(*f.Since))
	}
	if f.Until != nil {
		where = append(where, "c.committed_at <= ?")
		args = append(args, unix(*f.Until))
	}
	if f.Author != "" {
		where = append(where, "(c.author_name LIKE ? OR c.author_email LIKE ? OR c.committer_name LIKE ?)")
		like := "%" + f.Author + "%"
		args = append(args, like, like, like)
	}
	if f.Query != "" {
		where = append(where, "(c.summary LIKE ? OR c.message LIKE ? OR c.sha LIKE ?)")
		like := "%" + f.Query + "%"
		args = append(args, like, like, like)
	}
	if f.Cursor != "" {
		ct, id, err := decodeCommitCursor(f.Cursor)
		if err != nil {
			return nil, "", ErrInvalidState
		}
		where = append(where, "(c.committed_at < ? OR (c.committed_at = ? AND c.id < ?))")
		args = append(args, unix(ct), unix(ct), id)
	}
	query := `SELECT c.id, c.repo_id, r.full_name, c.sha, c.author_name, c.author_email,
		c.committer_name, c.committer_email, c.committed_at, c.summary, c.message,
		c.html_url, c.fetched_at, GROUP_CONCAT(b.name, CHAR(31))
		FROM commits c
		JOIN repos r ON r.id = c.repo_id
		LEFT JOIN commit_branches cb ON cb.commit_id = c.id
		LEFT JOIN branches b ON b.id = cb.branch_id
		WHERE ` + strings.Join(where, " AND ") + `
		GROUP BY c.id
		ORDER BY c.committed_at DESC, c.id DESC
		LIMIT ?`
	args = append(args, f.Limit)
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, "", fmt.Errorf("query commits: %w", err)
	}
	defer rows.Close()
	out := make([]protocol.Commit, 0)
	for rows.Next() {
		var c protocol.Commit
		var committed, fetched int64
		var branches sql.NullString
		if err := rows.Scan(&c.ID, &c.RepoID, &c.Repo, &c.SHA, &c.AuthorName,
			&c.AuthorEmail, &c.CommitterName, &c.CommitterEmail, &committed, &c.Summary,
			&c.Message, &c.HTMLURL, &fetched, &branches); err != nil {
			return nil, "", fmt.Errorf("scan commit: %w", err)
		}
		c.CommittedAt = fromUnix(committed)
		c.FetchedAt = fromUnix(fetched)
		if branches.Valid && branches.String != "" {
			c.Branches = strings.Split(branches.String, string(rune(31)))
		}
		out = append(out, c)
	}
	if err := rows.Err(); err != nil {
		return nil, "", err
	}
	next := ""
	if len(out) == f.Limit && len(out) > 0 {
		last := out[len(out)-1]
		next = encodeCommitCursor(last.CommittedAt, last.ID)
	}
	return out, next, nil
}

func (s *Store) DeleteOldSyncRuns(ctx context.Context, before time.Time) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM sync_runs WHERE started_at < ?`, unix(before))
	return err
}
