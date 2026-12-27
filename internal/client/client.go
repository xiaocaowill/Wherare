package client

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"wherare/internal/buildinfo"
	"wherare/internal/netcfg"
	"wherare/internal/protocol"
)

type APIError struct {
	StatusCode     int
	Code           string
	Message        string
	CurrentVersion int
}

func (e *APIError) Error() string {
	if e.Message != "" {
		return e.Message
	}
	return fmt.Sprintf("server returned HTTP %d", e.StatusCode)
}

type Client struct {
	baseURL *url.URL
	token   string
	http    *http.Client
}

func New(baseURL string, caPEM []byte, token string) (*Client, error) {
	u, err := url.Parse(strings.TrimRight(baseURL, "/"))
	if err != nil || u.Scheme == "" || u.Host == "" {
		return nil, errors.New("invalid server URL")
	}
	if u.Scheme != "https" {
		return nil, errors.New("服务器地址必须使用 https://")
	}
	pool, err := netcfg.CAPoolFromPEM(caPEM)
	if err != nil {
		return nil, err
	}
	host := u.Hostname()
	transport := &http.Transport{
		Proxy: http.ProxyFromEnvironment,
		DialContext: (&net.Dialer{
			Timeout:   10 * time.Second,
			KeepAlive: 30 * time.Second,
		}).DialContext,
		TLSClientConfig: &tls.Config{
			RootCAs:    pool,
			ServerName: host,
			MinVersion: tls.VersionTLS12,
		},
		TLSHandshakeTimeout:   10 * time.Second,
		ResponseHeaderTimeout: 60 * time.Second,
		IdleConnTimeout:       90 * time.Second,
	}
	return &Client{
		baseURL: u,
		token:   strings.TrimSpace(token),
		http: &http.Client{
			Transport: transport,
			Timeout:   90 * time.Second,
			CheckRedirect: func(req *http.Request, via []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
	}, nil
}

func (c *Client) Do(ctx context.Context, method, path string, query url.Values, body, out any) error {
	target := *c.baseURL
	target.Path = strings.TrimRight(c.baseURL.Path, "/") + path
	target.RawQuery = query.Encode()
	var reader io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return err
		}
		reader = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, target.String(), reader)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "wherare/"+buildinfo.Version)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if c.token != "" {
		req.Header.Set("Authorization", "Bearer "+c.token)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return fmt.Errorf("连接服务器失败: %w", err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return fmt.Errorf("读取服务器响应失败: %w", err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		var envelope protocol.ErrorEnvelope
		if json.Unmarshal(raw, &envelope) == nil && envelope.Error.Code != "" {
			return &APIError{
				StatusCode: resp.StatusCode, Code: envelope.Error.Code,
				Message: envelope.Error.Message, CurrentVersion: envelope.Error.CurrentVersion,
			}
		}
		msg := strings.TrimSpace(string(raw))
		if len(msg) > 300 {
			msg = msg[:300]
		}
		return &APIError{StatusCode: resp.StatusCode, Message: msg}
	}
	if out == nil || resp.StatusCode == http.StatusNoContent || len(raw) == 0 {
		return nil
	}
	if err := json.Unmarshal(raw, out); err != nil {
		return fmt.Errorf("解析服务器响应失败: %w", err)
	}
	return nil
}

func (c *Client) Health(ctx context.Context) (protocol.Health, error) {
	var out protocol.Health
	err := c.Do(ctx, http.MethodGet, "/api/v1/health", nil, nil, &out)
	return out, err
}

func (c *Client) Login(ctx context.Context, username, password string) (protocol.AuthResponse, error) {
	var out protocol.AuthResponse
	err := c.Do(ctx, http.MethodPost, "/api/v1/auth/login", nil,
		protocol.LoginRequest{Username: username, Password: password}, &out)
	return out, err
}

func (c *Client) Register(ctx context.Context, req protocol.RegisterRequest) (protocol.AuthResponse, error) {
	var out protocol.AuthResponse
	err := c.Do(ctx, http.MethodPost, "/api/v1/auth/register", nil, req, &out)
	return out, err
}

func (c *Client) Logout(ctx context.Context) error {
	return c.Do(ctx, http.MethodPost, "/api/v1/auth/logout", nil, nil, nil)
}

func (c *Client) Me(ctx context.Context) (protocol.MeResponse, error) {
	var out protocol.MeResponse
	err := c.Do(ctx, http.MethodGet, "/api/v1/me", nil, nil, &out)
	return out, err
}

func (c *Client) ChangePassword(ctx context.Context, oldPassword, newPassword string) error {
	return c.Do(ctx, http.MethodPost, "/api/v1/me/password", nil,
		protocol.ChangePasswordRequest{OldPassword: oldPassword, NewPassword: newPassword}, nil)
}

func (c *Client) Members(ctx context.Context) ([]protocol.Member, error) {
	var out protocol.MemberList
	err := c.Do(ctx, http.MethodGet, "/api/v1/members", nil, nil, &out)
	return out.Members, err
}

func (c *Client) UpdateMemberRole(ctx context.Context, userID int64, role string) error {
	return c.Do(ctx, http.MethodPatch, fmt.Sprintf("/api/v1/members/%d", userID), nil,
		protocol.UpdateMemberRequest{Role: role}, nil)
}

func (c *Client) Invites(ctx context.Context) ([]protocol.Invite, error) {
	var out protocol.InviteList
	err := c.Do(ctx, http.MethodGet, "/api/v1/invites", nil, nil, &out)
	return out.Invites, err
}

func (c *Client) CreateInvite(ctx context.Context, expiresInSeconds int64, maxUses int) (protocol.Invite, error) {
	var out protocol.Invite
	err := c.Do(ctx, http.MethodPost, "/api/v1/invites", nil,
		protocol.CreateInviteRequest{ExpiresInSeconds: expiresInSeconds, MaxUses: maxUses}, &out)
	return out, err
}

func (c *Client) RevokeInvite(ctx context.Context, id string) error {
	return c.Do(ctx, http.MethodDelete, "/api/v1/invites/"+url.PathEscape(id), nil, nil, nil)
}

func (c *Client) Repos(ctx context.Context) ([]protocol.Repo, error) {
	var out protocol.RepoList
	err := c.Do(ctx, http.MethodGet, "/api/v1/repos", nil, nil, &out)
	return out.Repos, err
}

func (c *Client) Repo(ctx context.Context, id int64) (protocol.Repo, error) {
	var out protocol.Repo
	err := c.Do(ctx, http.MethodGet, fmt.Sprintf("/api/v1/repos/%d", id), nil, nil, &out)
	return out, err
}

func (c *Client) AddRepo(ctx context.Context, req protocol.AddRepoRequest) (protocol.Repo, error) {
	var out protocol.Repo
	err := c.Do(ctx, http.MethodPost, "/api/v1/repos", nil, req, &out)
	return out, err
}

func (c *Client) UpdateRepo(ctx context.Context, id int64, req protocol.UpdateRepoRequest) (protocol.Repo, error) {
	var out protocol.Repo
	err := c.Do(ctx, http.MethodPatch, fmt.Sprintf("/api/v1/repos/%d", id), nil, req, &out)
	return out, err
}

func (c *Client) DeleteRepo(ctx context.Context, id int64) error {
	return c.Do(ctx, http.MethodDelete, fmt.Sprintf("/api/v1/repos/%d", id), nil, nil, nil)
}

func (c *Client) Branches(ctx context.Context, repoID int64) ([]protocol.Branch, error) {
	var out protocol.BranchList
	err := c.Do(ctx, http.MethodGet, fmt.Sprintf("/api/v1/repos/%d/branches", repoID), nil, nil, &out)
	return out.Branches, err
}

func (c *Client) TriggerSyncRepo(ctx context.Context, repoID int64, req protocol.SyncTriggerRequest) (protocol.SyncRun, error) {
	var out protocol.SyncRun
	err := c.Do(ctx, http.MethodPost, fmt.Sprintf("/api/v1/repos/%d/sync", repoID), nil, req, &out)
	return out, err
}

func (c *Client) TriggerSync(ctx context.Context, req protocol.SyncTriggerRequest) (protocol.SyncRun, error) {
	var out protocol.SyncRun
	err := c.Do(ctx, http.MethodPost, "/api/v1/sync", nil, req, &out)
	return out, err
}

func (c *Client) SyncRun(ctx context.Context, id string) (protocol.SyncRun, error) {
	var out protocol.SyncRun
	err := c.Do(ctx, http.MethodGet, "/api/v1/sync/runs/"+url.PathEscape(id), nil, nil, &out)
	return out, err
}

func (c *Client) SyncStatus(ctx context.Context) (protocol.SyncStatus, error) {
	var out protocol.SyncStatus
	err := c.Do(ctx, http.MethodGet, "/api/v1/sync/status", nil, nil, &out)
	return out, err
}

func (c *Client) Commits(ctx context.Context, query url.Values) (protocol.CommitList, error) {
	var out protocol.CommitList
	err := c.Do(ctx, http.MethodGet, "/api/v1/commits", query, nil, &out)
	return out, err
}

func (c *Client) Items(ctx context.Context, query url.Values) (protocol.WorkItemList, error) {
	var out protocol.WorkItemList
	err := c.Do(ctx, http.MethodGet, "/api/v1/items", query, nil, &out)
	return out, err
}

func (c *Client) CreateItem(ctx context.Context, req protocol.CreateWorkItemRequest) (protocol.WorkItem, error) {
	var out protocol.WorkItem
	err := c.Do(ctx, http.MethodPost, "/api/v1/items", nil, req, &out)
	return out, err
}

func (c *Client) Item(ctx context.Context, id int64) (protocol.WorkItem, error) {
	var out protocol.WorkItem
	err := c.Do(ctx, http.MethodGet, fmt.Sprintf("/api/v1/items/%d", id), nil, nil, &out)
	return out, err
}

func (c *Client) UpdateItem(ctx context.Context, id int64, req protocol.UpdateWorkItemRequest) (protocol.WorkItem, error) {
	var out protocol.WorkItem
	err := c.Do(ctx, http.MethodPatch, fmt.Sprintf("/api/v1/items/%d", id), nil, req, &out)
	return out, err
}

func (c *Client) ItemHistory(ctx context.Context, id int64) ([]protocol.WorkItemHistory, error) {
	var out protocol.WorkItemHistoryList
	err := c.Do(ctx, http.MethodGet, fmt.Sprintf("/api/v1/items/%d/history", id), nil, nil, &out)
	return out.History, err
}

func (c *Client) Audit(ctx context.Context, query url.Values) (protocol.AuditList, error) {
	var out protocol.AuditList
	err := c.Do(ctx, http.MethodGet, "/api/v1/audit", query, nil, &out)
	return out, err
}

func (c *Client) Settings(ctx context.Context) (protocol.SyncSettings, error) {
	var out protocol.SettingsResponse
	err := c.Do(ctx, http.MethodGet, "/api/v1/settings", nil, nil, &out)
	return out.Settings, err
}

func (c *Client) UpdateSettings(ctx context.Context, req protocol.UpdateSettingsRequest) (protocol.SyncSettings, error) {
	var out protocol.SettingsResponse
	err := c.Do(ctx, http.MethodPatch, "/api/v1/settings", nil, req, &out)
	return out.Settings, err
}
