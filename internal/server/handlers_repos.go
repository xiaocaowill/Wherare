package server

import (
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"wherare/internal/github"
	"wherare/internal/protocol"
	"wherare/internal/store"
	"wherare/internal/syncengine"
)

var repoNamePattern = regexp.MustCompile(`^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$`)

func validateRepoOverride(label string, value *int, min, max int) (*int, error) {
	if value == nil {
		return nil, nil
	}
	v := *value
	if v == 0 {
		return nil, nil
	}
	if v < min || v > max {
		return nil, errBadRequest(fmt.Sprintf("%s 需要在 %d 到 %d 之间（0 表示使用全局默认值）", label, min, max))
	}
	return &v, nil
}

func (a *App) handleListRepos(w http.ResponseWriter, r *http.Request, actor Actor) {
	repos, err := a.store.ListRepos(r.Context(), actor.Group.ID)
	if err != nil {
		a.writeError(w, r, err)
		return
	}
	a.writeJSON(w, http.StatusOK, protocol.RepoList{Repos: repos})
}

func (a *App) handleGetRepo(w http.ResponseWriter, r *http.Request, actor Actor) {
	id, err := parsePathID(r)
	if err != nil {
		a.writeError(w, r, err)
		return
	}
	repo, err := a.store.GetRepo(r.Context(), id)
	if err != nil {
		a.writeError(w, r, err)
		return
	}
	a.writeJSON(w, http.StatusOK, repo)
}

func (a *App) handleAddRepo(w http.ResponseWriter, r *http.Request, actor Actor) {
	if !a.isLeaderOrAdmin(actor) {
		a.writeError(w, r, errForbidden("只有组长或管理员可以添加仓库"))
		return
	}
	var req protocol.AddRepoRequest
	if err := decodeJSON(w, r, &req); err != nil {
		a.writeError(w, r, err)
		return
	}
	req.FullName = strings.TrimSpace(req.FullName)
	if !repoNamePattern.MatchString(req.FullName) {
		a.writeError(w, r, errBadRequest("仓库名称需要是 owner/repo 格式"))
		return
	}
	windowDays, err := validateRepoOverride("window_days", req.WindowDays, 1, 3650)
	if err != nil {
		a.writeError(w, r, err)
		return
	}
	maxCommits, err := validateRepoOverride("max_commits", req.MaxCommits, 1, 10000)
	if err != nil {
		a.writeError(w, r, err)
		return
	}
	info, _, err := a.gh.GetRepo(r.Context(), req.FullName)
	if err != nil {
		var httpErr *github.HTTPError
		if !a.gh.HasToken() && errors.As(err, &httpErr) && httpErr.StatusCode == http.StatusNotFound {
			a.writeError(w, r, errBadRequest("仓库不存在，或它是私有仓库但服务器没有配置 GITHUB_TOKEN"))
			return
		}
		a.writeError(w, r, err)
		return
	}
	if info.Private && !a.gh.HasToken() {
		a.writeError(w, r, errBadRequest("私有仓库需要服务器配置 GITHUB_TOKEN"))
		return
	}
	repo, err := a.store.CreateRepo(r.Context(), actor.Group.ID, info.FullName, info.DefaultBranch,
		info.Private, actor.User.ID, windowDays, maxCommits, a.now())
	if err != nil {
		if errors.Is(err, store.ErrConflict) {
			a.writeError(w, r, &apiError{Status: http.StatusConflict, Code: protocol.CodeConflict,
				Message: "这个仓库已经添加过了"})
			return
		}
		a.writeError(w, r, err)
		return
	}
	a.audit(r.Context(), actor, "repo.add", "repo", fmt.Sprintf("%d", repo.ID),
		map[string]any{"full_name": repo.FullName, "private": repo.Private,
			"window_days": repo.WindowDays, "max_commits": repo.MaxCommits})
	a.writeJSON(w, http.StatusCreated, repo)
}

func (a *App) handleUpdateRepo(w http.ResponseWriter, r *http.Request, actor Actor) {
	if !a.isLeaderOrAdmin(actor) {
		a.writeError(w, r, errForbidden("只有组长或管理员可以修改仓库配置"))
		return
	}
	id, err := parsePathID(r)
	if err != nil {
		a.writeError(w, r, err)
		return
	}
	var req protocol.UpdateRepoRequest
	if err := decodeJSON(w, r, &req); err != nil {
		a.writeError(w, r, err)
		return
	}
	if req.WindowDays == nil && req.MaxCommits == nil {
		a.writeError(w, r, errBadRequest("至少需要指定 window_days 或 max_commits"))
		return
	}
	if req.WindowDays != nil && *req.WindowDays != 0 && (*req.WindowDays < 1 || *req.WindowDays > 3650) {
		a.writeError(w, r, errBadRequest("window_days 需要在 1 到 3650 之间（0 表示使用全局默认值）"))
		return
	}
	if req.MaxCommits != nil && *req.MaxCommits != 0 && (*req.MaxCommits < 1 || *req.MaxCommits > 10000) {
		a.writeError(w, r, errBadRequest("max_commits 需要在 1 到 10000 之间（0 表示使用全局默认值）"))
		return
	}
	if err := a.store.UpdateRepoConfig(r.Context(), id, req.WindowDays, req.MaxCommits); err != nil {
		a.writeError(w, r, err)
		return
	}
	repo, err := a.store.GetRepo(r.Context(), id)
	if err != nil {
		a.writeError(w, r, err)
		return
	}
	a.audit(r.Context(), actor, "repo.update", "repo", fmt.Sprintf("%d", id),
		map[string]any{"window_days": req.WindowDays, "max_commits": req.MaxCommits})
	a.writeJSON(w, http.StatusOK, repo)
}

func (a *App) handleDeleteRepo(w http.ResponseWriter, r *http.Request, actor Actor) {
	if !a.isLeaderOrAdmin(actor) {
		a.writeError(w, r, errForbidden("只有组长或管理员可以删除仓库"))
		return
	}
	id, err := parsePathID(r)
	if err != nil {
		a.writeError(w, r, err)
		return
	}
	repo, err := a.store.GetRepo(r.Context(), id)
	if err != nil {
		a.writeError(w, r, err)
		return
	}
	if a.sync.IsRunning(id) {
		a.writeError(w, r, syncengine.ErrSyncConflict)
		return
	}
	if err := a.store.DeleteRepo(r.Context(), id); err != nil {
		a.writeError(w, r, err)
		return
	}
	a.audit(r.Context(), actor, "repo.delete", "repo", fmt.Sprintf("%d", id),
		map[string]any{"full_name": repo.FullName})
	a.writeJSON(w, http.StatusNoContent, nil)
}

func (a *App) handleListBranches(w http.ResponseWriter, r *http.Request, actor Actor) {
	id, err := parsePathID(r)
	if err != nil {
		a.writeError(w, r, err)
		return
	}
	if _, err := a.store.GetRepo(r.Context(), id); err != nil {
		a.writeError(w, r, err)
		return
	}
	branches, err := a.store.ListBranches(r.Context(), id)
	if err != nil {
		a.writeError(w, r, err)
		return
	}
	a.writeJSON(w, http.StatusOK, protocol.BranchList{Branches: branches})
}

func (a *App) handleSyncRepo(w http.ResponseWriter, r *http.Request, actor Actor) {
	id, err := parsePathID(r)
	if err != nil {
		a.writeError(w, r, err)
		return
	}
	var req protocol.SyncTriggerRequest
	if err := decodeOptionalJSON(w, r, &req); err != nil {
		a.writeError(w, r, err)
		return
	}
	if req.RepoID != 0 && req.RepoID != id {
		a.writeError(w, r, errBadRequest("请求体中的 repo_id 与路径不一致"))
		return
	}
	req.RepoID = id
	a.handleTriggerSync(w, r, req, actor)
}

func (a *App) handleSync(w http.ResponseWriter, r *http.Request, actor Actor) {
	var req protocol.SyncTriggerRequest
	if err := decodeJSON(w, r, &req); err != nil {
		a.writeError(w, r, err)
		return
	}
	if req.RepoID <= 0 {
		a.writeError(w, r, errBadRequest("repo_id 必须是正整数"))
		return
	}
	a.handleTriggerSync(w, r, req, actor)
}

func (a *App) handleTriggerSync(w http.ResponseWriter, r *http.Request, req protocol.SyncTriggerRequest, actor Actor) {
	mode := strings.ToLower(strings.TrimSpace(req.Mode))
	if mode == "" {
		if req.Since != nil || req.Until != nil || req.Branch != "" {
			mode = syncengine.ModeHistory
		} else {
			mode = syncengine.ModeIncremental
		}
	}
	switch mode {
	case syncengine.ModeIncremental:
		if req.Since != nil || req.Until != nil {
			a.writeError(w, r, errBadRequest("增量同步不接受 --since/--until；历史补抓请使用 history 模式"))
			return
		}
		if req.Branch != "" {
			a.writeError(w, r, errBadRequest("增量同步会覆盖所有分支；按分支补抓请使用 history 模式"))
			return
		}
	case syncengine.ModeHistory:
		if !a.isLeaderOrAdmin(actor) {
			a.writeError(w, r, errForbidden("只有组长或管理员可以执行历史补抓"))
			return
		}
		if req.Since == nil {
			a.writeError(w, r, errBadRequest("历史补抓必须指定 since"))
			return
		}
		if req.Until != nil && req.Until.Before(*req.Since) {
			a.writeError(w, r, errBadRequest("until 不能早于 since"))
			return
		}
	default:
		a.writeError(w, r, errBadRequest("同步模式只能是 incremental 或 history"))
		return
	}
	repo, err := a.store.GetRepo(r.Context(), req.RepoID)
	if err != nil {
		a.writeError(w, r, err)
		return
	}
	userID := actor.User.ID
	run, coalesced, err := a.sync.Trigger(req.RepoID, mode, req.Since, req.Until, req.Branch,
		"api", &userID, true)
	if err != nil {
		a.writeError(w, r, err)
		return
	}
	a.audit(r.Context(), actor, "sync.trigger", "repo", fmt.Sprintf("%d", repo.ID),
		map[string]any{"run_id": run.ID, "mode": mode, "coalesced": coalesced,
			"since": req.Since, "until": req.Until, "branch": req.Branch})
	a.writeJSON(w, http.StatusAccepted, run)
}

func (a *App) handleGetSyncRun(w http.ResponseWriter, r *http.Request, actor Actor) {
	id := r.PathValue("id")
	if id == "" {
		a.writeError(w, r, errBadRequest("同步任务 ID 不能为空"))
		return
	}
	run, err := a.store.GetSyncRun(r.Context(), id)
	if err != nil {
		a.writeError(w, r, err)
		return
	}
	a.writeJSON(w, http.StatusOK, run)
}

func (a *App) handleSyncStatus(w http.ResponseWriter, r *http.Request, actor Actor) {
	repos, err := a.store.ListRepos(r.Context(), actor.Group.ID)
	if err != nil {
		a.writeError(w, r, err)
		return
	}
	settings, err := a.store.GetSettings(r.Context())
	if err != nil {
		a.writeError(w, r, err)
		return
	}
	a.writeJSON(w, http.StatusOK, protocol.SyncStatus{
		Repos: repos, Settings: settings, GitHubMode: a.gh.Mode(),
		GitHubTokenSet: a.gh.HasToken(),
	})
}

func parseTimeQuery(value, name string) (*time.Time, error) {
	value = strings.TrimSpace(value)
	if value == "" {
		return nil, nil
	}
	t, err := time.Parse(time.RFC3339Nano, value)
	if err != nil {
		t, err = time.Parse("2006-01-02", value)
	}
	if err != nil {
		return nil, errBadRequest(fmt.Sprintf("%s 时间格式无效，请使用 RFC 3339 或 YYYY-MM-DD", name))
	}
	t = t.UTC()
	return &t, nil
}

func (a *App) handleListCommits(w http.ResponseWriter, r *http.Request, actor Actor) {
	q := r.URL.Query()
	filter := store.CommitFilter{
		Branch: q.Get("branch"),
		Author: q.Get("author"),
		Query:  q.Get("q"),
		Cursor: q.Get("cursor"),
		Limit:  50,
	}
	if raw := q.Get("repo_id"); raw != "" {
		id, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || id <= 0 {
			a.writeError(w, r, errBadRequest("repo_id 必须是正整数"))
			return
		}
		filter.RepoID = id
	}
	if name := strings.TrimSpace(q.Get("repo")); name != "" {
		repo, err := a.store.GetRepoByFullName(r.Context(), name)
		if err != nil {
			a.writeError(w, r, err)
			return
		}
		if filter.RepoID != 0 && filter.RepoID != repo.ID {
			a.writeError(w, r, errBadRequest("repo 与 repo_id 不一致"))
			return
		}
		filter.RepoID = repo.ID
	}
	since, err := parseTimeQuery(q.Get("since"), "since")
	if err != nil {
		a.writeError(w, r, err)
		return
	}
	until, err := parseTimeQuery(q.Get("until"), "until")
	if err != nil {
		a.writeError(w, r, err)
		return
	}
	if since != nil && until != nil && until.Before(*since) {
		a.writeError(w, r, errBadRequest("until 不能早于 since"))
		return
	}
	filter.Since, filter.Until = since, until
	if raw := q.Get("limit"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n <= 0 || n > 500 {
			a.writeError(w, r, errBadRequest("limit 需要在 1 到 500 之间"))
			return
		}
		filter.Limit = n
	}
	commits, next, err := a.store.QueryCommits(r.Context(), filter)
	if err != nil {
		if errors.Is(err, store.ErrInvalidState) {
			a.writeError(w, r, errBadRequest("cursor 无效"))
			return
		}
		a.writeError(w, r, err)
		return
	}
	a.writeJSON(w, http.StatusOK, protocol.CommitList{Commits: commits, NextCursor: next})
}
