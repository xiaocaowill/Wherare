package server

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"wherare/internal/auth"
	"wherare/internal/github"
	"wherare/internal/protocol"
	"wherare/internal/store"
	"wherare/internal/syncengine"
)

type testApp struct {
	t      *testing.T
	app    *App
	server *httptest.Server
	store  *store.Store
	mgr    *syncengine.Manager
	tokens map[string]string
	users  map[string]protocol.User
}

func newTestApp(t *testing.T) *testApp {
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
	group, err := st.CreateGroup(ctx, "Test Group", now)
	if err != nil {
		t.Fatal(err)
	}
	hash, err := auth.HashPassword("TestPassword123")
	if err != nil {
		t.Fatal(err)
	}
	admin, err := st.CreateUser(ctx, group.ID, "admin", "Admin", hash, true, protocol.RoleLeader, now)
	if err != nil {
		t.Fatal(err)
	}
	leader, err := st.CreateUser(ctx, group.ID, "leader", "Leader", hash, false, protocol.RoleLeader, now)
	if err != nil {
		t.Fatal(err)
	}
	member, err := st.CreateUser(ctx, group.ID, "member", "Member", hash, false, protocol.RoleMember, now)
	if err != nil {
		t.Fatal(err)
	}
	fake := newFakeGitHubServer(t)
	t.Cleanup(fake.Close)
	gh, err := github.New("", fake.URL, "wherare/test")
	if err != nil {
		t.Fatal(err)
	}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	mgr := syncengine.NewManager(st, gh, log)
	mgr.SetMinManualInterval(0)
	t.Cleanup(mgr.Close)
	app, err := NewApp(st, gh, mgr, log, "test")
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(app.Handler())
	t.Cleanup(server.Close)
	ta := &testApp{
		t: t, app: app, server: server, store: st, mgr: mgr,
		tokens: map[string]string{},
		users: map[string]protocol.User{
			"admin": admin, "leader": leader, "member": member,
		},
	}
	ta.tokens["admin"] = ta.login("admin", "TestPassword123").Token
	ta.tokens["leader"] = ta.login("leader", "TestPassword123").Token
	ta.tokens["member"] = ta.login("member", "TestPassword123").Token
	return ta
}

func newFakeGitHubServer(t *testing.T) *httptest.Server {
	t.Helper()
	commits := map[string][]map[string]any{
		"main": {
			fakeCommitJSON("m0", time.Now().UTC().Add(-time.Hour), "Alice"),
			fakeCommitJSON("m1", time.Now().UTC().Add(-2*time.Hour), "Bob"),
		},
		"dev": {
			fakeCommitJSON("d0", time.Now().UTC().Add(-30*time.Minute), "Dev"),
		},
	}
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("X-RateLimit-Limit", "60")
		w.Header().Set("X-RateLimit-Remaining", "59")
		w.Header().Set("X-RateLimit-Reset", fmt.Sprintf("%d", time.Now().Add(time.Hour).Unix()))
		switch r.URL.Path {
		case "/repos/org/app":
			_, _ = w.Write([]byte(`{"full_name":"org/app","default_branch":"main","private":false}`))
		case "/repos/org/app/branches":
			_, _ = w.Write([]byte(`[
				{"name":"main","commit":{"sha":"m0"}},
				{"name":"dev","commit":{"sha":"d0"}}
			]`))
		case "/repos/org/app/commits":
			branch := r.URL.Query().Get("sha")
			list, ok := commits[branch]
			if !ok {
				http.NotFound(w, r)
				return
			}
			_ = json.NewEncoder(w).Encode(list)
		default:
			http.NotFound(w, r)
		}
	}))
}

func fakeCommitJSON(sha string, when time.Time, author string) map[string]any {
	email := "author@example.com"
	return map[string]any{
		"sha":      sha,
		"html_url": "https://github.com/org/app/commit/" + sha,
		"commit": map[string]any{
			"author": map[string]any{
				"name": author, "email": email, "date": when.UTC().Format(time.RFC3339),
			},
			"committer": map[string]any{
				"name": author, "email": email, "date": when.UTC().Format(time.RFC3339),
			},
			"message": "commit " + sha + "\n\nbody",
		},
	}
}

func (ta *testApp) login(username, password string) protocol.AuthResponse {
	ta.t.Helper()
	status, body, _ := ta.do(http.MethodPost, "/api/v1/auth/login", "", protocol.LoginRequest{
		Username: username, Password: password,
	})
	if status != http.StatusOK {
		ta.t.Fatalf("login %s returned %d: %s", username, status, body)
	}
	return decodeBody[protocol.AuthResponse](ta.t, body)
}

func (ta *testApp) do(method, path, token string, body any) (int, []byte, http.Header) {
	ta.t.Helper()
	var reader io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			ta.t.Fatal(err)
		}
		reader = bytes.NewReader(raw)
	}
	req, err := http.NewRequest(method, ta.server.URL+path, reader)
	if err != nil {
		ta.t.Fatal(err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		ta.t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		ta.t.Fatal(err)
	}
	return resp.StatusCode, raw, resp.Header
}

func decodeBody[T any](t *testing.T, raw []byte) T {
	t.Helper()
	var out T
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("decode %T from %s: %v", out, raw, err)
	}
	return out
}

func expectStatus(t *testing.T, got, want int, body []byte) {
	t.Helper()
	if got != want {
		t.Fatalf("status = %d, want %d: %s", got, want, body)
	}
}

func expectAPIError(t *testing.T, status int, body []byte, wantStatus int, wantCode string) protocol.ErrorBody {
	t.Helper()
	if status != wantStatus {
		t.Fatalf("status = %d, want %d: %s", status, wantStatus, body)
	}
	env := decodeBody[protocol.ErrorEnvelope](t, body)
	if env.Error.Code != wantCode {
		t.Fatalf("error code = %q, want %q: %s", env.Error.Code, wantCode, body)
	}
	return env.Error
}

func TestAuthPermissionsAndItems(t *testing.T) {
	ta := newTestApp(t)
	status, body, _ := ta.do(http.MethodGet, "/api/v1/health", "", nil)
	expectStatus(t, status, http.StatusOK, body)
	health := decodeBody[protocol.Health](t, body)
	if health.Name != "wherare" || health.GitHubTokenConfigured {
		t.Fatalf("health = %+v", health)
	}
	status, body, _ = ta.do(http.MethodGet, "/api/v1/me", "", nil)
	expectAPIError(t, status, body, http.StatusUnauthorized, protocol.CodeUnauthenticated)

	// Login failures are generic and rate limited per IP+username.
	for i := 0; i < 5; i++ {
		status, body, _ = ta.do(http.MethodPost, "/api/v1/auth/login", "", protocol.LoginRequest{
			Username: "rateprobe", Password: "WrongPassword123",
		})
		expectAPIError(t, status, body, http.StatusUnauthorized, protocol.CodeUnauthenticated)
	}
	status, body, _ = ta.do(http.MethodPost, "/api/v1/auth/login", "", protocol.LoginRequest{
		Username: "rateprobe", Password: "WrongPassword123",
	})
	expectAPIError(t, status, body, http.StatusTooManyRequests, protocol.CodeRateLimited)

	memberToken := ta.tokens["member"]
	adminToken := ta.tokens["admin"]
	leaderToken := ta.tokens["leader"]

	status, body, _ = ta.do(http.MethodPost, "/api/v1/items", memberToken, protocol.CreateWorkItemRequest{
		Kind: protocol.KindDirection, Title: "Direction", BodyMD: "body",
	})
	expectAPIError(t, status, body, http.StatusForbidden, protocol.CodeForbidden)

	status, body, _ = ta.do(http.MethodPost, "/api/v1/items", memberToken, protocol.CreateWorkItemRequest{
		Kind: protocol.KindBug, Title: "Login timeout", BodyMD: "steps",
		Priority: protocol.PriorityHigh,
	})
	expectAPIError(t, status, body, http.StatusForbidden, protocol.CodeForbidden)

	status, body, _ = ta.do(http.MethodPost, "/api/v1/items", memberToken, protocol.CreateWorkItemRequest{
		Kind: protocol.KindBug, Title: "Login timeout", BodyMD: "steps",
	})
	expectStatus(t, status, http.StatusCreated, body)
	bug := decodeBody[protocol.WorkItem](t, body)
	if bug.Status != protocol.StatusBugOpen || bug.CreatedBy != "member" || bug.Version != 1 {
		t.Fatalf("created bug = %+v", bug)
	}

	title := "Login timeout (updated)"
	status, body, _ = ta.do(http.MethodPatch, fmt.Sprintf("/api/v1/items/%d", bug.ID), memberToken,
		protocol.UpdateWorkItemRequest{Version: 1, Title: &title})
	expectStatus(t, status, http.StatusOK, body)
	bug = decodeBody[protocol.WorkItem](t, body)
	if bug.Version != 2 || bug.Title != title {
		t.Fatalf("updated bug = %+v", bug)
	}
	status, body, _ = ta.do(http.MethodPatch, fmt.Sprintf("/api/v1/items/%d", bug.ID), memberToken,
		protocol.UpdateWorkItemRequest{Version: 2, Status: ptrString(protocol.StatusBugInProgress)})
	expectAPIError(t, status, body, http.StatusForbidden, protocol.CodeForbidden)

	status, body, _ = ta.do(http.MethodPost, "/api/v1/items", leaderToken, protocol.CreateWorkItemRequest{
		Kind: protocol.KindDirection, Title: "Direction", BodyMD: "body", Priority: protocol.PriorityHigh,
	})
	expectStatus(t, status, http.StatusCreated, body)
	status, body, _ = ta.do(http.MethodPatch, fmt.Sprintf("/api/v1/items/%d", bug.ID), adminToken,
		protocol.UpdateWorkItemRequest{Version: 2, Status: ptrString(protocol.StatusBugInProgress)})
	expectStatus(t, status, http.StatusOK, body)
	bug = decodeBody[protocol.WorkItem](t, body)
	if bug.Version != 3 || bug.Status != protocol.StatusBugInProgress {
		t.Fatalf("admin update = %+v", bug)
	}
	status, body, _ = ta.do(http.MethodPatch, fmt.Sprintf("/api/v1/items/%d", bug.ID), adminToken,
		protocol.UpdateWorkItemRequest{Version: 2, Title: ptrString("stale")})
	conflict := expectAPIError(t, status, body, http.StatusConflict, protocol.CodeConflict)
	if conflict.CurrentVersion != 3 {
		t.Fatalf("conflict current_version = %d", conflict.CurrentVersion)
	}
	status, body, _ = ta.do(http.MethodGet, fmt.Sprintf("/api/v1/items/%d/history", bug.ID), memberToken, nil)
	expectStatus(t, status, http.StatusOK, body)
	history := decodeBody[protocol.WorkItemHistoryList](t, body)
	if len(history.History) != 3 {
		t.Fatalf("history length = %d", len(history.History))
	}
	status, body, _ = ta.do(http.MethodGet, "/api/v1/items?kind=bug", memberToken, nil)
	expectStatus(t, status, http.StatusOK, body)
	items := decodeBody[protocol.WorkItemList](t, body)
	if len(items.Items) != 1 {
		t.Fatalf("bug list length = %d", len(items.Items))
	}

	status, body, _ = ta.do(http.MethodGet, "/api/v1/audit", memberToken, nil)
	expectAPIError(t, status, body, http.StatusForbidden, protocol.CodeForbidden)
	status, body, _ = ta.do(http.MethodGet, "/api/v1/audit?limit=100", adminToken, nil)
	expectStatus(t, status, http.StatusOK, body)
	audit := decodeBody[protocol.AuditList](t, body)
	if len(audit.Entries) == 0 {
		t.Fatal("admin audit list is empty")
	}

	status, body, _ = ta.do(http.MethodGet, "/api/v1/settings", memberToken, nil)
	expectStatus(t, status, http.StatusOK, body)
	maxCommits := 128
	status, body, _ = ta.do(http.MethodPatch, "/api/v1/settings", memberToken,
		protocol.UpdateSettingsRequest{MaxCommits: &maxCommits})
	expectAPIError(t, status, body, http.StatusForbidden, protocol.CodeForbidden)
	status, body, _ = ta.do(http.MethodPatch, "/api/v1/settings", adminToken,
		protocol.UpdateSettingsRequest{MaxCommits: &maxCommits})
	expectStatus(t, status, http.StatusOK, body)
	settings := decodeBody[protocol.SettingsResponse](t, body)
	if settings.Settings.MaxCommits != 128 {
		t.Fatalf("settings = %+v", settings.Settings)
	}

	// Disabling an account immediately invalidates its existing session.
	if err := ta.store.SetUserDisabled(context.Background(), ta.users["member"].ID, true, time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	status, body, _ = ta.do(http.MethodGet, "/api/v1/me", memberToken, nil)
	expectAPIError(t, status, body, http.StatusUnauthorized, protocol.CodeUnauthenticated)
}

func ptrString(s string) *string { return &s }

func TestInvitesRegistrationRolesAndPassword(t *testing.T) {
	ta := newTestApp(t)
	adminToken := ta.tokens["admin"]
	leaderToken := ta.tokens["leader"]
	memberToken := ta.tokens["member"]

	status, body, _ := ta.do(http.MethodPost, "/api/v1/invites", memberToken,
		protocol.CreateInviteRequest{ExpiresInSeconds: 3600, MaxUses: 1})
	expectAPIError(t, status, body, http.StatusForbidden, protocol.CodeForbidden)
	status, body, _ = ta.do(http.MethodPost, "/api/v1/invites", leaderToken,
		protocol.CreateInviteRequest{ExpiresInSeconds: 3600, MaxUses: 1})
	expectAPIError(t, status, body, http.StatusForbidden, protocol.CodeForbidden)

	status, body, _ = ta.do(http.MethodPost, "/api/v1/invites", adminToken,
		protocol.CreateInviteRequest{ExpiresInSeconds: 3600, MaxUses: 1})
	expectStatus(t, status, http.StatusCreated, body)
	invite := decodeBody[protocol.Invite](t, body)
	if invite.Code == "" || invite.MaxUses != 1 {
		t.Fatalf("invite = %+v", invite)
	}
	status, body, _ = ta.do(http.MethodGet, "/api/v1/invites", adminToken, nil)
	expectStatus(t, status, http.StatusOK, body)
	invites := decodeBody[protocol.InviteList](t, body)
	if len(invites.Invites) != 1 || invites.Invites[0].Code != "" {
		t.Fatalf("invite list leaked code or is empty: %+v", invites)
	}
	status, body, _ = ta.do(http.MethodPost, "/api/v1/auth/register", "", protocol.RegisterRequest{
		Username: "newuser", DisplayName: "New User", Password: "NewPassword123", InviteCode: invite.Code,
	})
	expectStatus(t, status, http.StatusCreated, body)
	registered := decodeBody[protocol.AuthResponse](t, body)
	if registered.Role != protocol.RoleMember || registered.User.Username != "newuser" {
		t.Fatalf("register response = %+v", registered)
	}
	status, body, _ = ta.do(http.MethodPost, "/api/v1/auth/register", "", protocol.RegisterRequest{
		Username: "otheruser", DisplayName: "Other", Password: "OtherPassword123", InviteCode: invite.Code,
	})
	expectAPIError(t, status, body, http.StatusBadRequest, protocol.CodeValidation)
	status, body, _ = ta.do(http.MethodPost, "/api/v1/auth/register", "", protocol.RegisterRequest{
		Username: "weak", DisplayName: "Weak", Password: "short", InviteCode: "whatever",
	})
	expectAPIError(t, status, body, http.StatusBadRequest, protocol.CodeValidation)

	newToken := registered.Token
	status, body, _ = ta.do(http.MethodPatch, fmt.Sprintf("/api/v1/members/%d", registered.User.ID), adminToken,
		protocol.UpdateMemberRequest{Role: protocol.RoleLeader})
	expectStatus(t, status, http.StatusNoContent, body)
	status, body, _ = ta.do(http.MethodPost, "/api/v1/items", newToken, protocol.CreateWorkItemRequest{
		Kind: protocol.KindDirection, Title: "Now a leader",
	})
	expectStatus(t, status, http.StatusCreated, body)
	status, body, _ = ta.do(http.MethodPatch, fmt.Sprintf("/api/v1/members/%d", ta.users["admin"].ID), adminToken,
		protocol.UpdateMemberRequest{Role: protocol.RoleMember})
	expectAPIError(t, status, body, http.StatusBadRequest, protocol.CodeValidation)

	// A second session is revoked when the password changes; the current one
	// remains valid.
	second := ta.login("newuser", "NewPassword123")
	status, body, _ = ta.do(http.MethodPost, "/api/v1/me/password", newToken,
		protocol.ChangePasswordRequest{OldPassword: "NewPassword123", NewPassword: "ChangedPassword123"})
	expectStatus(t, status, http.StatusNoContent, body)
	status, body, _ = ta.do(http.MethodGet, "/api/v1/me", second.Token, nil)
	expectAPIError(t, status, body, http.StatusUnauthorized, protocol.CodeUnauthenticated)
	status, body, _ = ta.do(http.MethodGet, "/api/v1/me", newToken, nil)
	expectStatus(t, status, http.StatusOK, body)
	status, body, _ = ta.do(http.MethodPost, "/api/v1/auth/login", "", protocol.LoginRequest{
		Username: "newuser", Password: "NewPassword123",
	})
	expectAPIError(t, status, body, http.StatusUnauthorized, protocol.CodeUnauthenticated)
	status, body, _ = ta.do(http.MethodPost, "/api/v1/auth/login", "", protocol.LoginRequest{
		Username: "newuser", Password: "ChangedPassword123",
	})
	expectStatus(t, status, http.StatusOK, body)

	status, body, _ = ta.do(http.MethodGet, "/api/v1/group", newToken, nil)
	expectStatus(t, status, http.StatusOK, body)
}

func TestReposSyncPermissionsAndQueries(t *testing.T) {
	ta := newTestApp(t)
	adminToken := ta.tokens["admin"]
	leaderToken := ta.tokens["leader"]
	memberToken := ta.tokens["member"]

	status, body, _ := ta.do(http.MethodPost, "/api/v1/repos", memberToken,
		protocol.AddRepoRequest{FullName: "org/app"})
	expectAPIError(t, status, body, http.StatusForbidden, protocol.CodeForbidden)
	status, body, _ = ta.do(http.MethodPost, "/api/v1/repos", adminToken,
		protocol.AddRepoRequest{FullName: "org/private"})
	expectAPIError(t, status, body, http.StatusBadRequest, protocol.CodeValidation)
	window := 7
	maxCommits := 64
	status, body, _ = ta.do(http.MethodPost, "/api/v1/repos", leaderToken,
		protocol.AddRepoRequest{FullName: "org/app", WindowDays: &window, MaxCommits: &maxCommits})
	expectStatus(t, status, http.StatusCreated, body)
	repo := decodeBody[protocol.Repo](t, body)
	if repo.FullName != "org/app" || repo.DefaultBranch != "main" ||
		repo.WindowDays == nil || *repo.WindowDays != 7 || repo.MaxCommits == nil || *repo.MaxCommits != 64 {
		t.Fatalf("repo = %+v", repo)
	}
	status, body, _ = ta.do(http.MethodPost, "/api/v1/repos", adminToken,
		protocol.AddRepoRequest{FullName: "org/app"})
	expectAPIError(t, status, body, http.StatusConflict, protocol.CodeConflict)

	status, body, _ = ta.do(http.MethodPost, "/api/v1/sync", memberToken,
		protocol.SyncTriggerRequest{RepoID: repo.ID, Mode: syncengine.ModeIncremental})
	expectStatus(t, status, http.StatusAccepted, body)
	run := decodeBody[protocol.SyncRun](t, body)
	final, err := ta.mgr.Wait(context.Background(), run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if final.Status != "success" || final.BranchesProcessed != 2 || final.Fetched != 3 || final.Upserted != 3 {
		t.Fatalf("initial sync run = %+v", final)
	}
	status, body, _ = ta.do(http.MethodGet, "/api/v1/sync/runs/"+run.ID, memberToken, nil)
	expectStatus(t, status, http.StatusOK, body)

	since := time.Now().UTC().Add(-48 * time.Hour)
	until := time.Now().UTC()
	status, body, _ = ta.do(http.MethodPost, "/api/v1/sync", memberToken, protocol.SyncTriggerRequest{
		RepoID: repo.ID, Mode: syncengine.ModeHistory, Since: &since, Until: &until,
	})
	expectAPIError(t, status, body, http.StatusForbidden, protocol.CodeForbidden)
	status, body, _ = ta.do(http.MethodPost, "/api/v1/sync", leaderToken, protocol.SyncTriggerRequest{
		RepoID: repo.ID, Mode: syncengine.ModeHistory,
	})
	expectAPIError(t, status, body, http.StatusBadRequest, protocol.CodeValidation)
	status, body, _ = ta.do(http.MethodPost, "/api/v1/sync", adminToken, protocol.SyncTriggerRequest{
		RepoID: repo.ID, Mode: syncengine.ModeHistory, Since: &since, Until: &until,
	})
	expectStatus(t, status, http.StatusAccepted, body)
	historyRun := decodeBody[protocol.SyncRun](t, body)
	historyFinal, err := ta.mgr.Wait(context.Background(), historyRun.ID)
	if err != nil {
		t.Fatal(err)
	}
	if historyFinal.Status != "success" || historyFinal.Mode != syncengine.ModeHistory {
		t.Fatalf("history run = %+v", historyFinal)
	}

	status, body, _ = ta.do(http.MethodGet, fmt.Sprintf("/api/v1/commits?repo_id=%d&branch=main&limit=10", repo.ID), memberToken, nil)
	expectStatus(t, status, http.StatusOK, body)
	commits := decodeBody[protocol.CommitList](t, body)
	if len(commits.Commits) != 2 {
		t.Fatalf("main commits = %d", len(commits.Commits))
	}
	status, body, _ = ta.do(http.MethodGet, fmt.Sprintf("/api/v1/repos/%d/branches", repo.ID), memberToken, nil)
	expectStatus(t, status, http.StatusOK, body)
	branches := decodeBody[protocol.BranchList](t, body)
	if len(branches.Branches) != 2 {
		t.Fatalf("branches = %d", len(branches.Branches))
	}
	status, body, _ = ta.do(http.MethodGet, "/api/v1/sync/status", memberToken, nil)
	expectStatus(t, status, http.StatusOK, body)
	syncStatus := decodeBody[protocol.SyncStatus](t, body)
	if len(syncStatus.Repos) != 1 || syncStatus.GitHubMode != "anonymous" {
		t.Fatalf("sync status = %+v", syncStatus)
	}
	status, body, _ = ta.do(http.MethodGet, "/api/v1/repos", memberToken, nil)
	expectStatus(t, status, http.StatusOK, body)
	repos := decodeBody[protocol.RepoList](t, body)
	if len(repos.Repos) != 1 || repos.Repos[0].LastSuccessAt == nil {
		t.Fatalf("repos = %+v", repos)
	}
	status, body, _ = ta.do(http.MethodDelete, fmt.Sprintf("/api/v1/repos/%d", repo.ID), memberToken, nil)
	expectAPIError(t, status, body, http.StatusForbidden, protocol.CodeForbidden)
	status, body, _ = ta.do(http.MethodDelete, fmt.Sprintf("/api/v1/repos/%d", repo.ID), adminToken, nil)
	expectStatus(t, status, http.StatusNoContent, body)
}
