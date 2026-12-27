package github

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

func TestGetRepoHeadersAndAuthentication(t *testing.T) {
	var auth, agent, apiVersion string
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/repos/org/app" {
			t.Errorf("path = %q", r.URL.Path)
		}
		auth = r.Header.Get("Authorization")
		agent = r.Header.Get("User-Agent")
		apiVersion = r.Header.Get("X-GitHub-Api-Version")
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"full_name":"org/app","default_branch":"main","private":false}`))
	}))
	defer ts.Close()
	cl, err := New("secret-token", ts.URL, "wherare/test")
	if err != nil {
		t.Fatal(err)
	}
	info, _, err := cl.GetRepo(context.Background(), "org/app")
	if err != nil {
		t.Fatal(err)
	}
	if info.FullName != "org/app" || info.DefaultBranch != "main" || info.Private {
		t.Fatalf("unexpected info: %+v", info)
	}
	if auth != "Bearer secret-token" {
		t.Fatalf("Authorization = %q", auth)
	}
	if agent != "wherare/test" || apiVersion != APIVersion {
		t.Fatalf("headers: agent=%q api=%q", agent, apiVersion)
	}
	if !cl.HasToken() || cl.Mode() != "token" {
		t.Fatal("client should report token mode")
	}
}

func TestAnonymousMode(t *testing.T) {
	var auth string
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth = r.Header.Get("Authorization")
		_, _ = w.Write([]byte(`{"full_name":"org/app","default_branch":"main","private":false}`))
	}))
	defer ts.Close()
	cl, err := New("", ts.URL, "")
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := cl.GetRepo(context.Background(), "org/app"); err != nil {
		t.Fatal(err)
	}
	if auth != "" || cl.HasToken() || cl.Mode() != "anonymous" {
		t.Fatalf("anonymous mode wrong: auth=%q mode=%q", auth, cl.Mode())
	}
}

func TestBaseURLPathAndInvalidURL(t *testing.T) {
	var gotPath string
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		_, _ = w.Write([]byte(`{"full_name":"org/app","default_branch":"main","private":false}`))
	}))
	defer ts.Close()
	cl, err := New("", ts.URL+"/api/v3", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := cl.GetRepo(context.Background(), "org/app"); err != nil {
		t.Fatal(err)
	}
	if gotPath != "/api/v3/repos/org/app" {
		t.Fatalf("path = %q", gotPath)
	}
	if _, err := New("", "not a url", ""); err == nil {
		t.Fatal("expected invalid base URL error")
	}
}

func TestBranchPagination(t *testing.T) {
	var ts *httptest.Server
	ts = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/repos/org/app/branches" {
			t.Errorf("path = %q", r.URL.Path)
		}
		if r.URL.Query().Get("per_page") != "100" {
			t.Errorf("per_page = %q", r.URL.Query().Get("per_page"))
		}
		page := r.URL.Query().Get("page")
		if page == "" {
			w.Header().Set("Link", fmt.Sprintf(`<%s/repos/org/app/branches?page=2&per_page=100>; rel="next"`, ts.URL))
			_, _ = w.Write([]byte(`[{"name":"main","commit":{"sha":"main-sha"}}]`))
			return
		}
		_, _ = w.Write([]byte(`[{"name":"dev","commit":{"sha":"dev-sha"}}]`))
	}))
	defer ts.Close()
	cl, err := New("", ts.URL, "test")
	if err != nil {
		t.Fatal(err)
	}
	first, next, _, err := cl.ListBranches(context.Background(), "org/app", "")
	if err != nil {
		t.Fatal(err)
	}
	if len(first) != 1 || first[0].Name != "main" || next == "" {
		t.Fatalf("first page: %+v next=%q", first, next)
	}
	second, next2, _, err := cl.ListBranches(context.Background(), "org/app", next)
	if err != nil {
		t.Fatal(err)
	}
	if len(second) != 1 || second[0].Name != "dev" || next2 != "" {
		t.Fatalf("second page: %+v next=%q", second, next2)
	}
}

func TestCrossHostPaginationRejected(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Link", `<https://example.invalid/steal?page=2>; rel="next"`)
		_, _ = w.Write([]byte(`[{"name":"main","commit":{"sha":"x"}}]`))
	}))
	defer ts.Close()
	cl, err := New("", ts.URL, "test")
	if err != nil {
		t.Fatal(err)
	}
	_, next, _, err := cl.ListBranches(context.Background(), "org/app", "")
	if err != nil {
		t.Fatal(err)
	}
	if next == "" {
		t.Fatal("expected next link to be returned")
	}
	if _, _, _, err := cl.ListBranches(context.Background(), "org/app", next); err == nil {
		t.Fatal("cross-host pagination should be rejected")
	}
}

func TestRateLimitAndHTTPErrors(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.Contains(r.URL.Path, "/forbidden/"):
			w.Header().Set("X-RateLimit-Limit", "60")
			w.Header().Set("X-RateLimit-Remaining", "0")
			w.Header().Set("X-RateLimit-Reset", fmt.Sprintf("%d", time.Now().Add(time.Hour).Unix()))
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"message":"API rate limit exceeded"}`))
		case strings.Contains(r.URL.Path, "/retry/"):
			w.Header().Set("Retry-After", "30")
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = w.Write([]byte(`{"message":"slow down"}`))
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"message":"Not Found"}`))
		}
	}))
	defer ts.Close()
	cl, err := New("", ts.URL, "test")
	if err != nil {
		t.Fatal(err)
	}
	_, _, err = cl.GetRepo(context.Background(), "forbidden/app")
	var rateErr *RateLimitError
	if !errors.As(err, &rateErr) {
		t.Fatalf("expected rate limit error, got %v", err)
	}
	if rateErr.ResetAt.IsZero() {
		t.Fatal("reset time missing")
	}
	_, _, err = cl.GetRepo(context.Background(), "retry/app")
	if !errors.As(err, &rateErr) || rateErr.RetryAfter != 30*time.Second {
		t.Fatalf("retry-after error: %v", err)
	}
	_, _, err = cl.GetRepo(context.Background(), "missing/app")
	var httpErr *HTTPError
	if !errors.As(err, &httpErr) || httpErr.StatusCode != http.StatusNotFound {
		t.Fatalf("expected 404 HTTPError, got %v", err)
	}
}

func TestListCommitsRequestAndParsing(t *testing.T) {
	var query string
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/repos/org/app/commits" {
			t.Errorf("path = %q", r.URL.Path)
		}
		query = r.URL.RawQuery
		_, _ = w.Write([]byte(`[
		  {"sha":"abc","html_url":"https://github.com/org/app/commit/abc",
		   "commit":{"author":{"name":"Alice","email":"alice@example.com","date":"2026-01-02T03:04:05Z"},
		             "committer":{"name":"Bob","email":"bob@example.com","date":"2026-01-02T04:05:06Z"},
		             "message":"subject line\n\nbody text"}}
		]`))
	}))
	defer ts.Close()
	cl, err := New("", ts.URL, "test")
	if err != nil {
		t.Fatal(err)
	}
	since := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	until := time.Date(2026, 1, 3, 0, 0, 0, 0, time.UTC)
	commits, next, _, err := cl.ListCommits(context.Background(), "org/app", "dev", &since, &until, "")
	if err != nil {
		t.Fatal(err)
	}
	if next != "" || len(commits) != 1 {
		t.Fatalf("unexpected response: %+v next=%q", commits, next)
	}
	c := commits[0]
	if c.SHA != "abc" || c.AuthorName != "Alice" || c.CommitterName != "Bob" ||
		c.Summary != "subject line" || c.Message != "subject line\n\nbody text" ||
		!c.CommittedAt.Equal(time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)) {
		t.Fatalf("unexpected commit: %+v", c)
	}
	for _, want := range []string{"sha=dev", "per_page=100", "since=2026-01-01T00%3A00%3A00Z", "until=2026-01-03T00%3A00%3A00Z"} {
		if !strings.Contains(query, want) {
			t.Errorf("query %q missing %q", query, want)
		}
	}
}

func TestNextLinkParsing(t *testing.T) {
	base := mustParseURL(t, "https://api.github.com")
	cases := []struct {
		header string
		want   string
	}{
		{`<https://api.github.com/repos/a/b/commits?page=2>; rel="next", <https://api.github.com/repos/a/b/commits?page=9>; rel="last"`, "https://api.github.com/repos/a/b/commits?page=2"},
		{`<https://api.github.com/next>; rel="prev"`, ""},
		{`</repos/a/b/commits?page=3>; rel="next"`, "https://api.github.com/repos/a/b/commits?page=3"},
		{`garbage`, ""},
	}
	for _, tc := range cases {
		if got := nextLink(tc.header, base); got != tc.want {
			t.Errorf("nextLink(%q) = %q, want %q", tc.header, got, tc.want)
		}
	}
}

func mustParseURL(t *testing.T, raw string) *url.URL {
	t.Helper()
	u, err := url.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	return u
}
