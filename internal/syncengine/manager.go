package syncengine

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sort"
	"strings"
	"sync"
	"time"

	"wherare/internal/auth"
	"wherare/internal/github"
	"wherare/internal/protocol"
	"wherare/internal/store"
)

const (
	ModeIncremental = "incremental"
	ModeHistory     = "history"

	minManualInterval = 5 * time.Second
)

var (
	ErrSyncConflict    = errors.New("another sync is already running for this repository")
	ErrSyncRateLimited = errors.New("sync was triggered too recently")
	ErrClosed          = errors.New("sync manager is shut down")
)

type TriggerRateLimitError struct {
	RetryAfter time.Duration
}

func (e *TriggerRateLimitError) Error() string {
	return fmt.Sprintf("同步触发过于频繁，请在 %s 后重试", e.RetryAfter.Round(time.Second))
}

type runningSync struct {
	runID string
	mode  string
}

type Manager struct {
	store *store.Store
	gh    *github.Client
	log   *slog.Logger

	ctx         context.Context
	cancel      context.CancelFunc
	wg          sync.WaitGroup
	schedulerWG sync.WaitGroup

	mu               sync.Mutex
	running          map[int64]runningSync
	lastManual       map[int64]time.Time
	closed           bool
	schedulerStarted bool

	minManualInterval time.Duration
	now               func() time.Time
}

func NewManager(st *store.Store, gh *github.Client, log *slog.Logger) *Manager {
	if log == nil {
		log = slog.Default()
	}
	ctx, cancel := context.WithCancel(context.Background())
	return &Manager{
		store:             st,
		gh:                gh,
		log:               log,
		ctx:               ctx,
		cancel:            cancel,
		running:           map[int64]runningSync{},
		lastManual:        map[int64]time.Time{},
		minManualInterval: minManualInterval,
		now:               func() time.Time { return time.Now().UTC() },
	}
}

func (m *Manager) SetMinManualInterval(d time.Duration) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.minManualInterval = d
}

func (m *Manager) IsRunning(repoID int64) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	_, ok := m.running[repoID]
	return ok
}

// Trigger validates the request, coalesces concurrent incremental syncs for
// the same repository, records the run, and launches the worker.
func (m *Manager) Trigger(repoID int64, mode string, since, until *time.Time, branch, trigger string, triggeredBy *int64, manual bool) (protocol.SyncRun, bool, error) {
	if mode == "" {
		mode = ModeIncremental
	}
	if mode != ModeIncremental && mode != ModeHistory {
		return protocol.SyncRun{}, false, fmt.Errorf("unsupported sync mode %q", mode)
	}
	now := m.now()
	if mode == ModeHistory {
		if since == nil {
			return protocol.SyncRun{}, false, errors.New("history sync requires --since")
		}
		if until == nil {
			until = &now
		}
		if since.After(*until) {
			return protocol.SyncRun{}, false, errors.New("--since must not be after --until")
		}
	}
	repo, err := m.store.GetRepo(m.ctx, repoID)
	if err != nil {
		return protocol.SyncRun{}, false, err
	}

	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return protocol.SyncRun{}, false, ErrClosed
	}
	if current, ok := m.running[repoID]; ok {
		m.mu.Unlock()
		if current.mode != mode || mode == ModeHistory {
			return protocol.SyncRun{}, false, ErrSyncConflict
		}
		run, err := m.store.GetSyncRun(m.ctx, current.runID)
		return run, true, err
	}
	if manual && m.minManualInterval > 0 {
		if last, ok := m.lastManual[repoID]; ok && now.Sub(last) < m.minManualInterval {
			retry := m.minManualInterval - now.Sub(last)
			m.mu.Unlock()
			return protocol.SyncRun{}, false, &TriggerRateLimitError{RetryAfter: retry}
		}
	}
	runID, err := auth.RandomID("run_")
	if err != nil {
		m.mu.Unlock()
		return protocol.SyncRun{}, false, err
	}
	run := protocol.SyncRun{
		ID:           runID,
		RepoID:       repoID,
		Repo:         repo.FullName,
		Mode:         mode,
		Trigger:      trigger,
		Status:       "running",
		StartedAt:    now,
		Since:        since,
		Until:        until,
		BranchFilter: branch,
	}
	if err := m.store.CreateSyncRun(m.ctx, run, triggeredBy); err != nil {
		m.mu.Unlock()
		return protocol.SyncRun{}, false, err
	}
	if manual {
		m.lastManual[repoID] = now
	}
	m.running[repoID] = runningSync{runID: runID, mode: mode}
	m.wg.Add(1)
	m.mu.Unlock()

	go func() {
		defer m.wg.Done()
		defer func() {
			if rec := recover(); rec != nil {
				m.log.Error("sync worker panicked", "repo", repoID, "run", runID, "panic", rec)
				m.failRun(runID, repoID, fmt.Errorf("internal panic: %v", rec), now)
			}
			m.mu.Lock()
			delete(m.running, repoID)
			m.mu.Unlock()
		}()
		stored, err := m.store.GetSyncRun(m.ctx, runID)
		if err != nil {
			m.log.Error("load sync run", "run", runID, "error", err)
			return
		}
		rate, runErr := m.execute(m.ctx, &stored, repo)
		m.finalize(&stored, repo.ID, rate, runErr)
	}()
	return run, false, nil
}

func (m *Manager) Wait(ctx context.Context, runID string) (protocol.SyncRun, error) {
	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()
	for {
		run, err := m.store.GetSyncRun(ctx, runID)
		if err != nil {
			return protocol.SyncRun{}, err
		}
		if run.Status != "running" && run.Status != "queued" {
			return run, nil
		}
		select {
		case <-ctx.Done():
			return run, ctx.Err()
		case <-ticker.C:
		}
	}
}

func (m *Manager) failRun(runID string, repoID int64, err error, started time.Time) {
	now := m.now()
	run, getErr := m.store.GetSyncRun(context.Background(), runID)
	if getErr != nil {
		run = protocol.SyncRun{ID: runID, RepoID: repoID, StartedAt: started, Mode: ModeIncremental}
	}
	run.Status = "failed"
	run.ErrorMessage = err.Error()
	run.FinishedAt = &now
	_ = m.store.FinishSyncRun(context.Background(), run)
	state, _ := m.store.GetRepoState(context.Background(), repoID)
	state.LastAttemptAt = &started
	state.LastError = err.Error()
	state.ConsecutiveFailures++
	next := now.Add(backoff(state.ConsecutiveFailures))
	state.NextRetryAt = &next
	_ = m.store.SaveRepoState(context.Background(), repoID, state)
}

func (m *Manager) execute(ctx context.Context, run *protocol.SyncRun, repo protocol.Repo) (github.RateInfo, error) {
	settings, err := m.store.GetSettings(ctx)
	if err != nil {
		return github.RateInfo{}, err
	}
	windowDays := settings.WindowDays
	if repo.WindowDays != nil {
		windowDays = *repo.WindowDays
	}
	maxCommits := settings.MaxCommits
	if repo.MaxCommits != nil {
		maxCommits = *repo.MaxCommits
	}
	if windowDays <= 0 {
		windowDays = 30
	}
	if maxCommits <= 0 {
		maxCommits = 256
	}

	oldBranches, err := m.store.ListBranches(ctx, repo.ID)
	if err != nil {
		return github.RateInfo{}, err
	}
	oldByName := make(map[string]protocol.Branch, len(oldBranches))
	for _, b := range oldBranches {
		oldByName[b.Name] = b
	}

	remoteBranches, rate, err := m.listAllBranches(ctx, repo.FullName, run)
	if err != nil {
		return rate, err
	}
	active := make(map[string]github.BranchInfo, len(remoteBranches))
	for _, b := range remoteBranches {
		active[b.Name] = b
	}
	// Refresh branch heads and mark branches that disappeared remotely. Cached
	// commits are intentionally kept.
	for _, remote := range remoteBranches {
		if _, err := m.store.UpsertBranch(ctx, repo.ID, remote.Name, remote.SHA, m.now()); err != nil {
			return rate, err
		}
	}
	for _, old := range oldBranches {
		if _, ok := active[old.Name]; !ok {
			if err := m.store.SetBranchDisappeared(ctx, old.ID, m.now()); err != nil {
				return rate, err
			}
		}
	}
	branchRows, err := m.store.ListBranches(ctx, repo.ID)
	if err != nil {
		return rate, err
	}
	rowByName := make(map[string]protocol.Branch, len(branchRows))
	for _, b := range branchRows {
		rowByName[b.Name] = b
	}

	selected := remoteBranches
	if run.BranchFilter != "" {
		if _, ok := active[run.BranchFilter]; !ok {
			return rate, fmt.Errorf("branch %q does not exist on remote", run.BranchFilter)
		}
		selected = []github.BranchInfo{active[run.BranchFilter]}
	}
	sort.Slice(selected, func(i, j int) bool { return selected[i].Name < selected[j].Name })

	var branchErrors []string
	for _, remote := range selected {
		if ctx.Err() != nil {
			return rate, ctx.Err()
		}
		old, existed := oldByName[remote.Name]
		branchRow, ok := rowByName[remote.Name]
		if !ok {
			branchErrors = append(branchErrors, fmt.Sprintf("%s: branch row missing", remote.Name))
			continue
		}
		if run.Mode == ModeIncremental && existed && old.LastIncrementalAt != nil &&
			old.DisappearedAt == nil && old.HeadSHA == remote.SHA {
			run.BranchesSkipped++
			continue
		}
		var since time.Time
		until := run.StartedAt
		if run.Mode == ModeHistory {
			since = *run.Since
			if run.Until != nil {
				until = *run.Until
			}
		} else if existed && old.LastIncrementalAt != nil {
			overlap := time.Duration(settings.OverlapSeconds) * time.Second
			since = old.LastIncrementalAt.Add(-overlap)
		} else {
			since = run.StartedAt.AddDate(0, 0, -windowDays)
		}
		if !since.Before(until) && !since.Equal(until) {
			since = until
		}
		branchRate, fetched, inserted, pages, truncated, err := m.syncBranch(
			ctx, run, repo, remote, branchRow.ID, since, until, maxCommits,
		)
		if branchRate.Limit > 0 || branchRate.Remaining > 0 || !branchRate.ResetAt.IsZero() {
			rate = branchRate
		}
		run.Fetched += fetched
		run.Upserted += inserted
		run.Pages += pages
		if truncated {
			run.Truncated = true
		}
		if err != nil {
			if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
				return rate, err
			}
			var httpErr *github.HTTPError
			if errors.As(err, &httpErr) && httpErr.StatusCode == 404 {
				_ = m.store.SetBranchDisappeared(ctx, old.ID, m.now())
				continue
			}
			var rateErr *github.RateLimitError
			if errors.As(err, &rateErr) {
				run.ErrorMessage = err.Error()
				_ = m.store.UpdateSyncRunProgress(ctx, *run)
				return rate, err
			}
			branchErrors = append(branchErrors, fmt.Sprintf("%s: %v", remote.Name, err))
			_ = m.store.UpdateSyncRunProgress(ctx, *run)
			continue
		}
		if run.Mode == ModeIncremental {
			if err := m.store.SetBranchIncrementalAt(ctx, branchRow.ID, run.StartedAt); err != nil {
				branchErrors = append(branchErrors, fmt.Sprintf("%s: %v", remote.Name, err))
				continue
			}
		}
		run.BranchesProcessed++
		run.Checkpoint = "last_completed_branch=" + remote.Name
		if err := m.store.UpdateSyncRunProgress(ctx, *run); err != nil {
			return rate, err
		}
	}
	if len(branchErrors) > 0 {
		return rate, fmt.Errorf("%d 个分支同步失败: %s", len(branchErrors), strings.Join(branchErrors, "; "))
	}
	return rate, nil
}

func (m *Manager) listAllBranches(ctx context.Context, fullName string, run *protocol.SyncRun) ([]github.BranchInfo, github.RateInfo, error) {
	var all []github.BranchInfo
	var rate github.RateInfo
	pageURL := ""
	for {
		page, next, r, err := m.gh.ListBranches(ctx, fullName, pageURL)
		run.Pages++
		if r.Limit > 0 || r.Remaining > 0 || !r.ResetAt.IsZero() {
			rate = r
		}
		if err != nil {
			return nil, rate, err
		}
		all = append(all, page...)
		if next == "" {
			break
		}
		pageURL = next
	}
	return all, rate, nil
}

func (m *Manager) syncBranch(ctx context.Context, run *protocol.SyncRun, repo protocol.Repo, branch github.BranchInfo, branchID int64, since, until time.Time, maxCommits int) (rate github.RateInfo, fetched, inserted, pages int, truncated bool, err error) {
	pageURL := ""
	processed := 0
	for {
		page, next, r, err := m.gh.ListCommits(ctx, repo.FullName, branch.Name, &since, &until, pageURL)
		pages++
		if r.Limit > 0 || r.Remaining > 0 || !r.ResetAt.IsZero() {
			rate = r
		}
		if err != nil {
			return rate, fetched, inserted, pages, truncated, err
		}
		remaining := maxCommits - processed
		if remaining <= 0 {
			if next != "" || len(page) > 0 {
				truncated = true
			}
			break
		}
		count := len(page)
		if count > remaining {
			count = remaining
			truncated = true
		}
		if count < len(page) {
			truncated = true
		}
		for _, c := range page[:count] {
			commit := protocol.Commit{
				SHA:            c.SHA,
				AuthorName:     c.AuthorName,
				AuthorEmail:    c.AuthorEmail,
				CommitterName:  c.CommitterName,
				CommitterEmail: c.CommitterEmail,
				CommittedAt:    c.CommittedAt,
				Summary:        c.Summary,
				Message:        c.Message,
				HTMLURL:        c.HTMLURL,
				FetchedAt:      m.now(),
			}
			newCommit, err := m.store.UpsertCommit(ctx, repo.ID, branchID, commit)
			if err != nil {
				return rate, fetched, inserted, pages, truncated, err
			}
			fetched++
			if newCommit {
				inserted++
			}
			processed++
		}
		if next == "" {
			break
		}
		if processed >= maxCommits {
			truncated = true
			break
		}
		if len(page) == 0 {
			break
		}
		pageURL = next
	}
	return rate, fetched, inserted, pages, truncated, nil
}

func backoff(failures int) time.Duration {
	switch {
	case failures <= 1:
		return time.Minute
	case failures == 2:
		return 5 * time.Minute
	case failures == 3:
		return 15 * time.Minute
	default:
		return time.Hour
	}
}

func (m *Manager) finalize(run *protocol.SyncRun, repoID int64, rate github.RateInfo, runErr error) {
	ctx := context.Background()
	now := m.now()
	run.FinishedAt = &now
	state, _ := m.store.GetRepoState(ctx, repoID)
	state.LastAttemptAt = &run.StartedAt
	if runErr == nil {
		run.Status = "success"
		run.ErrorMessage = ""
		state.LastSuccessAt = &now
		state.LastError = ""
		state.ConsecutiveFailures = 0
		state.NextRetryAt = nil
	} else {
		run.Status = "failed"
		run.ErrorMessage = runErr.Error()
		state.LastError = runErr.Error()
		state.ConsecutiveFailures++
		delay := backoff(state.ConsecutiveFailures)
		var rateErr *github.RateLimitError
		if errors.As(runErr, &rateErr) {
			if !rateErr.ResetAt.IsZero() {
				delay = time.Until(rateErr.ResetAt)
			} else if rateErr.RetryAfter > 0 {
				delay = rateErr.RetryAfter
			}
		}
		if delay < time.Second {
			delay = time.Second
		}
		next := now.Add(delay)
		state.NextRetryAt = &next
	}
	if rate.Limit > 0 {
		remaining := rate.Remaining
		state.APIRemaining = &remaining
		if !rate.ResetAt.IsZero() {
			reset := rate.ResetAt
			state.APIResetAt = &reset
		}
	}
	if err := m.store.SaveRepoState(ctx, repoID, state); err != nil {
		m.log.Error("save repo sync state", "repo", repoID, "error", err)
	}
	if err := m.store.FinishSyncRun(ctx, *run); err != nil {
		m.log.Error("finish sync run", "run", run.ID, "error", err)
	}
	if runErr != nil {
		m.log.Warn("sync run failed", "repo", run.Repo, "run", run.ID,
			"mode", run.Mode, "error", runErr)
	} else {
		m.log.Info("sync run completed", "repo", run.Repo, "run", run.ID,
			"mode", run.Mode, "commits", run.Fetched, "inserted", run.Upserted,
			"truncated", run.Truncated)
	}
}

// Close stops accepting work and waits for in-flight sync workers to finish.
func (m *Manager) Close() {
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return
	}
	m.closed = true
	m.mu.Unlock()
	m.cancel()
	m.wg.Wait()
	m.schedulerWG.Wait()
}

// StartScheduler triggers due incremental syncs. It runs until Close cancels
// the manager context.
func (m *Manager) StartScheduler() {
	m.mu.Lock()
	if m.schedulerStarted || m.closed {
		m.mu.Unlock()
		return
	}
	m.schedulerStarted = true
	m.schedulerWG.Add(1)
	m.mu.Unlock()
	go func() {
		defer m.schedulerWG.Done()
		m.runScheduler()
	}()
}

func (m *Manager) runScheduler() {
	ticker := time.NewTicker(30 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-m.ctx.Done():
			return
		case <-ticker.C:
			m.scheduleOnce(m.ctx)
		}
	}
}

func (m *Manager) scheduleOnce(ctx context.Context) {
	settings, err := m.store.GetSettings(ctx)
	if err != nil {
		m.log.Warn("scheduler: read settings", "error", err)
		return
	}
	interval := time.Duration(settings.IntervalMinutes) * time.Minute
	if interval < time.Minute {
		interval = time.Minute
	}
	group, err := m.store.GetGroup(ctx)
	if err != nil {
		return
	}
	repos, err := m.store.ListRepos(ctx, group.ID)
	if err != nil {
		m.log.Warn("scheduler: list repos", "error", err)
		return
	}
	now := m.now()
	for _, repo := range repos {
		if ctx.Err() != nil {
			return
		}
		if repo.NextRetryAt != nil && now.Before(*repo.NextRetryAt) {
			continue
		}
		if repo.LastSuccessAt != nil && now.Sub(*repo.LastSuccessAt) < interval {
			continue
		}
		if _, _, err := m.Trigger(repo.ID, ModeIncremental, nil, nil, "", "schedule", nil, false); err != nil &&
			!errors.Is(err, ErrSyncConflict) && !errors.Is(err, ErrClosed) {
			m.log.Warn("scheduler: trigger sync", "repo", repo.FullName, "error", err)
		}
	}
}
