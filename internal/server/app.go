package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"golang.org/x/time/rate"

	"wherare/internal/auth"
	"wherare/internal/buildinfo"
	"wherare/internal/github"
	"wherare/internal/protocol"
	"wherare/internal/store"
	"wherare/internal/syncengine"
)

const (
	maxRequestBody     = 1 << 20
	maxBodyMarkdown    = 64 << 10
	maxTitleRunes      = 200
	loginMaxBurst      = 5
	loginRefillEvery   = 12 * time.Second
	defaultSessionDays = 30
)

type Actor struct {
	User      protocol.User
	Role      string
	Group     protocol.Group
	SessionID string
	ExpiresAt time.Time
}

type apiError struct {
	Status         int
	Code           string
	Message        string
	CurrentVersion int
}

func (e *apiError) Error() string { return e.Message }

func errBadRequest(msg string) error {
	return &apiError{Status: http.StatusBadRequest, Code: protocol.CodeValidation, Message: msg}
}

func errForbidden(msg string) error {
	return &apiError{Status: http.StatusForbidden, Code: protocol.CodeForbidden, Message: msg}
}

func errUnauthorized(msg string) error {
	return &apiError{Status: http.StatusUnauthorized, Code: protocol.CodeUnauthenticated, Message: msg}
}

func errNotFound(msg string) error {
	return &apiError{Status: http.StatusNotFound, Code: protocol.CodeNotFound, Message: msg}
}

type App struct {
	store           *store.Store
	gh              *github.Client
	sync            *syncengine.Manager
	log             *slog.Logger
	now             func() time.Time
	dummy           string
	limits          *loginLimiter
	sessionDuration time.Duration
}

func NewApp(st *store.Store, gh *github.Client, mgr *syncengine.Manager, log *slog.Logger, version string) (*App, error) {
	if log == nil {
		log = slog.Default()
	}
	dummy, err := auth.HashPassword("wherare-dummy-password-for-timing")
	if err != nil {
		return nil, fmt.Errorf("initialize password verifier: %w", err)
	}
	a := &App{
		store:           st,
		gh:              gh,
		sync:            mgr,
		log:             log,
		now:             func() time.Time { return time.Now().UTC() },
		dummy:           dummy,
		limits:          newLoginLimiter(),
		sessionDuration: time.Duration(defaultSessionDays) * 24 * time.Hour,
	}
	_ = version
	return a, nil
}

func (a *App) SetSessionDays(days int) {
	if days < 1 || days > 3650 {
		days = defaultSessionDays
	}
	a.sessionDuration = time.Duration(days) * 24 * time.Hour
}

type authHandler func(http.ResponseWriter, *http.Request, Actor)

type actorContextKey struct{}

func (a *App) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v1/health", a.handleHealth)
	mux.HandleFunc("POST /api/v1/auth/login", a.handleLogin)
	mux.HandleFunc("POST /api/v1/auth/register", a.handleRegister)
	mux.HandleFunc("POST /api/v1/auth/logout", a.withAuth(a.handleLogout))
	mux.HandleFunc("GET /api/v1/me", a.withAuth(a.handleMe))
	mux.HandleFunc("POST /api/v1/me/password", a.withAuth(a.handleChangePassword))
	mux.HandleFunc("GET /api/v1/group", a.withAuth(a.handleGroup))
	mux.HandleFunc("GET /api/v1/members", a.withAuth(a.handleMembers))
	mux.HandleFunc("PATCH /api/v1/members/{id}", a.withAuth(a.handleUpdateMember))
	mux.HandleFunc("GET /api/v1/invites", a.withAuth(a.handleListInvites))
	mux.HandleFunc("POST /api/v1/invites", a.withAuth(a.handleCreateInvite))
	mux.HandleFunc("DELETE /api/v1/invites/{id}", a.withAuth(a.handleRevokeInvite))
	mux.HandleFunc("GET /api/v1/repos", a.withAuth(a.handleListRepos))
	mux.HandleFunc("POST /api/v1/repos", a.withAuth(a.handleAddRepo))
	mux.HandleFunc("GET /api/v1/repos/{id}", a.withAuth(a.handleGetRepo))
	mux.HandleFunc("PATCH /api/v1/repos/{id}", a.withAuth(a.handleUpdateRepo))
	mux.HandleFunc("DELETE /api/v1/repos/{id}", a.withAuth(a.handleDeleteRepo))
	mux.HandleFunc("GET /api/v1/repos/{id}/branches", a.withAuth(a.handleListBranches))
	mux.HandleFunc("POST /api/v1/repos/{id}/sync", a.withAuth(a.handleSyncRepo))
	mux.HandleFunc("POST /api/v1/sync", a.withAuth(a.handleSync))
	mux.HandleFunc("GET /api/v1/sync/runs/{id}", a.withAuth(a.handleGetSyncRun))
	mux.HandleFunc("GET /api/v1/sync/status", a.withAuth(a.handleSyncStatus))
	mux.HandleFunc("GET /api/v1/commits", a.withAuth(a.handleListCommits))
	mux.HandleFunc("GET /api/v1/items", a.withAuth(a.handleListItems))
	mux.HandleFunc("POST /api/v1/items", a.withAuth(a.handleCreateItem))
	mux.HandleFunc("GET /api/v1/items/{id}", a.withAuth(a.handleGetItem))
	mux.HandleFunc("PATCH /api/v1/items/{id}", a.withAuth(a.handleUpdateItem))
	mux.HandleFunc("GET /api/v1/items/{id}/history", a.withAuth(a.handleItemHistory))
	mux.HandleFunc("GET /api/v1/audit", a.withAuth(a.handleListAudit))
	mux.HandleFunc("GET /api/v1/settings", a.withAuth(a.handleGetSettings))
	mux.HandleFunc("PATCH /api/v1/settings", a.withAuth(a.handleUpdateSettings))
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		a.writeError(w, r, errNotFound("接口不存在"))
	})
	return a.loggingMiddleware(a.recoveryMiddleware(mux))
}

func (a *App) withAuth(next authHandler) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		header := strings.TrimSpace(r.Header.Get("Authorization"))
		if len(header) < 7 || !strings.EqualFold(header[:7], "Bearer ") {
			a.writeError(w, r, errUnauthorized("缺少或无效的会话令牌"))
			return
		}
		token := strings.TrimSpace(header[7:])
		if token == "" {
			a.writeError(w, r, errUnauthorized("缺少或无效的会话令牌"))
			return
		}
		now := a.now()
		u, sessionID, expires, err := a.store.GetUserAuthBySession(r.Context(), auth.HashToken(token), now)
		if err != nil {
			a.writeError(w, r, errUnauthorized("会话已失效，请重新登录"))
			return
		}
		group, err := a.store.GetGroup(r.Context())
		if err != nil {
			a.writeError(w, r, err)
			return
		}
		actor := Actor{User: u.User, Role: u.Role, Group: group, SessionID: sessionID, ExpiresAt: expires}
		_ = a.store.TouchSession(r.Context(), sessionID, now)
		r = r.WithContext(context.WithValue(r.Context(), actorContextKey{}, actor))
		next(w, r, actor)
	}
}

func actorFrom(r *http.Request) Actor {
	a, _ := r.Context().Value(actorContextKey{}).(Actor)
	return a
}

func (a *App) isAdmin(actor Actor) bool { return actor.User.IsAdmin }

func (a *App) isLeaderOrAdmin(actor Actor) bool {
	return actor.User.IsAdmin || actor.Role == protocol.RoleLeader || actor.Role == protocol.RoleAdmin
}

func (a *App) loggingMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		rec := &statusRecorder{ResponseWriter: w}
		next.ServeHTTP(rec, r)
		status := rec.status
		if status == 0 {
			status = http.StatusOK
		}
		actor := actorFrom(r)
		attrs := []any{
			"method", r.Method,
			"path", r.URL.Path,
			"status", status,
			"duration_ms", time.Since(start).Milliseconds(),
			"remote", remoteIP(r),
		}
		if actor.User.Username != "" {
			attrs = append(attrs, "user", actor.User.Username)
		}
		a.log.Info("http request", attrs...)
	})
}

func (a *App) recoveryMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			if rec := recover(); rec != nil {
				a.log.Error("handler panicked", "path", r.URL.Path, "panic", rec)
				a.writeError(w, r, &apiError{Status: http.StatusInternalServerError,
					Code: protocol.CodeInternal, Message: "服务器内部错误"})
			}
		}()
		next.ServeHTTP(w, r)
	})
}

type statusRecorder struct {
	http.ResponseWriter
	status int
}

func (r *statusRecorder) WriteHeader(code int) {
	if r.status == 0 {
		r.status = code
	}
	r.ResponseWriter.WriteHeader(code)
}

func (r *statusRecorder) Write(b []byte) (int, error) {
	if r.status == 0 {
		r.status = http.StatusOK
	}
	return r.ResponseWriter.Write(b)
}

func remoteIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err == nil {
		return host
	}
	return r.RemoteAddr
}

func (a *App) writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	if v == nil {
		return
	}
	_ = json.NewEncoder(w).Encode(v)
}

func (a *App) writeError(w http.ResponseWriter, r *http.Request, err error) {
	status := http.StatusInternalServerError
	code := protocol.CodeInternal
	message := "服务器内部错误"
	currentVersion := 0
	var apiErr *apiError
	switch {
	case errors.As(err, &apiErr):
		status, code, message, currentVersion = apiErr.Status, apiErr.Code, apiErr.Message, apiErr.CurrentVersion
	case errors.Is(err, store.ErrNotFound):
		status, code, message = http.StatusNotFound, protocol.CodeNotFound, "资源不存在"
	case errors.Is(err, store.ErrConflict):
		status, code, message = http.StatusConflict, protocol.CodeConflict, "资源已存在或状态冲突"
	case errors.Is(err, store.ErrUsernameTaken):
		status, code, message = http.StatusConflict, protocol.CodeConflict, "用户名已存在"
	case errors.Is(err, store.ErrInviteInvalid):
		status, code, message = http.StatusBadRequest, protocol.CodeValidation, "邀请码无效、已过期、已撤销或已用完"
	case errors.Is(err, store.ErrLastAdmin):
		status, code, message = http.StatusConflict, protocol.CodeConflict, "必须至少保留一个可用的管理员"
	case errors.Is(err, store.ErrInvalidState):
		status, code, message = http.StatusBadRequest, protocol.CodeValidation, "请求参数无效"
	case errors.Is(err, syncengine.ErrSyncConflict):
		status, code, message = http.StatusConflict, protocol.CodeConflict, "该仓库正在执行其他同步任务"
	case errors.Is(err, syncengine.ErrClosed):
		status, code, message = http.StatusServiceUnavailable, protocol.CodeInternal, "服务器正在关闭"
	default:
		var triggerLimit *syncengine.TriggerRateLimitError
		var ghRate *github.RateLimitError
		var ghHTTP *github.HTTPError
		switch {
		case errors.As(err, &triggerLimit):
			status, code, message = http.StatusTooManyRequests, protocol.CodeRateLimited, triggerLimit.Error()
			if triggerLimit.RetryAfter > 0 {
				w.Header().Set("Retry-After", strconv.Itoa(int(triggerLimit.RetryAfter.Seconds())))
			}
		case errors.As(err, &ghRate):
			status, code, message = http.StatusTooManyRequests, protocol.CodeRateLimited, ghRate.Error()
			if !ghRate.ResetAt.IsZero() {
				secs := int(time.Until(ghRate.ResetAt).Seconds())
				if secs < 1 {
					secs = 1
				}
				w.Header().Set("Retry-After", strconv.Itoa(secs))
			}
		case errors.As(err, &ghHTTP):
			if ghHTTP.StatusCode == http.StatusNotFound {
				status, code, message = http.StatusNotFound, protocol.CodeNotFound, "GitHub 仓库不存在或无权访问"
			} else {
				status, code, message = http.StatusBadGateway, protocol.CodeGitHubUnavailable, ghHTTP.Error()
			}
		default:
			if r != nil {
				a.log.Error("request failed", "method", r.Method, "path", r.URL.Path, "error", err)
			}
		}
	}
	if status >= 500 && !errors.As(err, &apiErr) {
		// Already logged for unknown errors; log upstream failures concisely too.
		a.log.Warn("request returned server error", "path", r.URL.Path, "error", err)
	}
	body := protocol.ErrorEnvelope{Error: protocol.ErrorBody{
		Code: code, Message: message, CurrentVersion: currentVersion,
	}}
	a.writeJSON(w, status, body)
}

func decodeJSON(w http.ResponseWriter, r *http.Request, dst any) error {
	if r.Body == nil {
		return errBadRequest("请求体不能为空")
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxRequestBody)
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			return errBadRequest("请求体过大")
		}
		if errors.Is(err, io.EOF) {
			return errBadRequest("请求体不能为空")
		}
		return errBadRequest("请求体不是有效的 JSON")
	}
	if err := dec.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		return errBadRequest("请求体只能包含一个 JSON 对象")
	}
	return nil
}

func decodeOptionalJSON(w http.ResponseWriter, r *http.Request, dst any) error {
	if r.Body == nil || r.ContentLength == 0 {
		return nil
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxRequestBody)
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		if errors.Is(err, io.EOF) {
			return nil
		}
		return errBadRequest("请求体不是有效的 JSON")
	}
	if err := dec.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		return errBadRequest("请求体只能包含一个 JSON 对象")
	}
	return nil
}

func parsePathID(r *http.Request) (int64, error) {
	raw := r.PathValue("id")
	id, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || id <= 0 {
		return 0, errBadRequest("ID 必须是正整数")
	}
	return id, nil
}

func (a *App) audit(ctx context.Context, actor Actor, action, targetType, targetID string, details any) {
	id := actor.User.ID
	var actorID *int64
	actorType := "user"
	if actor.User.ID != 0 {
		actorID = &id
	} else {
		actorType = "anonymous"
	}
	if err := a.store.AddAudit(ctx, actorType, actorID, action, targetType, targetID, details, a.now()); err != nil {
		a.log.Warn("write audit log", "action", action, "error", err)
	}
}

func validatePriority(p string) bool {
	switch p {
	case protocol.PriorityLow, protocol.PriorityNormal, protocol.PriorityHigh, protocol.PriorityUrgent:
		return true
	}
	return false
}

func validateStatus(kind, status string) bool {
	switch kind {
	case protocol.KindDirection:
		return status == protocol.StatusDirectionActive ||
			status == protocol.StatusDirectionPaused ||
			status == protocol.StatusDirectionDone
	case protocol.KindBug:
		return status == protocol.StatusBugOpen ||
			status == protocol.StatusBugInProgress ||
			status == protocol.StatusBugFixed ||
			status == protocol.StatusBugWontFix
	case protocol.KindMemo:
		return status == protocol.StatusMemoActive || status == protocol.StatusMemoArchived
	}
	return false
}

func defaultStatus(kind string) string {
	switch kind {
	case protocol.KindDirection:
		return protocol.StatusDirectionActive
	case protocol.KindBug:
		return protocol.StatusBugOpen
	case protocol.KindMemo:
		return protocol.StatusMemoActive
	}
	return ""
}

func validKind(kind string) bool {
	return kind == protocol.KindDirection || kind == protocol.KindBug || kind == protocol.KindMemo
}

func validateTitle(title string) (string, error) {
	title = strings.TrimSpace(title)
	if title == "" {
		return "", errBadRequest("标题不能为空")
	}
	if utf8.RuneCountInString(title) > maxTitleRunes {
		return "", errBadRequest(fmt.Sprintf("标题不能超过 %d 个字符", maxTitleRunes))
	}
	return title, nil
}

func validateBody(body string) error {
	if len(body) > maxBodyMarkdown {
		return errBadRequest("正文不能超过 64 KiB")
	}
	return nil
}

func (a *App) checkAssignee(ctx context.Context, id *int64) error {
	if id == nil {
		return nil
	}
	ok, err := a.store.IsActiveMember(ctx, *id)
	if err != nil {
		return err
	}
	if !ok {
		return errBadRequest("负责人必须是当前工作组的可用成员")
	}
	return nil
}

func (a *App) handleHealth(w http.ResponseWriter, r *http.Request) {
	a.writeJSON(w, http.StatusOK, protocol.Health{
		Name:                  buildinfo.AppName,
		Version:               buildinfo.Version,
		Protocol:              buildinfo.ProtocolVersion,
		MinClientVersion:      buildinfo.MinClientVersion,
		GitHubTokenConfigured: a.gh.HasToken(),
		GitHubMode:            a.gh.Mode(),
		Time:                  a.now(),
	})
}

type loginLimiter struct {
	mu      sync.Mutex
	buckets map[string]*rate.Limiter
}

func newLoginLimiter() *loginLimiter {
	return &loginLimiter{buckets: map[string]*rate.Limiter{}}
}

func (l *loginLimiter) Allow(key string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(l.buckets) > 10000 {
		l.buckets = map[string]*rate.Limiter{}
	}
	lim, ok := l.buckets[key]
	if !ok {
		lim = rate.NewLimiter(rate.Every(loginRefillEvery), loginMaxBurst)
		l.buckets[key] = lim
	}
	return lim.Allow()
}

func (l *loginLimiter) Reset(key string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	delete(l.buckets, key)
}
