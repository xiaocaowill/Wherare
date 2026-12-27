package protocol

import "time"

const (
	AppName          = "wherare"
	ProtocolVersion  = 1
	MinClientVersion = "0.1.0"
)

const (
	RoleAdmin  = "admin"
	RoleLeader = "leader"
	RoleMember = "member"
)

const (
	KindDirection = "direction"
	KindBug       = "bug"
	KindMemo      = "memo"
)

const (
	PriorityLow    = "low"
	PriorityNormal = "normal"
	PriorityHigh   = "high"
	PriorityUrgent = "urgent"
)

const (
	StatusDirectionActive = "active"
	StatusDirectionPaused = "paused"
	StatusDirectionDone   = "done"
	StatusBugOpen         = "open"
	StatusBugInProgress   = "in_progress"
	StatusBugFixed        = "fixed"
	StatusBugWontFix      = "wontfix"
	StatusMemoActive      = "active"
	StatusMemoArchived    = "archived"
)

// API error codes are stable so scripts can branch on them.
const (
	CodeValidation        = "validation_failed"
	CodeUnauthenticated   = "unauthenticated"
	CodeForbidden         = "forbidden"
	CodeNotFound          = "not_found"
	CodeConflict          = "conflict"
	CodeRateLimited       = "rate_limited"
	CodeGitHubUnavailable = "github_unavailable"
	CodeUnauthorized      = "unauthorized"
	CodeInternal          = "internal_error"
)

type ErrorEnvelope struct {
	Error ErrorBody `json:"error"`
}

type ErrorBody struct {
	Code           string `json:"code"`
	Message        string `json:"message"`
	CurrentVersion int    `json:"current_version,omitempty"`
}

type Health struct {
	Name                  string    `json:"name"`
	Version               string    `json:"version"`
	Protocol              int       `json:"protocol"`
	MinClientVersion      string    `json:"min_client_version"`
	GitHubTokenConfigured bool      `json:"github_token_configured"`
	GitHubMode            string    `json:"github_mode"`
	Time                  time.Time `json:"time"`
}

type User struct {
	ID          int64     `json:"id"`
	Username    string    `json:"username"`
	DisplayName string    `json:"display_name"`
	IsAdmin     bool      `json:"is_admin"`
	Disabled    bool      `json:"disabled"`
	CreatedAt   time.Time `json:"created_at"`
}

type Group struct {
	ID        int64     `json:"id"`
	Name      string    `json:"name"`
	CreatedAt time.Time `json:"created_at"`
}

type AuthResponse struct {
	Token     string    `json:"token"`
	ExpiresAt time.Time `json:"expires_at"`
	User      User      `json:"user"`
	Role      string    `json:"role"`
	Group     Group     `json:"group"`
}

type LoginRequest struct {
	Username string `json:"username"`
	Password string `json:"password"`
}

type RegisterRequest struct {
	Username    string `json:"username"`
	DisplayName string `json:"display_name"`
	Password    string `json:"password"`
	InviteCode  string `json:"invite_code"`
}

type ChangePasswordRequest struct {
	OldPassword string `json:"old_password"`
	NewPassword string `json:"new_password"`
}

type MeResponse struct {
	User          User   `json:"user"`
	Role          string `json:"role"`
	Group         Group  `json:"group"`
	ServerVersion string `json:"server_version"`
	Protocol      int    `json:"protocol"`
}

type Member struct {
	User
	Role     string    `json:"role"`
	JoinedAt time.Time `json:"joined_at"`
}

type MemberList struct {
	Members []Member `json:"members"`
}

type UpdateMemberRequest struct {
	Role string `json:"role"`
}

type Invite struct {
	ID        string     `json:"id"`
	CreatedBy string     `json:"created_by"`
	ExpiresAt time.Time  `json:"expires_at"`
	MaxUses   int        `json:"max_uses"`
	UsedCount int        `json:"used_count"`
	RevokedAt *time.Time `json:"revoked_at,omitempty"`
	CreatedAt time.Time  `json:"created_at"`
	Code      string     `json:"code,omitempty"`
}

type InviteList struct {
	Invites []Invite `json:"invites"`
}

type CreateInviteRequest struct {
	ExpiresInSeconds int64 `json:"expires_in_seconds"`
	MaxUses          int   `json:"max_uses"`
}

type Repo struct {
	ID                  int64      `json:"id"`
	FullName            string     `json:"full_name"`
	DefaultBranch       string     `json:"default_branch"`
	Private             bool       `json:"private"`
	AddedBy             string     `json:"added_by"`
	CreatedAt           time.Time  `json:"created_at"`
	WindowDays          *int       `json:"window_days,omitempty"`
	MaxCommits          *int       `json:"max_commits,omitempty"`
	LastAttemptAt       *time.Time `json:"last_attempt_at,omitempty"`
	LastSuccessAt       *time.Time `json:"last_success_at,omitempty"`
	LastError           string     `json:"last_error,omitempty"`
	ConsecutiveFailures int        `json:"consecutive_failures"`
	NextRetryAt         *time.Time `json:"next_retry_at,omitempty"`
	APIRemaining        *int       `json:"api_remaining,omitempty"`
	APIResetAt          *time.Time `json:"api_reset_at,omitempty"`
	BranchCount         int        `json:"branch_count"`
	DisappearedBranches int        `json:"disappeared_branches"`
}

type RepoList struct {
	Repos []Repo `json:"repos"`
}

type AddRepoRequest struct {
	FullName   string `json:"full_name"`
	WindowDays *int   `json:"window_days,omitempty"`
	MaxCommits *int   `json:"max_commits,omitempty"`
}

type UpdateRepoRequest struct {
	WindowDays *int `json:"window_days,omitempty"`
	MaxCommits *int `json:"max_commits,omitempty"`
}

type Branch struct {
	ID                int64      `json:"id"`
	RepoID            int64      `json:"repo_id"`
	Name              string     `json:"name"`
	HeadSHA           string     `json:"head_sha"`
	FirstSeenAt       time.Time  `json:"first_seen_at"`
	LastIncrementalAt *time.Time `json:"last_incremental_at,omitempty"`
	DisappearedAt     *time.Time `json:"disappeared_at,omitempty"`
}

type BranchList struct {
	Branches []Branch `json:"branches"`
}

type Commit struct {
	ID             int64     `json:"id"`
	RepoID         int64     `json:"repo_id"`
	Repo           string    `json:"repo,omitempty"`
	SHA            string    `json:"sha"`
	AuthorName     string    `json:"author_name"`
	AuthorEmail    string    `json:"author_email"`
	CommitterName  string    `json:"committer_name"`
	CommitterEmail string    `json:"committer_email"`
	CommittedAt    time.Time `json:"committed_at"`
	Summary        string    `json:"summary"`
	Message        string    `json:"message"`
	HTMLURL        string    `json:"html_url"`
	FetchedAt      time.Time `json:"fetched_at"`
	Branches       []string  `json:"branches,omitempty"`
}

type CommitList struct {
	Commits    []Commit `json:"commits"`
	NextCursor string   `json:"next_cursor,omitempty"`
}

type SyncTriggerRequest struct {
	RepoID int64      `json:"repo_id"`
	Mode   string     `json:"mode,omitempty"`
	Since  *time.Time `json:"since,omitempty"`
	Until  *time.Time `json:"until,omitempty"`
	Branch string     `json:"branch,omitempty"`
}

type SyncRun struct {
	ID                string     `json:"id"`
	RepoID            int64      `json:"repo_id"`
	Repo              string     `json:"repo,omitempty"`
	Mode              string     `json:"mode"`
	Trigger           string     `json:"trigger"`
	TriggeredBy       string     `json:"triggered_by,omitempty"`
	Status            string     `json:"status"`
	StartedAt         time.Time  `json:"started_at"`
	FinishedAt        *time.Time `json:"finished_at,omitempty"`
	Pages             int        `json:"pages"`
	Fetched           int        `json:"fetched"`
	Upserted          int        `json:"upserted"`
	ErrorMessage      string     `json:"error_message,omitempty"`
	Since             *time.Time `json:"since,omitempty"`
	Until             *time.Time `json:"until,omitempty"`
	BranchFilter      string     `json:"branch_filter,omitempty"`
	Truncated         bool       `json:"truncated"`
	BranchesProcessed int        `json:"branches_processed"`
	BranchesSkipped   int        `json:"branches_skipped"`
	Checkpoint        string     `json:"checkpoint,omitempty"`
}

type SyncStatus struct {
	Repos          []Repo       `json:"repos"`
	Settings       SyncSettings `json:"settings"`
	GitHubMode     string       `json:"github_mode"`
	GitHubTokenSet bool         `json:"github_token_configured"`
}

type SyncSettings struct {
	WindowDays      int `json:"window_days"`
	MaxCommits      int `json:"max_commits"`
	IntervalMinutes int `json:"interval_minutes"`
	OverlapSeconds  int `json:"overlap_seconds"`
}

type UpdateSettingsRequest struct {
	WindowDays      *int `json:"window_days,omitempty"`
	MaxCommits      *int `json:"max_commits,omitempty"`
	IntervalMinutes *int `json:"interval_minutes,omitempty"`
	OverlapSeconds  *int `json:"overlap_seconds,omitempty"`
}

type WorkItem struct {
	ID             int64     `json:"id"`
	Kind           string    `json:"kind"`
	Title          string    `json:"title"`
	BodyMD         string    `json:"body_md"`
	Status         string    `json:"status"`
	Priority       string    `json:"priority"`
	AssigneeUserID *int64    `json:"assignee_user_id,omitempty"`
	Assignee       string    `json:"assignee,omitempty"`
	CreatedBy      string    `json:"created_by"`
	UpdatedBy      string    `json:"updated_by"`
	CreatedAt      time.Time `json:"created_at"`
	UpdatedAt      time.Time `json:"updated_at"`
	Version        int       `json:"version"`
}

type WorkItemList struct {
	Items      []WorkItem `json:"items"`
	NextCursor string     `json:"next_cursor,omitempty"`
}

type WorkItemHistory struct {
	ItemID    int64     `json:"item_id"`
	Version   int       `json:"version"`
	ChangedBy string    `json:"changed_by"`
	CreatedAt time.Time `json:"created_at"`
	Snapshot  WorkItem  `json:"snapshot"`
}

type WorkItemHistoryList struct {
	History []WorkItemHistory `json:"history"`
}

type CreateWorkItemRequest struct {
	Kind           string `json:"kind"`
	Title          string `json:"title"`
	BodyMD         string `json:"body_md"`
	Status         string `json:"status,omitempty"`
	Priority       string `json:"priority,omitempty"`
	AssigneeUserID *int64 `json:"assignee_user_id,omitempty"`
}

type UpdateWorkItemRequest struct {
	Version        int     `json:"version"`
	Title          *string `json:"title,omitempty"`
	BodyMD         *string `json:"body_md,omitempty"`
	Status         *string `json:"status,omitempty"`
	Priority       *string `json:"priority,omitempty"`
	AssigneeUserID *int64  `json:"assignee_user_id,omitempty"`
	ClearAssignee  bool    `json:"clear_assignee,omitempty"`
}

type AuditEntry struct {
	ID         int64     `json:"id"`
	ActorType  string    `json:"actor_type"`
	ActorID    *int64    `json:"actor_id,omitempty"`
	Actor      string    `json:"actor,omitempty"`
	Action     string    `json:"action"`
	TargetType string    `json:"target_type"`
	TargetID   string    `json:"target_id"`
	Details    any       `json:"details,omitempty"`
	CreatedAt  time.Time `json:"created_at"`
}

type AuditList struct {
	Entries    []AuditEntry `json:"entries"`
	NextCursor string       `json:"next_cursor,omitempty"`
}

type SettingsResponse struct {
	Settings SyncSettings `json:"settings"`
}
