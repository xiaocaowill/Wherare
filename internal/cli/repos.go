package cli

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"wherare/internal/client"
	"wherare/internal/protocol"
	"wherare/internal/syncengine"
)

func (c *CLI) newReposCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "repos",
		Short: "管理从 GitHub 同步的仓库",
	}
	cmd.AddCommand(c.newReposListCmd(), c.newReposAddCmd(), c.newReposUpdateCmd(),
		c.newReposRemoveCmd(), c.newReposBranchesCmd())
	return cmd
}

func (c *CLI) newReposListCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "list",
		Short: "列出已配置的仓库和同步状态",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			env, err := c.loadClientEnv(true)
			if err != nil {
				return err
			}
			repos, err := env.client.Repos(cmd.Context())
			if err != nil {
				return err
			}
			if c.jsonOut {
				return c.printJSON(protocol.RepoList{Repos: repos})
			}
			rows := make([][]string, 0, len(repos))
			for _, r := range repos {
				window := "全局"
				if r.WindowDays != nil {
					window = fmt.Sprintf("%d 天", *r.WindowDays)
				}
				maxCommits := "全局"
				if r.MaxCommits != nil {
					maxCommits = strconv.Itoa(*r.MaxCommits)
				}
				private := "否"
				if r.Private {
					private = "是"
				}
				errText := r.LastError
				if len([]rune(errText)) > 40 {
					errText = string([]rune(errText)[:40]) + "..."
				}
				rows = append(rows, []string{
					strconv.FormatInt(r.ID, 10), r.FullName, strconv.Itoa(r.BranchCount),
					private, r.DefaultBranch, window, maxCommits,
					formatTimePtr(r.LastSuccessAt), errText,
				})
			}
			c.printTable([]string{"ID", "仓库", "分支", "私有", "默认分支", "回溯窗口", "条数上限", "上次成功", "最近错误"}, rows)
			return nil
		},
	}
}

func formatTimePtr(t *time.Time) string {
	if t == nil {
		return "-"
	}
	return formatTime(*t)
}

func (c *CLI) newReposAddCmd() *cobra.Command {
	var windowDays, maxCommits int
	cmd := &cobra.Command{
		Use:   "add <owner/repo>",
		Short: "添加一个 GitHub 仓库",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			env, err := c.loadClientEnv(true)
			if err != nil {
				return err
			}
			req := protocol.AddRepoRequest{FullName: args[0]}
			if cmd.Flags().Changed("window-days") {
				v := windowDays
				req.WindowDays = &v
			}
			if cmd.Flags().Changed("max-commits") {
				v := maxCommits
				req.MaxCommits = &v
			}
			repo, err := env.client.AddRepo(cmd.Context(), req)
			if err != nil {
				return err
			}
			if c.jsonOut {
				return c.printJSON(repo)
			}
			fmt.Fprintf(c.out, "已添加仓库 #%d %s（默认分支 %s）\n", repo.ID, repo.FullName, repo.DefaultBranch)
			fmt.Fprintf(c.out, "运行 `wherare sync --repo %s` 开始首次同步。\n", repo.FullName)
			return nil
		},
	}
	cmd.Flags().IntVar(&windowDays, "window-days", 0, "覆盖首次回溯天数（0 表示使用全局默认值）")
	cmd.Flags().IntVar(&maxCommits, "max-commits", 0, "覆盖每分支最多抓取条数（0 表示使用全局默认值）")
	return cmd
}

func (c *CLI) newReposUpdateCmd() *cobra.Command {
	var windowDays, maxCommits int
	cmd := &cobra.Command{
		Use:   "update <id|owner/repo>",
		Short: "修改仓库级别的同步覆盖配置",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			env, err := c.loadClientEnv(true)
			if err != nil {
				return err
			}
			if !cmd.Flags().Changed("window-days") && !cmd.Flags().Changed("max-commits") {
				return usageError("至少需要指定 --window-days 或 --max-commits（0 表示恢复全局默认值）")
			}
			repo, err := resolveRepoRef(cmd.Context(), env.client, args[0])
			if err != nil {
				return err
			}
			req := protocol.UpdateRepoRequest{}
			if cmd.Flags().Changed("window-days") {
				v := windowDays
				req.WindowDays = &v
			}
			if cmd.Flags().Changed("max-commits") {
				v := maxCommits
				req.MaxCommits = &v
			}
			updated, err := env.client.UpdateRepo(cmd.Context(), repo.ID, req)
			if err != nil {
				return err
			}
			if c.jsonOut {
				return c.printJSON(updated)
			}
			fmt.Fprintf(c.out, "已更新仓库 #%d %s\n", updated.ID, updated.FullName)
			return nil
		},
	}
	cmd.Flags().IntVar(&windowDays, "window-days", 0, "覆盖首次回溯天数（0 表示使用全局默认值）")
	cmd.Flags().IntVar(&maxCommits, "max-commits", 0, "覆盖每分支最多抓取条数（0 表示使用全局默认值）")
	return cmd
}

func (c *CLI) newReposRemoveCmd() *cobra.Command {
	var yes bool
	cmd := &cobra.Command{
		Use:   "remove <id|owner/repo>",
		Short: "删除仓库及其提交缓存",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			env, err := c.loadClientEnv(true)
			if err != nil {
				return err
			}
			repo, err := resolveRepoRef(cmd.Context(), env.client, args[0])
			if err != nil {
				return err
			}
			if !yes {
				if !c.isTTY() {
					return usageError("非交互模式下删除仓库需要提供 --yes")
				}
				ok, err := c.confirm(fmt.Sprintf("删除仓库 %s 及它的提交缓存？", repo.FullName), false)
				if err != nil {
					return err
				}
				if !ok {
					fmt.Fprintln(c.out, "已取消")
					return nil
				}
			}
			if err := env.client.DeleteRepo(cmd.Context(), repo.ID); err != nil {
				return err
			}
			if c.jsonOut {
				return c.printJSON(map[string]any{"deleted": repo.ID})
			}
			fmt.Fprintf(c.out, "已删除仓库 #%d %s\n", repo.ID, repo.FullName)
			return nil
		},
	}
	cmd.Flags().BoolVar(&yes, "yes", false, "不询问直接删除")
	return cmd
}

func (c *CLI) newReposBranchesCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "branches <id|owner/repo>",
		Short: "列出仓库已缓存的分支",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			env, err := c.loadClientEnv(true)
			if err != nil {
				return err
			}
			repo, err := resolveRepoRef(cmd.Context(), env.client, args[0])
			if err != nil {
				return err
			}
			branches, err := env.client.Branches(cmd.Context(), repo.ID)
			if err != nil {
				return err
			}
			if c.jsonOut {
				return c.printJSON(protocol.BranchList{Branches: branches})
			}
			rows := make([][]string, 0, len(branches))
			for _, b := range branches {
				state := "正常"
				if b.DisappearedAt != nil {
					state = "远端已删除"
				}
				rows = append(rows, []string{
					b.Name, shortSHA(b.HeadSHA), formatTime(b.FirstSeenAt),
					formatTimePtr(b.LastIncrementalAt), state,
				})
			}
			c.printTable([]string{"分支", "HEAD", "首次发现", "上次增量同步", "状态"}, rows)
			return nil
		},
	}
}

func (c *CLI) newSyncCmd() *cobra.Command {
	var repoRef, sinceRaw, untilRaw, branch string
	var history, noWait bool
	cmd := &cobra.Command{
		Use:   "sync",
		Short: "触发 GitHub 提交同步",
		Long:  "默认触发所有分支的增量同步；指定 --since/--until/--branch 或 --history 时执行历史补抓（只有管理员和组长可以执行）。",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			env, err := c.loadClientEnv(true)
			if err != nil {
				return err
			}
			now := time.Now().UTC()
			since, err := parseTimeArg(sinceRaw, now)
			if err != nil {
				return usageError("%v", err)
			}
			until, err := parseTimeArg(untilRaw, now)
			if err != nil {
				return usageError("%v", err)
			}
			mode := syncengine.ModeIncremental
			if history || sinceRaw != "" || untilRaw != "" || branch != "" {
				mode = syncengine.ModeHistory
			}
			if mode == syncengine.ModeHistory {
				if since == nil {
					return usageError("历史补抓必须指定 --since（例如 --since 2026-01-01）")
				}
				if repoRef == "" {
					return usageError("历史补抓必须使用 --repo 指定仓库")
				}
			}
			var repos []protocol.Repo
			if repoRef != "" {
				repo, err := resolveRepoRef(cmd.Context(), env.client, repoRef)
				if err != nil {
					return err
				}
				repos = []protocol.Repo{repo}
			} else {
				repos, err = env.client.Repos(cmd.Context())
				if err != nil {
					return err
				}
				if len(repos) == 0 {
					return exitWith(1, errors.New("还没有配置任何 GitHub 仓库"))
				}
			}
			var runs []protocol.SyncRun
			var triggerErrors []error
			for _, repo := range repos {
				run, err := env.client.TriggerSync(cmd.Context(), protocol.SyncTriggerRequest{
					RepoID: repo.ID, Mode: mode, Since: since, Until: until, Branch: branch,
				})
				if err != nil {
					triggerErrors = append(triggerErrors, fmt.Errorf("%s: %w", repo.FullName, err))
					continue
				}
				runs = append(runs, run)
			}
			if !noWait {
				for i := range runs {
					final, err := waitSyncRun(cmd.Context(), env.client, runs[i])
					if err != nil {
						return err
					}
					runs[i] = final
				}
			}
			if len(runs) == 0 {
				if len(triggerErrors) > 0 {
					return errors.Join(triggerErrors...)
				}
				return exitWith(1, errors.New("没有启动任何同步任务"))
			}
			failed := false
			for _, run := range runs {
				if run.Status == "failed" {
					failed = true
				}
			}
			if c.jsonOut {
				if err := c.printJSON(runs); err != nil {
					return err
				}
			} else {
				rows := make([][]string, 0, len(runs))
				for _, run := range runs {
					truncated := "否"
					if run.Truncated {
						truncated = "是"
					}
					errText := run.ErrorMessage
					if len([]rune(errText)) > 60 {
						errText = string([]rune(errText)[:60]) + "..."
					}
					rows = append(rows, []string{
						run.Repo, run.ID, syncModeLabel(run.Mode), syncRunStatusLabel(run.Status),
						strconv.Itoa(run.Pages), strconv.Itoa(run.Fetched), strconv.Itoa(run.Upserted),
						fmt.Sprintf("%d/%d", run.BranchesProcessed, run.BranchesSkipped), truncated, errText,
					})
				}
				c.printTable([]string{"仓库", "任务", "模式", "状态", "页数", "抓取", "新增", "分支(处理/跳过)", "截断", "错误"}, rows)
			}
			if len(triggerErrors) > 0 {
				return errors.Join(triggerErrors...)
			}
			if failed {
				return exitWith(1, nil)
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&repoRef, "repo", "", "仓库名称或 ID；增量同步时省略会同步所有仓库")
	cmd.Flags().StringVar(&sinceRaw, "since", "", "历史补抓起点（日期或 30d 这类相对时间）")
	cmd.Flags().StringVar(&untilRaw, "until", "", "历史补抓终点，默认当前时间")
	cmd.Flags().StringVar(&branch, "branch", "", "只补抓指定分支（需要 --since）")
	cmd.Flags().BoolVar(&history, "history", false, "手动补抓历史记录（需要管理员或组长）")
	cmd.Flags().BoolVar(&noWait, "no-wait", false, "只创建同步任务，不等待完成")
	return cmd
}

func waitSyncRun(ctx context.Context, cl *client.Client, run protocol.SyncRun) (protocol.SyncRun, error) {
	ticker := time.NewTicker(500 * time.Millisecond)
	defer ticker.Stop()
	for run.Status == "running" || run.Status == "queued" {
		select {
		case <-ctx.Done():
			return run, ctx.Err()
		case <-ticker.C:
		}
		latest, err := cl.SyncRun(ctx, run.ID)
		if err != nil {
			return run, err
		}
		run = latest
	}
	return run, nil
}

func syncModeLabel(mode string) string {
	switch mode {
	case syncengine.ModeIncremental:
		return "增量"
	case syncengine.ModeHistory:
		return "历史补抓"
	}
	return mode
}

func syncRunStatusLabel(status string) string {
	switch status {
	case "running":
		return "进行中"
	case "queued":
		return "排队中"
	case "success":
		return "成功"
	case "failed":
		return "失败"
	}
	return status
}

func (c *CLI) newCommitsCmd() *cobra.Command {
	var repoRef, branch, sinceRaw, untilRaw, author, query, cursor string
	var limit int
	cmd := &cobra.Command{
		Use:   "commits",
		Short: "查询已同步的 GitHub 提交记录",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			env, err := c.loadClientEnv(true)
			if err != nil {
				return err
			}
			now := time.Now().UTC()
			since, err := parseTimeArg(sinceRaw, now)
			if err != nil {
				return usageError("%v", err)
			}
			until, err := parseTimeArg(untilRaw, now)
			if err != nil {
				return usageError("%v", err)
			}
			if limit < 1 || limit > 500 {
				return usageError("--limit 需要在 1 到 500 之间")
			}
			q := url.Values{}
			if repoRef != "" {
				repo, err := resolveRepoRef(cmd.Context(), env.client, repoRef)
				if err != nil {
					return err
				}
				q.Set("repo_id", strconv.FormatInt(repo.ID, 10))
			}
			if branch != "" {
				q.Set("branch", branch)
			}
			if since != nil {
				q.Set("since", since.Format(time.RFC3339))
			}
			if until != nil {
				q.Set("until", until.Format(time.RFC3339))
			}
			if author != "" {
				q.Set("author", author)
			}
			if query != "" {
				q.Set("q", query)
			}
			if cursor != "" {
				q.Set("cursor", cursor)
			}
			q.Set("limit", strconv.Itoa(limit))
			resp, err := env.client.Commits(cmd.Context(), q)
			if err != nil {
				return err
			}
			if c.jsonOut {
				return c.printJSON(resp)
			}
			rows := make([][]string, 0, len(resp.Commits))
			for _, commit := range resp.Commits {
				branches := strings.Join(commit.Branches, ",")
				rows = append(rows, []string{
					formatTime(commit.CommittedAt), commit.Repo, shortSHA(commit.SHA),
					branches, commit.AuthorName, commit.Summary,
				})
			}
			c.printTable([]string{"时间", "仓库", "SHA", "分支", "作者", "摘要"}, rows)
			if resp.NextCursor != "" {
				fmt.Fprintf(c.out, "\n更多结果: --cursor %s\n", resp.NextCursor)
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&repoRef, "repo", "", "仓库名称或 ID")
	cmd.Flags().StringVar(&branch, "branch", "", "分支名")
	cmd.Flags().StringVar(&sinceRaw, "since", "", "起始时间（日期、RFC 3339 或 30d 这类相对时间）")
	cmd.Flags().StringVar(&untilRaw, "until", "", "结束时间")
	cmd.Flags().StringVar(&author, "author", "", "按作者姓名或邮箱过滤")
	cmd.Flags().StringVar(&query, "query", "", "按提交说明或 SHA 关键字过滤")
	cmd.Flags().StringVar(&cursor, "cursor", "", "翻页游标")
	cmd.Flags().IntVar(&limit, "limit", 20, "最多返回条数（1-500）")
	return cmd
}
