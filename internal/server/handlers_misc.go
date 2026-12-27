package server

import (
	"net/http"
	"strconv"

	"wherare/internal/protocol"
)

func (a *App) handleListAudit(w http.ResponseWriter, r *http.Request, actor Actor) {
	if !a.isAdmin(actor) {
		a.writeError(w, r, errForbidden("只有管理员可以查看审计记录"))
		return
	}
	limit := 50
	if raw := r.URL.Query().Get("limit"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n <= 0 || n > 500 {
			a.writeError(w, r, errBadRequest("limit 需要在 1 到 500 之间"))
			return
		}
		limit = n
	}
	var cursor int64
	if raw := r.URL.Query().Get("cursor"); raw != "" {
		n, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || n <= 0 {
			a.writeError(w, r, errBadRequest("cursor 无效"))
			return
		}
		cursor = n
	}
	entries, next, err := a.store.ListAudit(r.Context(), limit, cursor)
	if err != nil {
		a.writeError(w, r, err)
		return
	}
	a.writeJSON(w, http.StatusOK, protocol.AuditList{Entries: entries, NextCursor: next})
}

func (a *App) handleGetSettings(w http.ResponseWriter, r *http.Request, actor Actor) {
	settings, err := a.store.GetSettings(r.Context())
	if err != nil {
		a.writeError(w, r, err)
		return
	}
	a.writeJSON(w, http.StatusOK, protocol.SettingsResponse{Settings: settings})
}

func (a *App) handleUpdateSettings(w http.ResponseWriter, r *http.Request, actor Actor) {
	if !a.isAdmin(actor) {
		a.writeError(w, r, errForbidden("只有管理员可以修改同步默认配置"))
		return
	}
	var req protocol.UpdateSettingsRequest
	if err := decodeJSON(w, r, &req); err != nil {
		a.writeError(w, r, err)
		return
	}
	values := map[string]string{}
	if req.WindowDays != nil {
		if *req.WindowDays < 1 || *req.WindowDays > 3650 {
			a.writeError(w, r, errBadRequest("window_days 需要在 1 到 3650 之间"))
			return
		}
		values[storeSettingWindowDays] = strconv.Itoa(*req.WindowDays)
	}
	if req.MaxCommits != nil {
		if *req.MaxCommits < 1 || *req.MaxCommits > 10000 {
			a.writeError(w, r, errBadRequest("max_commits 需要在 1 到 10000 之间"))
			return
		}
		values[storeSettingMaxCommits] = strconv.Itoa(*req.MaxCommits)
	}
	if req.IntervalMinutes != nil {
		if *req.IntervalMinutes < 1 || *req.IntervalMinutes > 1440 {
			a.writeError(w, r, errBadRequest("interval_minutes 需要在 1 到 1440 之间"))
			return
		}
		values[storeSettingIntervalMinutes] = strconv.Itoa(*req.IntervalMinutes)
	}
	if req.OverlapSeconds != nil {
		if *req.OverlapSeconds < 0 || *req.OverlapSeconds > 3600 {
			a.writeError(w, r, errBadRequest("overlap_seconds 需要在 0 到 3600 之间"))
			return
		}
		values[storeSettingOverlapSeconds] = strconv.Itoa(*req.OverlapSeconds)
	}
	if len(values) == 0 {
		a.writeError(w, r, errBadRequest("没有需要修改的配置"))
		return
	}
	updater := actor.User.ID
	if err := a.store.SaveSettings(r.Context(), values, &updater, a.now()); err != nil {
		a.writeError(w, r, err)
		return
	}
	settings, err := a.store.GetSettings(r.Context())
	if err != nil {
		a.writeError(w, r, err)
		return
	}
	a.audit(r.Context(), actor, "settings.update", "settings", "", values)
	a.writeJSON(w, http.StatusOK, protocol.SettingsResponse{Settings: settings})
}

const (
	storeSettingWindowDays      = "sync_window_days"
	storeSettingMaxCommits      = "sync_max_commits"
	storeSettingIntervalMinutes = "sync_interval_minutes"
	storeSettingOverlapSeconds  = "sync_overlap_seconds"
)
