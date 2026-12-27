package server

import (
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"wherare/internal/protocol"
	"wherare/internal/store"
)

func (a *App) handleListItems(w http.ResponseWriter, r *http.Request, actor Actor) {
	q := r.URL.Query()
	filter := store.WorkItemFilter{
		GroupID:  actor.Group.ID,
		Kind:     q.Get("kind"),
		Status:   q.Get("status"),
		Priority: q.Get("priority"),
		Query:    q.Get("q"),
		Limit:    50,
	}
	if filter.Kind != "" && !validKind(filter.Kind) {
		a.writeError(w, r, errBadRequest("kind 只能是 direction、bug 或 memo"))
		return
	}
	if filter.Status != "" {
		if filter.Kind != "" && !validateStatus(filter.Kind, filter.Status) {
			a.writeError(w, r, errBadRequest("status 与该类型不匹配"))
			return
		}
	}
	if filter.Priority != "" && !validatePriority(filter.Priority) {
		a.writeError(w, r, errBadRequest("priority 只能是 low、normal、high 或 urgent"))
		return
	}
	if raw := q.Get("assignee_id"); raw != "" {
		id, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || id <= 0 {
			a.writeError(w, r, errBadRequest("assignee_id 必须是正整数"))
			return
		}
		filter.AssigneeID = &id
	}
	if q.Get("mine") == "1" || strings.EqualFold(q.Get("mine"), "true") {
		id := actor.User.ID
		filter.AssigneeID = &id
	}
	if raw := q.Get("created_by_id"); raw != "" {
		id, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || id <= 0 {
			a.writeError(w, r, errBadRequest("created_by_id 必须是正整数"))
			return
		}
		filter.CreatedBy = &id
	}
	if raw := q.Get("limit"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n <= 0 || n > 500 {
			a.writeError(w, r, errBadRequest("limit 需要在 1 到 500 之间"))
			return
		}
		filter.Limit = n
	}
	if raw := q.Get("cursor"); raw != "" {
		id, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || id <= 0 {
			a.writeError(w, r, errBadRequest("cursor 无效"))
			return
		}
		filter.Cursor = id
	}
	items, next, err := a.store.ListWorkItems(r.Context(), filter)
	if err != nil {
		a.writeError(w, r, err)
		return
	}
	a.writeJSON(w, http.StatusOK, protocol.WorkItemList{Items: items, NextCursor: next})
}

func (a *App) handleCreateItem(w http.ResponseWriter, r *http.Request, actor Actor) {
	var req protocol.CreateWorkItemRequest
	if err := decodeJSON(w, r, &req); err != nil {
		a.writeError(w, r, err)
		return
	}
	req.Kind = strings.TrimSpace(req.Kind)
	if !validKind(req.Kind) {
		a.writeError(w, r, errBadRequest("kind 只能是 direction、bug 或 memo"))
		return
	}
	if req.Kind == protocol.KindDirection && !a.isLeaderOrAdmin(actor) {
		a.writeError(w, r, errForbidden("只有组长或管理员可以发布工作方向"))
		return
	}
	title, err := validateTitle(req.Title)
	if err != nil {
		a.writeError(w, r, err)
		return
	}
	if err := validateBody(req.BodyMD); err != nil {
		a.writeError(w, r, err)
		return
	}
	status := strings.TrimSpace(req.Status)
	priority := strings.TrimSpace(req.Priority)
	if !a.isLeaderOrAdmin(actor) {
		if status != "" || priority != "" || req.AssigneeUserID != nil {
			a.writeError(w, r, errForbidden("组员创建条目时不能设置状态、优先级或负责人"))
			return
		}
	}
	if status == "" {
		status = defaultStatus(req.Kind)
	}
	if !validateStatus(req.Kind, status) {
		a.writeError(w, r, errBadRequest("status 与该类型不匹配"))
		return
	}
	if priority == "" {
		priority = protocol.PriorityNormal
	}
	if !validatePriority(priority) {
		a.writeError(w, r, errBadRequest("priority 只能是 low、normal、high 或 urgent"))
		return
	}
	if err := a.checkAssignee(r.Context(), req.AssigneeUserID); err != nil {
		a.writeError(w, r, err)
		return
	}
	item, err := a.store.CreateWorkItem(r.Context(), actor.Group.ID, req.Kind, title, req.BodyMD,
		status, priority, req.AssigneeUserID, actor.User.ID, a.now())
	if err != nil {
		a.writeError(w, r, err)
		return
	}
	a.audit(r.Context(), actor, "item.create", "work_item", fmt.Sprintf("%d", item.ID),
		map[string]any{"kind": item.Kind, "title": item.Title, "status": item.Status})
	a.writeJSON(w, http.StatusCreated, item)
}

func (a *App) handleGetItem(w http.ResponseWriter, r *http.Request, actor Actor) {
	id, err := parsePathID(r)
	if err != nil {
		a.writeError(w, r, err)
		return
	}
	item, err := a.store.GetWorkItem(r.Context(), id)
	if err != nil {
		a.writeError(w, r, err)
		return
	}
	a.writeJSON(w, http.StatusOK, item)
}

func (a *App) handleUpdateItem(w http.ResponseWriter, r *http.Request, actor Actor) {
	id, err := parsePathID(r)
	if err != nil {
		a.writeError(w, r, err)
		return
	}
	var req protocol.UpdateWorkItemRequest
	if err := decodeJSON(w, r, &req); err != nil {
		a.writeError(w, r, err)
		return
	}
	if req.Version <= 0 {
		a.writeError(w, r, errBadRequest("必须提供当前版本号 version"))
		return
	}
	current, err := a.store.GetWorkItem(r.Context(), id)
	if err != nil {
		a.writeError(w, r, err)
		return
	}
	if !a.isLeaderOrAdmin(actor) {
		if current.Kind == protocol.KindDirection {
			a.writeError(w, r, errForbidden("组员不能修改工作方向"))
			return
		}
		if current.CreatedBy != actor.User.Username {
			a.writeError(w, r, errForbidden("组员只能修改自己提交的 bug 或意见"))
			return
		}
		if req.Status != nil || req.Priority != nil || req.AssigneeUserID != nil || req.ClearAssignee {
			a.writeError(w, r, errForbidden("组员不能修改状态、优先级或负责人"))
			return
		}
	}
	changed := req.Title != nil || req.BodyMD != nil || req.Status != nil ||
		req.Priority != nil || req.AssigneeUserID != nil || req.ClearAssignee
	if !changed {
		a.writeError(w, r, errBadRequest("没有需要修改的字段"))
		return
	}
	if req.ClearAssignee && req.AssigneeUserID != nil {
		a.writeError(w, r, errBadRequest("assignee_user_id 和 clear_assignee 不能同时设置"))
		return
	}
	title := current.Title
	if req.Title != nil {
		title, err = validateTitle(*req.Title)
		if err != nil {
			a.writeError(w, r, err)
			return
		}
	}
	body := current.BodyMD
	if req.BodyMD != nil {
		if err := validateBody(*req.BodyMD); err != nil {
			a.writeError(w, r, err)
			return
		}
		body = *req.BodyMD
	}
	status := current.Status
	if req.Status != nil {
		status = strings.TrimSpace(*req.Status)
		if !validateStatus(current.Kind, status) {
			a.writeError(w, r, errBadRequest("status 与该类型不匹配"))
			return
		}
	}
	priority := current.Priority
	if req.Priority != nil {
		priority = strings.TrimSpace(*req.Priority)
		if !validatePriority(priority) {
			a.writeError(w, r, errBadRequest("priority 只能是 low、normal、high 或 urgent"))
			return
		}
	}
	assignee := current.AssigneeUserID
	if req.ClearAssignee {
		assignee = nil
	} else if req.AssigneeUserID != nil {
		if err := a.checkAssignee(r.Context(), req.AssigneeUserID); err != nil {
			a.writeError(w, r, err)
			return
		}
		assignee = req.AssigneeUserID
	}
	item, err := a.store.UpdateWorkItemCAS(r.Context(), id, req.Version, title, body,
		status, priority, assignee, actor.User.ID, a.now())
	if err != nil {
		if errors.Is(err, store.ErrConflict) {
			latest, getErr := a.store.GetWorkItem(r.Context(), id)
			if getErr == nil {
				a.writeError(w, r, &apiError{Status: http.StatusConflict,
					Code: protocol.CodeConflict, Message: "工作项已被其他人修改，请刷新后重试",
					CurrentVersion: latest.Version})
				return
			}
		}
		a.writeError(w, r, err)
		return
	}
	a.audit(r.Context(), actor, "item.update", "work_item", fmt.Sprintf("%d", id),
		map[string]any{"version": item.Version, "title": item.Title, "status": item.Status,
			"priority": item.Priority})
	a.writeJSON(w, http.StatusOK, item)
}

func (a *App) handleItemHistory(w http.ResponseWriter, r *http.Request, actor Actor) {
	id, err := parsePathID(r)
	if err != nil {
		a.writeError(w, r, err)
		return
	}
	if _, err := a.store.GetWorkItem(r.Context(), id); err != nil {
		a.writeError(w, r, err)
		return
	}
	history, err := a.store.ListWorkItemHistory(r.Context(), id)
	if err != nil {
		a.writeError(w, r, err)
		return
	}
	a.writeJSON(w, http.StatusOK, protocol.WorkItemHistoryList{History: history})
}
