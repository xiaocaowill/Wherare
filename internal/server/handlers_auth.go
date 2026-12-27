package server

import (
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"wherare/internal/auth"
	"wherare/internal/buildinfo"
	"wherare/internal/protocol"
	"wherare/internal/store"
)

var usernamePattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{2,31}$`)

func loginFailed() error {
	return &apiError{Status: http.StatusUnauthorized, Code: protocol.CodeUnauthenticated, Message: "用户名或密码错误"}
}

func (a *App) handleLogin(w http.ResponseWriter, r *http.Request) {
	var req protocol.LoginRequest
	if err := decodeJSON(w, r, &req); err != nil {
		a.writeError(w, r, err)
		return
	}
	username := strings.TrimSpace(req.Username)
	key := remoteIP(r) + "|" + strings.ToLower(username)
	if !a.limits.Allow(key) {
		w.Header().Set("Retry-After", "12")
		a.writeError(w, r, &apiError{Status: http.StatusTooManyRequests,
			Code: protocol.CodeRateLimited, Message: "登录尝试过于频繁，请稍后再试"})
		return
	}
	if username == "" || req.Password == "" {
		_ = a.store.AddAudit(r.Context(), "anonymous", nil, "login_failed", "user", username,
			map[string]any{"remote": remoteIP(r), "reason": "empty_credentials"}, a.now())
		a.writeError(w, r, loginFailed())
		return
	}
	u, err := a.store.GetUserAuthByUsername(r.Context(), username)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		a.writeError(w, r, err)
		return
	}
	hash := a.dummy
	if err == nil {
		hash = u.PasswordHash
	}
	ok, needsRehash, verifyErr := auth.VerifyPassword(hash, req.Password)
	if verifyErr != nil {
		a.log.Error("user password hash is invalid", "user", username, "error", verifyErr)
	}
	if err != nil || !ok || u.User.Disabled {
		_ = a.store.AddAudit(r.Context(), "anonymous", nil, "login_failed", "user", username,
			map[string]any{"remote": remoteIP(r), "reason": "bad_credentials"}, a.now())
		a.writeError(w, r, loginFailed())
		return
	}
	if needsRehash {
		if newHash, hashErr := auth.HashPassword(req.Password); hashErr == nil {
			if updateErr := a.store.UpdatePasswordHash(r.Context(), u.User.ID, newHash); updateErr != nil {
				a.log.Warn("upgrade password hash", "user", u.User.Username, "error", updateErr)
			}
		}
	}
	now := a.now()
	session, err := a.createSession(r, u.User.ID, now)
	if err != nil {
		a.writeError(w, r, err)
		return
	}
	group, err := a.store.GetGroup(r.Context())
	if err != nil {
		a.writeError(w, r, err)
		return
	}
	a.limits.Reset(key)
	actor := Actor{User: u.User, Role: roleFor(u), Group: group}
	a.audit(r.Context(), actor, "login_success", "user", fmt.Sprintf("%d", u.User.ID),
		map[string]any{"remote": remoteIP(r)})
	a.writeJSON(w, http.StatusOK, protocol.AuthResponse{
		Token: session.token, ExpiresAt: session.expiresAt,
		User: u.User, Role: roleFor(u), Group: group,
	})
}

func roleFor(u store.UserAuth) string {
	if u.User.IsAdmin {
		return protocol.RoleAdmin
	}
	if u.Role == "" {
		return protocol.RoleMember
	}
	return u.Role
}

type createdSession struct {
	token     string
	expiresAt time.Time
}

func (a *App) createSession(r *http.Request, userID int64, now time.Time) (createdSession, error) {
	token, err := auth.GenerateToken()
	if err != nil {
		return createdSession{}, fmt.Errorf("generate session token: %w", err)
	}
	id, err := auth.RandomID("sess_")
	if err != nil {
		return createdSession{}, err
	}
	expires := now.Add(a.sessionDuration)
	if err := a.store.CreateSession(r.Context(), id, userID, auth.HashToken(token), now, expires); err != nil {
		return createdSession{}, err
	}
	return createdSession{token: token, expiresAt: expires}, nil
}

func (a *App) handleRegister(w http.ResponseWriter, r *http.Request) {
	var req protocol.RegisterRequest
	if err := decodeJSON(w, r, &req); err != nil {
		a.writeError(w, r, err)
		return
	}
	req.Username = strings.TrimSpace(req.Username)
	req.DisplayName = strings.TrimSpace(req.DisplayName)
	req.InviteCode = strings.TrimSpace(req.InviteCode)
	if !usernamePattern.MatchString(req.Username) {
		a.writeError(w, r, errBadRequest("用户名需要 3-32 个字符，只能包含字母、数字、点、下划线和连字符，且以字母或数字开头"))
		return
	}
	if req.DisplayName == "" {
		req.DisplayName = req.Username
	}
	if utf8.RuneCountInString(req.DisplayName) > 64 {
		a.writeError(w, r, errBadRequest("显示名称不能超过 64 个字符"))
		return
	}
	if err := auth.ValidatePassword(req.Password); err != nil {
		a.writeError(w, r, errBadRequest(err.Error()))
		return
	}
	if req.InviteCode == "" {
		a.writeError(w, r, errBadRequest("注册需要邀请码"))
		return
	}
	hash, err := auth.HashPassword(req.Password)
	if err != nil {
		a.writeError(w, r, err)
		return
	}
	user, groupID, err := a.store.CreateUserWithInvite(r.Context(), req.Username, req.DisplayName,
		hash, auth.HashInviteCode(req.InviteCode), a.now())
	if err != nil {
		a.writeError(w, r, err)
		return
	}
	now := a.now()
	session, err := a.createSession(r, user.ID, now)
	if err != nil {
		a.writeError(w, r, err)
		return
	}
	_ = groupID
	group, err := a.store.GetGroup(r.Context())
	if err != nil {
		a.writeError(w, r, err)
		return
	}
	actor := Actor{User: user, Role: protocol.RoleMember, Group: group}
	a.audit(r.Context(), actor, "user.register", "user", fmt.Sprintf("%d", user.ID), nil)
	a.writeJSON(w, http.StatusCreated, protocol.AuthResponse{
		Token: session.token, ExpiresAt: session.expiresAt,
		User: user, Role: protocol.RoleMember, Group: group,
	})
}

func (a *App) handleLogout(w http.ResponseWriter, r *http.Request, actor Actor) {
	if err := a.store.RevokeSession(r.Context(), actor.SessionID, a.now()); err != nil &&
		!errors.Is(err, store.ErrNotFound) {
		a.writeError(w, r, err)
		return
	}
	a.audit(r.Context(), actor, "logout", "session", actor.SessionID, nil)
	a.writeJSON(w, http.StatusNoContent, nil)
}

func (a *App) handleMe(w http.ResponseWriter, r *http.Request, actor Actor) {
	a.writeJSON(w, http.StatusOK, protocol.MeResponse{
		User: actor.User, Role: actor.Role, Group: actor.Group,
		ServerVersion: buildinfo.Version, Protocol: buildinfo.ProtocolVersion,
	})
}

func (a *App) handleGroup(w http.ResponseWriter, r *http.Request, actor Actor) {
	a.writeJSON(w, http.StatusOK, actor.Group)
}

func (a *App) handleChangePassword(w http.ResponseWriter, r *http.Request, actor Actor) {
	var req protocol.ChangePasswordRequest
	if err := decodeJSON(w, r, &req); err != nil {
		a.writeError(w, r, err)
		return
	}
	if err := auth.ValidatePassword(req.NewPassword); err != nil {
		a.writeError(w, r, errBadRequest(err.Error()))
		return
	}
	u, err := a.store.GetUserAuthByID(r.Context(), actor.User.ID)
	if err != nil {
		a.writeError(w, r, err)
		return
	}
	ok, _, verifyErr := auth.VerifyPassword(u.PasswordHash, req.OldPassword)
	if verifyErr != nil || !ok {
		a.writeError(w, r, errBadRequest("当前密码不正确"))
		return
	}
	hash, err := auth.HashPassword(req.NewPassword)
	if err != nil {
		a.writeError(w, r, err)
		return
	}
	now := a.now()
	if err := a.store.UpdatePasswordHash(r.Context(), actor.User.ID, hash); err != nil {
		a.writeError(w, r, err)
		return
	}
	if err := a.store.RevokeUserSessionsExcept(r.Context(), actor.User.ID, actor.SessionID, now); err != nil {
		a.writeError(w, r, err)
		return
	}
	a.audit(r.Context(), actor, "password.change", "user", fmt.Sprintf("%d", actor.User.ID), nil)
	a.writeJSON(w, http.StatusNoContent, nil)
}

func (a *App) handleMembers(w http.ResponseWriter, r *http.Request, actor Actor) {
	members, err := a.store.ListMembers(r.Context())
	if err != nil {
		a.writeError(w, r, err)
		return
	}
	a.writeJSON(w, http.StatusOK, protocol.MemberList{Members: members})
}

func (a *App) handleUpdateMember(w http.ResponseWriter, r *http.Request, actor Actor) {
	if !a.isAdmin(actor) {
		a.writeError(w, r, errForbidden("只有管理员可以设置组长"))
		return
	}
	id, err := parsePathID(r)
	if err != nil {
		a.writeError(w, r, err)
		return
	}
	var req protocol.UpdateMemberRequest
	if err := decodeJSON(w, r, &req); err != nil {
		a.writeError(w, r, err)
		return
	}
	if req.Role != protocol.RoleLeader && req.Role != protocol.RoleMember {
		a.writeError(w, r, errBadRequest("角色只能是 leader 或 member"))
		return
	}
	target, err := a.store.GetUserAuthByID(r.Context(), id)
	if err != nil {
		a.writeError(w, r, err)
		return
	}
	if target.User.IsAdmin {
		a.writeError(w, r, errBadRequest("管理员账号的角色不能通过成员接口修改"))
		return
	}
	before := target.Role
	if err := a.store.SetMemberRole(r.Context(), id, req.Role); err != nil {
		a.writeError(w, r, err)
		return
	}
	a.audit(r.Context(), actor, "member.role", "user", fmt.Sprintf("%d", id),
		map[string]any{"username": target.User.Username, "before": before, "after": req.Role})
	a.writeJSON(w, http.StatusNoContent, nil)
}

func (a *App) handleCreateInvite(w http.ResponseWriter, r *http.Request, actor Actor) {
	if !a.isAdmin(actor) {
		a.writeError(w, r, errForbidden("只有管理员可以创建邀请码"))
		return
	}
	var req protocol.CreateInviteRequest
	if err := decodeJSON(w, r, &req); err != nil {
		a.writeError(w, r, err)
		return
	}
	if req.ExpiresInSeconds == 0 {
		req.ExpiresInSeconds = 24 * 60 * 60
	}
	if req.MaxUses == 0 {
		req.MaxUses = 1
	}
	if req.ExpiresInSeconds < 60 || req.ExpiresInSeconds > 30*24*60*60 {
		a.writeError(w, r, errBadRequest("邀请码有效期需要在 1 分钟到 30 天之间"))
		return
	}
	if req.MaxUses < 1 || req.MaxUses > 1000 {
		a.writeError(w, r, errBadRequest("邀请码最大使用次数需要在 1 到 1000 之间"))
		return
	}
	code, err := auth.GenerateInviteCode()
	if err != nil {
		a.writeError(w, r, err)
		return
	}
	id, err := auth.RandomID("inv_")
	if err != nil {
		a.writeError(w, r, err)
		return
	}
	now := a.now()
	expires := now.Add(time.Duration(req.ExpiresInSeconds) * time.Second)
	creator := actor.User.ID
	if err := a.store.CreateInvite(r.Context(), id, actor.Group.ID,
		auth.HashInviteCode(code), &creator, expires, req.MaxUses, now); err != nil {
		a.writeError(w, r, err)
		return
	}
	a.audit(r.Context(), actor, "invite.create", "invite", id,
		map[string]any{"max_uses": req.MaxUses, "expires_at": expires})
	a.writeJSON(w, http.StatusCreated, protocol.Invite{
		ID: id, CreatedBy: actor.User.Username, ExpiresAt: expires,
		MaxUses: req.MaxUses, UsedCount: 0, CreatedAt: now, Code: code,
	})
}

func (a *App) handleListInvites(w http.ResponseWriter, r *http.Request, actor Actor) {
	if !a.isAdmin(actor) {
		a.writeError(w, r, errForbidden("只有管理员可以查看邀请码"))
		return
	}
	invites, err := a.store.ListInvites(r.Context())
	if err != nil {
		a.writeError(w, r, err)
		return
	}
	a.writeJSON(w, http.StatusOK, protocol.InviteList{Invites: invites})
}

func (a *App) handleRevokeInvite(w http.ResponseWriter, r *http.Request, actor Actor) {
	if !a.isAdmin(actor) {
		a.writeError(w, r, errForbidden("只有管理员可以撤销邀请码"))
		return
	}
	id := r.PathValue("id")
	if id == "" {
		a.writeError(w, r, errBadRequest("邀请码 ID 不能为空"))
		return
	}
	if err := a.store.RevokeInvite(r.Context(), id, a.now()); err != nil {
		a.writeError(w, r, err)
		return
	}
	a.audit(r.Context(), actor, "invite.revoke", "invite", id, nil)
	a.writeJSON(w, http.StatusNoContent, nil)
}
