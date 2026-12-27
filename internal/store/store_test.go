package store

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"wherare/internal/protocol"
)

func newTestStore(t *testing.T) (*Store, context.Context, time.Time) {
	t.Helper()
	st, err := Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	ctx := context.Background()
	if err := st.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	return st, ctx, time.Now().UTC()
}

func setupGroupAndAdmin(t *testing.T, st *Store, ctx context.Context, now time.Time) (protocol.Group, protocol.User) {
	t.Helper()
	group, err := st.CreateGroup(ctx, "Test Group", now)
	if err != nil {
		t.Fatal(err)
	}
	admin, err := st.CreateUser(ctx, group.ID, "admin", "Admin", "hash-admin", true, protocol.RoleLeader, now)
	if err != nil {
		t.Fatal(err)
	}
	return group, admin
}

func TestMigrateIsIdempotent(t *testing.T) {
	st, ctx, _ := newTestStore(t)
	if err := st.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	version, err := st.SchemaVersion(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if version == 0 {
		t.Fatal("no migrations recorded")
	}
}

func TestUsersSessionsAndAdminGuard(t *testing.T) {
	st, ctx, now := newTestStore(t)
	group, admin := setupGroupAndAdmin(t, st, ctx, now)
	if _, err := st.CreateUser(ctx, group.ID, "ADMIN", "Dup", "x", false, protocol.RoleLeader, now); !errors.Is(err, ErrUsernameTaken) {
		t.Fatalf("duplicate (case-insensitive) username: %v", err)
	}
	bob, err := st.CreateUser(ctx, group.ID, "bob", "", "hash-bob", false, protocol.RoleMember, now)
	if err != nil {
		t.Fatal(err)
	}
	auth, err := st.GetUserAuthByUsername(ctx, "BOB")
	if err != nil {
		t.Fatal(err)
	}
	if auth.User.ID != bob.ID || auth.Role != protocol.RoleMember || auth.User.DisplayName != "bob" {
		t.Fatalf("unexpected auth record: %+v", auth)
	}
	if err := st.SetMemberRole(ctx, bob.ID, protocol.RoleLeader); err != nil {
		t.Fatal(err)
	}
	auth, _ = st.GetUserAuthByID(ctx, bob.ID)
	if auth.Role != protocol.RoleLeader {
		t.Fatalf("role = %q", auth.Role)
	}
	if err := st.UpdatePasswordHash(ctx, bob.ID, "new-hash"); err != nil {
		t.Fatal(err)
	}
	if err := st.CreateSession(ctx, "sess_1", bob.ID, "token-hash", now, now.Add(24*time.Hour)); err != nil {
		t.Fatal(err)
	}
	sessionAuth, sessionID, _, err := st.GetUserAuthBySession(ctx, "token-hash", now.Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if sessionAuth.User.ID != bob.ID || sessionID != "sess_1" {
		t.Fatalf("unexpected session: %+v %q", sessionAuth, sessionID)
	}
	if _, _, _, err := st.GetUserAuthBySession(ctx, "token-hash", now.Add(25*time.Hour)); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expired session was accepted: %v", err)
	}
	if err := st.SetUserDisabled(ctx, bob.ID, true, now); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := st.GetUserAuthBySession(ctx, "token-hash", now.Add(time.Hour)); !errors.Is(err, ErrNotFound) {
		t.Fatalf("disabled user session was accepted: %v", err)
	}
	if err := st.SetUserDisabled(ctx, bob.ID, false, now); err != nil {
		t.Fatal(err)
	}
	if err := st.CreateSession(ctx, "sess_2", bob.ID, "token-hash-2", now, now.Add(24*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if err := st.RevokeUserSessionsExcept(ctx, bob.ID, "", now); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := st.GetUserAuthBySession(ctx, "token-hash-2", now.Add(time.Hour)); !errors.Is(err, ErrNotFound) {
		t.Fatalf("revoked session was accepted: %v", err)
	}

	// The only active administrator cannot be demoted or disabled.
	if err := st.SetUserAdmin(ctx, admin.ID, false); !errors.Is(err, ErrLastAdmin) {
		t.Fatalf("last admin demotion: %v", err)
	}
	if err := st.SetUserDisabled(ctx, admin.ID, true, now); !errors.Is(err, ErrLastAdmin) {
		t.Fatalf("last admin disable: %v", err)
	}
	if _, err := st.CreateUser(ctx, group.ID, "admin2", "", "hash", true, protocol.RoleLeader, now); err != nil {
		t.Fatal(err)
	}
	if err := st.SetUserAdmin(ctx, admin.ID, false); err != nil {
		t.Fatalf("demotion should succeed with a second admin: %v", err)
	}
	if err := st.DeleteExpiredSessions(ctx, now.Add(48*time.Hour)); err != nil {
		t.Fatal(err)
	}
}

func TestInviteConcurrencyAndAtomicConsumption(t *testing.T) {
	st, ctx, now := newTestStore(t)
	group, _ := setupGroupAndAdmin(t, st, ctx, now)
	if err := st.CreateInvite(ctx, "inv_1", group.ID, "invite-hash", nil, now.Add(time.Hour), 3, now); err != nil {
		t.Fatal(err)
	}
	const workers = 20
	var successes int32
	var invalid int32
	var wg sync.WaitGroup
	errCh := make(chan error, workers)
	for i := 0; i < workers; i++ {
		i := i
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, _, err := st.CreateUserWithInvite(ctx, fmt.Sprintf("invitee%d", i), "", "hash",
				"invite-hash", now)
			switch {
			case err == nil:
				atomic.AddInt32(&successes, 1)
			case errors.Is(err, ErrInviteInvalid):
				atomic.AddInt32(&invalid, 1)
			default:
				errCh <- err
			}
		}()
	}
	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Fatalf("unexpected invite error: %v", err)
	}
	if successes != 3 || invalid != workers-3 {
		t.Fatalf("successes=%d invalid=%d", successes, invalid)
	}
	inv, err := st.GetInviteByHash(ctx, "invite-hash")
	if err != nil {
		t.Fatal(err)
	}
	if inv.UsedCount != 3 {
		t.Fatalf("used_count = %d", inv.UsedCount)
	}
}

func TestWorkItemConcurrencyAndHistory(t *testing.T) {
	st, ctx, now := newTestStore(t)
	group, admin := setupGroupAndAdmin(t, st, ctx, now)
	item, err := st.CreateWorkItem(ctx, group.ID, protocol.KindBug, "First", "body",
		protocol.StatusBugOpen, protocol.PriorityNormal, nil, admin.ID, now)
	if err != nil {
		t.Fatal(err)
	}
	if item.Version != 1 {
		t.Fatalf("initial version = %d", item.Version)
	}
	assignee := admin.ID
	updated, err := st.UpdateWorkItemCAS(ctx, item.ID, 1, "Updated", "body2",
		protocol.StatusBugInProgress, protocol.PriorityHigh, &assignee, admin.ID, now.Add(time.Second))
	if err != nil {
		t.Fatal(err)
	}
	if updated.Version != 2 || updated.Status != protocol.StatusBugInProgress || updated.Assignee != "admin" {
		t.Fatalf("unexpected update: %+v", updated)
	}
	if _, err := st.UpdateWorkItemCAS(ctx, item.ID, 1, "Stale", "body", protocol.StatusBugOpen,
		protocol.PriorityNormal, nil, admin.ID, now); !errors.Is(err, ErrConflict) {
		t.Fatalf("stale update error = %v", err)
	}
	history, err := st.ListWorkItemHistory(ctx, item.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(history) != 2 || history[0].Version != 2 || history[1].Version != 1 {
		t.Fatalf("unexpected history: %+v", history)
	}

	const workers = 10
	var wg sync.WaitGroup
	var successes int32
	var conflicts int32
	errCh := make(chan error, workers)
	for i := 0; i < workers; i++ {
		i := i
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := st.UpdateWorkItemCAS(ctx, item.ID, 2, fmt.Sprintf("concurrent-%d", i), "body",
				protocol.StatusBugInProgress, protocol.PriorityHigh, nil, admin.ID, now)
			switch {
			case err == nil:
				atomic.AddInt32(&successes, 1)
			case errors.Is(err, ErrConflict):
				atomic.AddInt32(&conflicts, 1)
			default:
				errCh <- err
			}
		}()
	}
	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Fatalf("unexpected CAS error: %v", err)
	}
	if successes != 1 || conflicts != workers-1 {
		t.Fatalf("successes=%d conflicts=%d", successes, conflicts)
	}
	latest, err := st.GetWorkItem(ctx, item.ID)
	if err != nil {
		t.Fatal(err)
	}
	if latest.Version != 3 {
		t.Fatalf("version after concurrency = %d", latest.Version)
	}
}

func TestWorkItemListFiltersAndCursor(t *testing.T) {
	st, ctx, now := newTestStore(t)
	group, admin := setupGroupAndAdmin(t, st, ctx, now)
	items := []protocol.WorkItem{}
	for i := 0; i < 5; i++ {
		it, err := st.CreateWorkItem(ctx, group.ID, protocol.KindMemo, fmt.Sprintf("memo-%d", i), "",
			protocol.StatusMemoActive, protocol.PriorityNormal, nil, admin.ID, now.Add(time.Duration(i)*time.Second))
		if err != nil {
			t.Fatal(err)
		}
		items = append(items, it)
	}
	assignee := admin.ID
	if _, err := st.UpdateWorkItemCAS(ctx, items[0].ID, 1, "memo-0", "",
		protocol.StatusMemoArchived, protocol.PriorityHigh, &assignee, admin.ID, now); err != nil {
		t.Fatal(err)
	}
	mine, _, err := st.ListWorkItems(ctx, WorkItemFilter{GroupID: group.ID, AssigneeID: &assignee, Limit: 50})
	if err != nil {
		t.Fatal(err)
	}
	if len(mine) != 1 || mine[0].ID != items[0].ID || mine[0].Status != protocol.StatusMemoArchived {
		t.Fatalf("unexpected assignee filter result: %+v", mine)
	}
	page1, cursor, err := st.ListWorkItems(ctx, WorkItemFilter{GroupID: group.ID, Kind: protocol.KindMemo, Limit: 2})
	if err != nil {
		t.Fatal(err)
	}
	if len(page1) != 2 || cursor == "" {
		t.Fatalf("unexpected page1: %+v cursor=%q", page1, cursor)
	}
	all := append([]protocol.WorkItem{}, page1...)
	for cursor != "" {
		page, next, err := st.ListWorkItems(ctx, WorkItemFilter{
			GroupID: group.ID, Kind: protocol.KindMemo, Limit: 2, Cursor: parseCursor(t, cursor),
		})
		if err != nil {
			t.Fatal(err)
		}
		all = append(all, page...)
		cursor = next
	}
	if len(all) != 5 {
		t.Fatalf("cursor pagination returned %d items, want 5", len(all))
	}
}

func parseCursor(t *testing.T, raw string) int64 {
	t.Helper()
	var id int64
	if _, err := fmt.Sscanf(raw, "%d", &id); err != nil {
		t.Fatal(err)
	}
	return id
}

func TestReposCommitsAndSettings(t *testing.T) {
	st, ctx, now := newTestStore(t)
	group, admin := setupGroupAndAdmin(t, st, ctx, now)
	window := 30
	maxCommits := 256
	repo, err := st.CreateRepo(ctx, group.ID, "org/app", "main", false, admin.ID, &window, &maxCommits, now)
	if err != nil {
		t.Fatal(err)
	}
	branchMain, err := st.UpsertBranch(ctx, repo.ID, "main", "sha-main", now)
	if err != nil {
		t.Fatal(err)
	}
	branchComma, err := st.UpsertBranch(ctx, repo.ID, "release,1", "sha-release", now)
	if err != nil {
		t.Fatal(err)
	}
	commit := protocol.Commit{
		SHA: "sha-1", AuthorName: "Alice", AuthorEmail: "alice@example.com",
		CommitterName: "Alice", CommitterEmail: "alice@example.com",
		CommittedAt: now, Summary: "first", Message: "first\n\nbody",
		HTMLURL: "https://example.test/commit/sha-1",
	}
	if _, err := st.UpsertCommit(ctx, repo.ID, branchMain.ID, commit); err != nil {
		t.Fatal(err)
	}
	if inserted, err := st.UpsertCommit(ctx, repo.ID, branchComma.ID, commit); err != nil || inserted {
		t.Fatalf("duplicate upsert inserted=%v err=%v", inserted, err)
	}
	commits, next, err := st.QueryCommits(ctx, CommitFilter{RepoID: repo.ID, Branch: "release,1", Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	if len(commits) != 1 || next != "" {
		t.Fatalf("branch filter result: %+v next=%q", commits, next)
	}
	if len(commits[0].Branches) != 2 {
		t.Fatalf("branches = %v", commits[0].Branches)
	}
	if _, err := st.UpsertBranch(ctx, repo.ID, "main", "sha-main-2", now); err != nil {
		t.Fatal(err)
	}
	if err := st.SetBranchDisappeared(ctx, branchComma.ID, now); err != nil {
		t.Fatal(err)
	}
	branches, err := st.ListBranches(ctx, repo.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(branches) != 2 {
		t.Fatalf("branches = %+v", branches)
	}
	if err := st.UpdateRepoConfig(ctx, repo.ID, nil, nil); err != nil {
		t.Fatal(err)
	}
	zero := 0
	if err := st.UpdateRepoConfig(ctx, repo.ID, &zero, &zero); err != nil {
		t.Fatal(err)
	}
	updated, err := st.GetRepo(ctx, repo.ID)
	if err != nil {
		t.Fatal(err)
	}
	if updated.WindowDays != nil || updated.MaxCommits != nil {
		t.Fatalf("overrides were not cleared: %+v", updated)
	}
	if err := st.SaveSettings(ctx, map[string]string{
		SettingWindowDays: "7", SettingMaxCommits: "64",
		SettingIntervalMinutes: "5", SettingOverlapSeconds: "120",
	}, &admin.ID, now); err != nil {
		t.Fatal(err)
	}
	settings, err := st.GetSettings(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if settings.WindowDays != 7 || settings.MaxCommits != 64 ||
		settings.IntervalMinutes != 5 || settings.OverlapSeconds != 120 {
		t.Fatalf("settings = %+v", settings)
	}
}

func TestAuditCursorAndActor(t *testing.T) {
	st, ctx, now := newTestStore(t)
	group, admin := setupGroupAndAdmin(t, st, ctx, now)
	_ = group
	for i := 0; i < 3; i++ {
		if err := st.AddAudit(ctx, "user", &admin.ID, "test.action", "thing", fmt.Sprintf("%d", i),
			map[string]any{"i": i}, now.Add(time.Duration(i)*time.Second)); err != nil {
			t.Fatal(err)
		}
	}
	page, cursor, err := st.ListAudit(ctx, 2, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(page) != 2 || cursor == "" || page[0].Actor != "admin" {
		t.Fatalf("unexpected first page: %+v cursor=%q", page, cursor)
	}
	next, _, err := st.ListAudit(ctx, 2, parseCursor(t, cursor))
	if err != nil {
		t.Fatal(err)
	}
	if len(next) != 1 {
		t.Fatalf("unexpected second page: %+v", next)
	}
}
