package github

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"wherare/internal/buildinfo"
)

const (
	DefaultBaseURL = "https://api.github.com"
	APIVersion     = "2022-11-28"
	perPage        = 100
	maxBodyBytes   = 2 << 20
)

type RateInfo struct {
	Limit      int
	Remaining  int
	ResetAt    time.Time
	RetryAfter time.Duration
}

type RateLimitError struct {
	ResetAt    time.Time
	RetryAfter time.Duration
	Message    string
}

func (e *RateLimitError) Error() string {
	if e.Message != "" {
		return e.Message
	}
	if !e.ResetAt.IsZero() {
		return fmt.Sprintf("GitHub API rate limit exceeded; resets at %s", e.ResetAt.Format(time.RFC3339))
	}
	if e.RetryAfter > 0 {
		return fmt.Sprintf("GitHub API rate limit exceeded; retry after %s", e.RetryAfter)
	}
	return "GitHub API rate limit exceeded"
}

type HTTPError struct {
	StatusCode int
	Message    string
}

func (e *HTTPError) Error() string {
	if e.Message != "" {
		return fmt.Sprintf("GitHub API returned HTTP %d: %s", e.StatusCode, e.Message)
	}
	return fmt.Sprintf("GitHub API returned HTTP %d", e.StatusCode)
}

type RepoInfo struct {
	FullName      string `json:"full_name"`
	DefaultBranch string `json:"default_branch"`
	Private       bool   `json:"private"`
}

type BranchInfo struct {
	Name string `json:"name"`
	SHA  string `json:"sha"`
}

type CommitInfo struct {
	SHA            string
	AuthorName     string
	AuthorEmail    string
	CommitterName  string
	CommitterEmail string
	CommittedAt    time.Time
	Message        string
	Summary        string
	HTMLURL        string
}

type Client struct {
	baseURL   *url.URL
	token     string
	userAgent string
	http      *http.Client
}

func New(token, baseURL, userAgent string) (*Client, error) {
	if baseURL == "" {
		baseURL = DefaultBaseURL
	}
	u, err := url.Parse(strings.TrimRight(baseURL, "/"))
	if err != nil || u.Scheme == "" || u.Host == "" {
		return nil, fmt.Errorf("invalid GitHub API base URL")
	}
	if userAgent == "" {
		userAgent = "wherare/" + buildinfo.Version
	}
	return &Client{
		baseURL:   u,
		token:     strings.TrimSpace(token),
		userAgent: userAgent,
		http: &http.Client{
			Timeout: 45 * time.Second,
			CheckRedirect: func(req *http.Request, via []*http.Request) error {
				if len(via) >= 5 {
					return errors.New("too many redirects")
				}
				if req.URL.Host != u.Host || req.URL.Scheme != u.Scheme {
					return errors.New("refusing cross-host redirect")
				}
				return nil
			},
		},
	}, nil
}

func (c *Client) HasToken() bool { return c.token != "" }

func (c *Client) Mode() string {
	if c.token != "" {
		return "token"
	}
	return "anonymous"
}

func (c *Client) repoPath(fullName string) (string, error) {
	parts := strings.Split(fullName, "/")
	if len(parts) != 2 || parts[0] == "" || parts[1] == "" {
		return "", fmt.Errorf("invalid repository name %q; expected owner/repo", fullName)
	}
	return "/repos/" + url.PathEscape(parts[0]) + "/" + url.PathEscape(parts[1]), nil
}

func (c *Client) endpoint(path string) string {
	base := *c.baseURL
	rel, err := url.Parse(path)
	if err != nil {
		return ""
	}
	base.Path = strings.TrimRight(base.Path, "/") + rel.Path
	base.RawQuery = rel.RawQuery
	return base.String()
}

func (c *Client) do(ctx context.Context, rawURL string, out any) (RateInfo, string, error) {
	u, err := url.Parse(rawURL)
	if err != nil {
		return RateInfo{}, "", fmt.Errorf("invalid request URL: %w", err)
	}
	if u.Scheme != c.baseURL.Scheme || u.Host != c.baseURL.Host {
		return RateInfo{}, "", errors.New("GitHub pagination link points to a different host")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return RateInfo{}, "", err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", APIVersion)
	req.Header.Set("User-Agent", c.userAgent)
	if c.token != "" {
		req.Header.Set("Authorization", "Bearer "+c.token)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return RateInfo{}, "", fmt.Errorf("GitHub request failed: %w", err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxBodyBytes+1))
	if err != nil {
		return RateInfo{}, "", fmt.Errorf("read GitHub response: %w", err)
	}
	if len(body) > maxBodyBytes {
		return RateInfo{}, "", errors.New("GitHub response is too large")
	}
	rate := parseRateInfo(resp.Header, time.Now())
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		msg := githubErrorMessage(body)
		if resp.StatusCode == http.StatusForbidden || resp.StatusCode == http.StatusTooManyRequests {
			if rate.Remaining == 0 || rate.RetryAfter > 0 {
				return rate, "", &RateLimitError{ResetAt: rate.ResetAt, RetryAfter: rate.RetryAfter, Message: msg}
			}
		}
		return rate, "", &HTTPError{StatusCode: resp.StatusCode, Message: msg}
	}
	if out != nil && len(body) > 0 {
		if err := json.Unmarshal(body, out); err != nil {
			return rate, "", fmt.Errorf("decode GitHub response: %w", err)
		}
	}
	return rate, nextLink(resp.Header.Get("Link"), c.baseURL), nil
}

func githubErrorMessage(body []byte) string {
	var payload struct {
		Message string `json:"message"`
	}
	if json.Unmarshal(body, &payload) == nil && payload.Message != "" {
		return payload.Message
	}
	text := strings.TrimSpace(string(body))
	if len(text) > 300 {
		text = text[:300]
	}
	return text
}

func parseRateInfo(h http.Header, now time.Time) RateInfo {
	var r RateInfo
	r.Limit, _ = strconv.Atoi(h.Get("X-RateLimit-Limit"))
	r.Remaining, _ = strconv.Atoi(h.Get("X-RateLimit-Remaining"))
	if reset, err := strconv.ParseInt(h.Get("X-RateLimit-Reset"), 10, 64); err == nil && reset > 0 {
		r.ResetAt = time.Unix(reset, 0).UTC()
	}
	if retry, err := strconv.Atoi(h.Get("Retry-After")); err == nil && retry > 0 {
		r.RetryAfter = time.Duration(retry) * time.Second
	} else if t, err := http.ParseTime(h.Get("Retry-After")); err == nil {
		r.RetryAfter = time.Until(t)
		if r.RetryAfter < 0 {
			r.RetryAfter = 0
		}
	}
	_ = now
	return r
}

// nextLink extracts rel="next". The client only accepts links on the configured
// API host, which is enforced again in do().
func nextLink(header string, base *url.URL) string {
	for _, part := range strings.Split(header, ",") {
		sections := strings.Split(strings.TrimSpace(part), ";")
		if len(sections) < 2 {
			continue
		}
		raw := strings.TrimSpace(sections[0])
		if !strings.HasPrefix(raw, "<") || !strings.HasSuffix(raw, ">") {
			continue
		}
		relNext := false
		for _, attr := range sections[1:] {
			attr = strings.TrimSpace(attr)
			if attr == `rel="next"` || attr == "rel=next" {
				relNext = true
			}
		}
		if !relNext {
			continue
		}
		link := strings.TrimSuffix(strings.TrimPrefix(raw, "<"), ">")
		u, err := url.Parse(link)
		if err != nil {
			return ""
		}
		if !u.IsAbs() {
			u = base.ResolveReference(u)
		}
		return u.String()
	}
	return ""
}

func (c *Client) GetRepo(ctx context.Context, fullName string) (RepoInfo, RateInfo, error) {
	path, err := c.repoPath(fullName)
	if err != nil {
		return RepoInfo{}, RateInfo{}, err
	}
	var info RepoInfo
	rate, _, err := c.do(ctx, c.endpoint(path), &info)
	if err != nil {
		return RepoInfo{}, rate, err
	}
	if info.FullName == "" {
		info.FullName = fullName
	}
	return info, rate, nil
}

func (c *Client) ListBranches(ctx context.Context, fullName, pageURL string) ([]BranchInfo, string, RateInfo, error) {
	if pageURL == "" {
		path, err := c.repoPath(fullName)
		if err != nil {
			return nil, "", RateInfo{}, err
		}
		pageURL = c.endpoint(path + "/branches?per_page=" + strconv.Itoa(perPage))
	}
	var payload []struct {
		Name   string `json:"name"`
		Commit struct {
			SHA string `json:"sha"`
		} `json:"commit"`
	}
	rate, next, err := c.do(ctx, pageURL, &payload)
	if err != nil {
		return nil, "", rate, err
	}
	out := make([]BranchInfo, 0, len(payload))
	for _, b := range payload {
		out = append(out, BranchInfo{Name: b.Name, SHA: b.Commit.SHA})
	}
	return out, next, rate, nil
}

func (c *Client) ListCommits(ctx context.Context, fullName, branch string, since, until *time.Time, pageURL string) ([]CommitInfo, string, RateInfo, error) {
	if pageURL == "" {
		path, err := c.repoPath(fullName)
		if err != nil {
			return nil, "", RateInfo{}, err
		}
		q := url.Values{}
		q.Set("sha", branch)
		q.Set("per_page", strconv.Itoa(perPage))
		if since != nil {
			q.Set("since", since.UTC().Format(time.RFC3339))
		}
		if until != nil {
			q.Set("until", until.UTC().Format(time.RFC3339))
		}
		pageURL = c.endpoint(path + "/commits?" + q.Encode())
	}
	var payload []struct {
		SHA     string `json:"sha"`
		HTMLURL string `json:"html_url"`
		Commit  struct {
			Author struct {
				Name  string    `json:"name"`
				Email string    `json:"email"`
				Date  time.Time `json:"date"`
			} `json:"author"`
			Committer struct {
				Name  string    `json:"name"`
				Email string    `json:"email"`
				Date  time.Time `json:"date"`
			} `json:"committer"`
			Message string `json:"message"`
		} `json:"commit"`
	}
	rate, next, err := c.do(ctx, pageURL, &payload)
	if err != nil {
		return nil, "", rate, err
	}
	out := make([]CommitInfo, 0, len(payload))
	for _, raw := range payload {
		summary := raw.Commit.Message
		if i := strings.IndexByte(summary, '\n'); i >= 0 {
			summary = summary[:i]
		}
		summary = strings.TrimSpace(summary)
		committed := raw.Commit.Author.Date
		if committed.IsZero() {
			committed = raw.Commit.Committer.Date
		}
		out = append(out, CommitInfo{
			SHA:            raw.SHA,
			AuthorName:     raw.Commit.Author.Name,
			AuthorEmail:    raw.Commit.Author.Email,
			CommitterName:  raw.Commit.Committer.Name,
			CommitterEmail: raw.Commit.Committer.Email,
			CommittedAt:    committed,
			Message:        raw.Commit.Message,
			Summary:        summary,
			HTMLURL:        raw.HTMLURL,
		})
	}
	return out, next, rate, nil
}
