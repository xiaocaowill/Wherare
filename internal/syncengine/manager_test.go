package syncengine

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"wherare/internal/github"
	"wherare/internal/protocol"
	"wherare/internal/store"
)

type fakeCommit struct {
	SHA    string
	Author string
	When   time.Time
}

type fakeBranch struct {
	Name    string
	Head    string
	Commits []fakeCommit
}

type fakeGitHub struct {
	mu                sync.Mutex
	branches          map[string]*fakeBranch
	rateLimitBranches bool
	pageSize          int
	blockCommits      chan struct{}
	commitsStarted    chan struct{}
	startedOnce       sync.Once
}

func newFakeGitHub() *fakeGitHub {
	return &fakeGitHub{
		branches:       map[string]*fakeBranch{},
		pageSize:       2,
		commitsStarted: make(chan struct{}),
	}
}

func (f *fakeGitHub) addBranch(name, head string, commits ...fakeCommit) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.branches[name] = &fakeBranch{Name: name, Head: head, Commits: commits}
}

func (f *fakeGitHub) setRateLimitBranches(v bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.rateLimitBranches = v
}

func (f *fakeGitHub) setBlockCommits(ch chan struct{}) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.blockCommits = ch
}

func (f *fakeGitHub) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	const repoPrefix = "/repos/org/app"
	if !strings.HasPrefix(r.URL.Path, repoPrefix) {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("X-RateLimit-Limit", "60")
	w.Header().Set("X-RateLimit-Remaining", "59")
	w.Header().Set("X-RateLimit-Reset", strconv.FormatInt(time.Now().Add(time.Hour).Unix(), 10))

	f.mu.Lock()
	rateLimit := f.rateLimitBranches
	pageSize := f.pageSize
	if pageSize <= 0 {
		pageSize = 100
	}
	block := f.blockCommits
	branches := make(map[string]*fakeBranch, len(f.branches))
	for k, v := range f.branches {
		branches[k] = v
	}
	f.mu.Unlock()

	if r.URL.Path == repoPrefix+"/branches" {
		if rateLimit {
			w.Header().Set("X-RateLimit-Remaining", "0")
			w.Header().Set("X-RateLimit-Reset", strconv.FormatInt(time.Now().Add(time.Hour).Unix(), 10))
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"message":"API rate limit exceeded"}`))
			return
		}
		names := make([]string, 0, len(branches))
		for name := range branches {
			names = append(names, name)
		}
		sort.Strings(names)
		out := make([]map[string]any, 0, len(names))
		for _, name := range names {
			out = append(out, map[string]any{
				"name": name, "commit": map[string]any{"sha": branches[name].Head},
			})
		}
		_ = json.NewEncoder(w).Encode(out)
		return
	}
	if r.URL.Path != repoPrefix+"/commits" {
		http.NotFound(w, r)
		return
	}
	if block != nil {
		f.startedOnce.Do(func() { close(f.commitsStarted) })
		<-block
	}
	branchName := r.URL.Query().Get("sha")
	branch, ok := branches[branchName]
	if !ok {
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"message":"branch not found"}`))
		return
	}
	since, _ := time.Parse(time.RFC3339, r.URL.Query().Get("since"))
	until, _ := time.Parse(time.RFC3339, r.URL.Query().Get("until"))
	var commits []fakeCommit
	for _, c := range branch.Commits {
		if !since.IsZero() && c.When.Before(since) {
			continue
		}
		if !until.IsZero() && c.When.After(until) {
			continue
		}
		commits = append(commits, c)
	}
	sort.Slice(commits, func(i, j int) bool { return commits[i].When.After(commits[j].When) })
	page, _ := strconv.Atoi(r.URL.Query().Get("page"))
	if page <= 0 {
		page = 1
	}
	start := (page - 1) * pageSize
	if start > len(commits) {
		start = len(commits)
	}
	end := start + pageSize
	if end > len(commits) {
		end = len(commits)
	}
	if end < len(commits) {
		q := r.URL.Query()
		q.Set("page", strconv.Itoa(page+1))
		w.Header().Set("Link", fmt.Sprintf("<http://%s%s?%s>; rel=\"next\"", r.Host, r.URL.Path, q.Encode()))
	}
	out := make([]map[string]any, 0, end-start)
	for _, c := range commits[start:end] {
		out = append(out, map[string]any{
			"sha":      c.SHA,
			"html_url": "https://github.com/org/app/commit/" + c.SHA,
			"commit": map[string]any{
				"author": map[string]any{
					"name": c.Author, "email": strings.ToLower(c.Author) + "@example.com",
					"date": c.When.UTC().Format(time.RFC3339),
				},
				"committer": map[string]any{
					"name": c.Author, "email": strings.ToLower(c.Author) + "@example.com",
					"date": c.When.UTC().Format(time.RFC3339),
				},
				"message": fmt.Sprintf("commit %s\n\nbody", c.SHA),
			},
		})
	}
	_ = json.NewEncoder(w).Encode(out)
}

type syncTestEnv struct {
	store   *store.Store
	manager *Manager
	repo    protocol.Repo
	admin   protocol.User
	ctx     context.Context
	now     time.Time
}

func newSyncTestEnv(t *testing.T, fake *fakeGitHub) *syncTestEnv {
	t.Helper()
	ctx := context.Background()
	now := time.Now().UTC()
	st, err := store.Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	if err := st.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	group, err := st.CreateGroup(ctx, "Test", now)
	if err != nil {
		t.Fatal(err)
	}
	admin, err := st.CreateUser(ctx, group.ID, "admin", "", "hash", true, protocol.RoleLeader, now)
	if err != nil {
		t.Fatal(err)
	}
	repo, err := st.CreateRepo(ctx, group.ID, "org/app", "main", false, admin.ID, nil, nil, now)
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(fake)
	t.Cleanup(server.Close)
	gh, err := github.New("", server.URL, "wherare/test")
	if err != nil {
		t.Fatal(err)
	}
	mgr := NewManager(st, gh, slog.New(slog.NewTextHandler(io.Discard, nil)))
	mgr.SetMinManualInterval(0)
	t.Cleanup(mgr.Close)
	return &syncTestEnv{store: st, manager: mgr, repo: repo, admin: admin, ctx: ctx, now: now}
}

func (env *syncTestEnv) wait(t *testing.T, run protocol.SyncRun) protocol.SyncRun {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	final, err := env.manager.Wait(ctx, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	return final
}

func TestManagerSyncAllBranchesCapAndHistory(t *testing.T) {
	fake := newFakeGitHub()
	now := time.Now().UTC()
	fake.addBranch("main", "m0",
		fakeCommit{SHA: "m0", Author: "Alice", When: now.Add(-time.Hour)},
		fakeCommit{SHA: "m1", Author: "Bob", When: now.Add(-2 * time.Hour)},
		fakeCommit{SHA: "m2", Author: "Alice", When: now.Add(-3 * time.Hour)},
		fakeCommit{SHA: "m3", Author: "Bob", When: now.Add(-4 * time.Hour)},
		fakeCommit{SHA: "m4", Author: "Alice", When: now.Add(-5 * time.Hour)},
		fakeCommit{SHA: "old", Author: "Carol", When: now.AddDate(0, 0, -40)},
	)
	fake.addBranch("dev", "d0",
		fakeCommit{SHA: "d0", Author: "Dev", When: now.Add(-30 * time.Minute)},
		fakeCommit{SHA: "d1", Author: "Dev", When: now.Add(-40 * time.Minute)},
		fakeCommit{SHA: "m0", Author: "Alice", When: now.Add(-time.Hour)},
	)
	env := newSyncTestEnv(t, fake)
	if err := env.store.SaveSettings(env.ctx, map[string]string{
		store.SettingMaxCommits: "3",
	}, nil, now); err != nil {
		t.Fatal(err)
	}
	userID := env.admin.ID
	run, _, err := env.manager.Trigger(env.repo.ID, ModeIncremental, nil, nil, "", "test", &userID, false)
	if err != nil {
		t.Fatal(err)
	}
	final := env.wait(t, run)
	if final.Status != "success" || !final.Truncated ||
		final.BranchesProcessed != 2 || final.Fetched != 6 || final.Upserted != 5 {
		t.Fatalf("initial run = %+v", final)
	}
	commits, _, err := env.store.QueryCommits(env.ctx, store.CommitFilter{RepoID: env.repo.ID, Limit: 100})
	if err != nil {
		t.Fatal(err)
	}
	if len(commits) != 5 {
		t.Fatalf("commit count after cap = %d", len(commits))
	}
	for _, c := range commits {
		if c.SHA == "old" || c.SHA == "m3" || c.SHA == "m4" {
			t.Fatalf("commit %s should not have been fetched by the capped initial sync", c.SHA)
		}
	}

	// A new branch gets its own first-sync window; unchanged heads are skipped.
	fake.addBranch("hotfix", "h0", fakeCommit{SHA: "h0", Author: "Hot", When: now.Add(-10 * time.Minute)})
	run2, _, err := env.manager.Trigger(env.repo.ID, ModeIncremental, nil, nil, "", "test", &userID, false)
	if err != nil {
		t.Fatal(err)
	}
	final2 := env.wait(t, run2)
	if final2.Status != "success" || final2.Truncated ||
		final2.BranchesSkipped != 2 || final2.BranchesProcessed != 1 ||
		final2.Fetched != 1 || final2.Upserted != 1 {
		t.Fatalf("second incremental run = %+v", final2)
	}
	beforeHistory, err := env.store.ListBranches(env.ctx, env.repo.ID)
	if err != nil {
		t.Fatal(err)
	}
	since := now.AddDate(0, 0, -60)
	until := now.AddDate(0, 0, -31)
	history, _, err := env.manager.Trigger(env.repo.ID, ModeHistory, &since, &until, "", "test", &userID, false)
	if err != nil {
		t.Fatal(err)
	}
	finalHistory := env.wait(t, history)
	if finalHistory.Status != "success" || finalHistory.Truncated ||
		finalHistory.Fetched != 1 || finalHistory.Upserted != 1 {
		t.Fatalf("history run = %+v", finalHistory)
	}
	commits, _, err = env.store.QueryCommits(env.ctx, store.CommitFilter{RepoID: env.repo.ID, Limit: 100})
	if err != nil {
		t.Fatal(err)
	}
	if len(commits) != 7 {
		t.Fatalf("commit count after history = %d", len(commits))
	}
	foundOld := false
	for _, c := range commits {
		if c.SHA == "old" {
			foundOld = true
		}
	}
	if !foundOld {
		t.Fatal("history backfill did not fetch the old commit")
	}
	afterHistory, err := env.store.ListBranches(env.ctx, env.repo.ID)
	if err != nil {
		t.Fatal(err)
	}
	beforeByID := map[int64]protocol.Branch{}
	for _, b := range beforeHistory {
		beforeByID[b.ID] = b
	}
	for _, b := range afterHistory {
		before := beforeByID[b.ID]
		if !equalTimePtr(before.LastIncrementalAt, b.LastIncrementalAt) {
			t.Fatalf("history backfill changed incremental watermark for %s", b.Name)
		}
	}
}

func equalTimePtr(a, b *time.Time) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return a.Equal(*b)
}

func TestManagerCoalescesConcurrentIncrementalTriggers(t *testing.T) {
	fake := newFakeGitHub()
	fake.addBranch("main", "m0", fakeCommit{SHA: "m0", Author: "Alice", When: time.Now().UTC().Add(-time.Hour)})
	block := make(chan struct{})
	var releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { close(block) }) }
	defer release()
	fake.setBlockCommits(block)
	env := newSyncTestEnv(t, fake)
	run1, coalesced1, err := env.manager.Trigger(env.repo.ID, ModeIncremental, nil, nil, "", "test", nil, false)
	if err != nil {
		t.Fatal(err)
	}
	if coalesced1 {
		t.Fatal("first trigger should not be coalesced")
	}
	select {
	case <-fake.commitsStarted:
	case <-time.After(5 * time.Second):
		t.Fatal("sync worker did not reach the commits endpoint")
	}
	run2, coalesced2, err := env.manager.Trigger(env.repo.ID, ModeIncremental, nil, nil, "", "test", nil, false)
	if err != nil {
		t.Fatal(err)
	}
	if !coalesced2 || run2.ID != run1.ID {
		t.Fatalf("second trigger was not coalesced: %+v", run2)
	}
	release()
	final := env.wait(t, run1)
	if final.Status != "success" {
		t.Fatalf("run failed: %+v", final)
	}
}

func TestManagerRateLimitRecordsFailureAndRetry(t *testing.T) {
	fake := newFakeGitHub()
	fake.addBranch("main", "m0", fakeCommit{SHA: "m0", Author: "Alice", When: time.Now().UTC().Add(-time.Hour)})
	fake.setRateLimitBranches(true)
	env := newSyncTestEnv(t, fake)
	run, _, err := env.manager.Trigger(env.repo.ID, ModeIncremental, nil, nil, "", "test", nil, false)
	if err != nil {
		t.Fatal(err)
	}
	final := env.wait(t, run)
	if final.Status != "failed" || !strings.Contains(final.ErrorMessage, "rate limit") {
		t.Fatalf("rate limited run = %+v", final)
	}
	state, err := env.store.GetRepoState(env.ctx, env.repo.ID)
	if err != nil {
		t.Fatal(err)
	}
	if state.ConsecutiveFailures != 1 || state.NextRetryAt == nil ||
		!state.NextRetryAt.After(time.Now().UTC()) || state.LastError == "" {
		t.Fatalf("rate limit state = %+v", state)
	}
	if state.APIRemaining == nil || *state.APIRemaining != 0 {
		t.Fatalf("API rate limit state = %+v", state)
	}
}

func TestSchedulerTriggersDueRepository(t *testing.T) {
	fake := newFakeGitHub()
	fake.addBranch("main", "m0", fakeCommit{SHA: "m0", Author: "Alice", When: time.Now().UTC().Add(-time.Hour)})
	env := newSyncTestEnv(t, fake)
	env.manager.scheduleOnce(env.ctx)
	var run protocol.SyncRun
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		runs, err := env.store.ListRecentSyncRuns(env.ctx, env.repo.ID, 1)
		if err != nil {
			t.Fatal(err)
		}
		if len(runs) > 0 {
			run = runs[0]
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if run.ID == "" {
		t.Fatal("scheduler did not trigger a due repository")
	}
	final := env.wait(t, run)
	if final.Status != "success" || final.Trigger != "schedule" {
		t.Fatalf("scheduled run = %+v", final)
	}
	// Wait until the worker leaves the running map, then verify the interval
	// prevents an immediate second scheduled run.
	for i := 0; i < 100 && env.manager.IsRunning(env.repo.ID); i++ {
		time.Sleep(10 * time.Millisecond)
	}
	env.manager.scheduleOnce(env.ctx)
	time.Sleep(100 * time.Millisecond)
	runs, err := env.store.ListRecentSyncRuns(env.ctx, env.repo.ID, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(runs) != 1 {
		t.Fatalf("scheduler ran %d times inside the interval", len(runs))
	}
}
