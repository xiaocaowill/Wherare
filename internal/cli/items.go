package cli

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"strings"

	"github.com/spf13/cobra"

	"wherare/internal/protocol"
)

func (c *CLI) newItemsCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "items",
		Short: "查看具体工作项和历史",
	}
	cmd.AddCommand(c.newItemShowCmd(), c.newItemListCmd())
	return cmd
}

func (c *CLI) newKindGroupCmd(kind, use, short string) *cobra.Command {
	group := &cobra.Command{Use: use, Short: short}
	group.AddCommand(c.newKindListCmd(kind), c.newKindAddCmd(kind),
		c.newKindEditCmd(kind), c.newKindStatusCmd(kind))
	return group
}

func allowedStatuses(kind string) string {
	switch kind {
	case protocol.KindDirection:
		return "active、paused、done"
	case protocol.KindBug:
		return "open、in_progress、fixed、wontfix"
	default:
		return "active、archived"
	}
}

func itemTitleKind(kind string) string {
	switch kind {
	case protocol.KindDirection:
		return "工作方向"
	case protocol.KindBug:
		return "Bug"
	case protocol.KindMemo:
		return "备忘/意见"
	}
	return kind
}

func (c *CLI) newKindListCmd(kind string) *cobra.Command {
	var status, priority, query, cursor, assignee string
	var mine bool
	var limit int
	cmd := &cobra.Command{
		Use:   "list",
		Short: "列出" + itemTitleKind(kind),
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			env, err := c.loadClientEnv(true)
			if err != nil {
				return err
			}
			q := url.Values{}
			q.Set("kind", kind)
			if status != "" {
				q.Set("status", status)
			}
			if priority != "" {
				q.Set("priority", priority)
			}
			if query != "" {
				q.Set("q", query)
			}
			if limit < 1 || limit > 500 {
				return usageError("--limit 需要在 1 到 500 之间")
			}
			q.Set("limit", strconv.Itoa(limit))
			if cursor != "" {
				q.Set("cursor", cursor)
			}
			if mine && assignee != "" {
				return usageError("--mine 和 --assignee 不能同时使用")
			}
			if mine {
				q.Set("mine", "true")
			}
			if assignee != "" {
				id, err := resolveAssigneeRef(cmd.Context(), env, assignee)
				if err != nil {
					return err
				}
				q.Set("assignee_id", strconv.FormatInt(*id, 10))
			}
			resp, err := env.client.Items(cmd.Context(), q)
			if err != nil {
				return err
			}
			if c.jsonOut {
				return c.printJSON(resp)
			}
			rows := make([][]string, 0, len(resp.Items))
			for _, item := range resp.Items {
				assigneeName := "-"
				if item.Assignee != "" {
					assigneeName = item.Assignee
				}
				rows = append(rows, []string{
					strconv.FormatInt(item.ID, 10), item.Title,
					statusLabel(item.Kind, item.Status), priorityLabel(item.Priority),
					assigneeName, item.CreatedBy, strconv.Itoa(item.Version),
					formatTime(item.UpdatedAt),
				})
			}
			c.printTable([]string{"ID", "标题", "状态", "优先级", "负责人", "创建者", "版本", "更新时间"}, rows)
			if resp.NextCursor != "" {
				fmt.Fprintf(c.out, "\n更多结果: --cursor %s\n", resp.NextCursor)
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&status, "status", "", "按状态过滤")
	cmd.Flags().StringVar(&priority, "priority", "", "按优先级过滤")
	cmd.Flags().StringVar(&query, "query", "", "按标题或正文关键字过滤")
	cmd.Flags().StringVar(&cursor, "cursor", "", "翻页游标")
	cmd.Flags().StringVar(&assignee, "assignee", "", "按负责人用户名过滤（也可用 me）")
	cmd.Flags().BoolVar(&mine, "mine", false, "只显示分配给当前用户的条目")
	cmd.Flags().IntVar(&limit, "limit", 50, "最多返回条数（1-500）")
	return cmd
}

func (c *CLI) newKindAddCmd(kind string) *cobra.Command {
	var titleFlag, bodyFlag, bodyFile, status, priority, assignee string
	cmd := &cobra.Command{
		Use:   "add [标题]",
		Short: "创建" + itemTitleKind(kind),
		Long: fmt.Sprintf("创建%s。状态可选: %s；优先级可选: low、normal、high、urgent。\n"+
			"组员提交 Bug 和备忘/意见后立即对所有成员可见，不需要审核；组员不能设置状态、优先级和负责人。",
			itemTitleKind(kind), allowedStatuses(kind)),
		Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			env, err := c.loadClientEnv(true)
			if err != nil {
				return err
			}
			if len(args) > 0 && titleFlag != "" {
				return usageError("标题只能通过位置参数或 --title 提供一次")
			}
			title := titleFlag
			if len(args) > 0 {
				title = args[0]
			}
			if strings.TrimSpace(title) == "" {
				if !c.isTTY() {
					return usageError("请提供标题（位置参数或 --title）")
				}
				title, err = c.readPrompt("标题: ")
				if err != nil {
					return err
				}
			}
			if bodyFlag != "" && bodyFile != "" {
				return usageError("--body 和 --body-file 不能同时使用")
			}
			body := bodyFlag
			if bodyFile != "" {
				raw, err := os.ReadFile(bodyFile)
				if err != nil {
					return fmt.Errorf("读取 --body-file 失败: %w", err)
				}
				body = string(raw)
			}
			req := protocol.CreateWorkItemRequest{Kind: kind, Title: title, BodyMD: body}
			if cmd.Flags().Changed("status") {
				req.Status = status
			}
			if cmd.Flags().Changed("priority") {
				req.Priority = priority
			}
			if cmd.Flags().Changed("assignee") {
				id, err := resolveAssigneeRef(cmd.Context(), env, assignee)
				if err != nil {
					return err
				}
				req.AssigneeUserID = id
			}
			item, err := env.client.CreateItem(cmd.Context(), req)
			if err != nil {
				return err
			}
			if c.jsonOut {
				return c.printJSON(item)
			}
			fmt.Fprintf(c.out, "已创建 %s #%d: %s（状态: %s）\n", itemTitleKind(kind), item.ID,
				item.Title, statusLabel(item.Kind, item.Status))
			return nil
		},
	}
	cmd.Flags().StringVar(&titleFlag, "title", "", "标题")
	cmd.Flags().StringVar(&bodyFlag, "body", "", "Markdown 正文")
	cmd.Flags().StringVar(&bodyFile, "body-file", "", "从文件读取 Markdown 正文")
	cmd.Flags().StringVar(&status, "status", "", "初始状态（只有管理员和组长可以设置）")
	cmd.Flags().StringVar(&priority, "priority", "", "优先级（只有管理员和组长可以设置）")
	cmd.Flags().StringVar(&assignee, "assignee", "", "负责人用户名或 me（只有管理员和组长可以设置）")
	return cmd
}

func (c *CLI) newKindEditCmd(kind string) *cobra.Command {
	var titleFlag, bodyFlag, bodyFile, status, priority, assignee string
	var editBody, clearAssignee bool
	var version int
	cmd := &cobra.Command{
		Use:   "edit <id>",
		Short: "修改" + itemTitleKind(kind),
		Long: "修改条目并携带版本号做并发保护。使用 --edit 会调用 $EDITOR（或 --body-file）编辑 Markdown 正文。\n" +
			"组员只能修改自己提交的 Bug 和备忘/意见的标题、正文。",
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			env, err := c.loadClientEnv(true)
			if err != nil {
				return err
			}
			id, err := strconv.ParseInt(args[0], 10, 64)
			if err != nil || id <= 0 {
				return usageError("条目 ID 必须是正整数")
			}
			current, err := env.client.Item(cmd.Context(), id)
			if err != nil {
				return err
			}
			if current.Kind != kind {
				return usageError("条目 #%d 的类型是 %s，不是 %s", id, current.Kind, kind)
			}
			expectedVersion := current.Version
			if cmd.Flags().Changed("version") {
				if version <= 0 {
					return usageError("--version 必须是正整数")
				}
				expectedVersion = version
			}
			req := protocol.UpdateWorkItemRequest{Version: expectedVersion}
			changed := false
			if cmd.Flags().Changed("title") {
				v := titleFlag
				req.Title = &v
				changed = true
			}
			if bodyFlag != "" && bodyFile != "" {
				return usageError("--body 和 --body-file 不能同时使用")
			}
			if editBody && (bodyFlag != "" || bodyFile != "") {
				return usageError("--edit 不能和 --body、--body-file 同时使用")
			}
			if bodyFile != "" {
				raw, err := os.ReadFile(bodyFile)
				if err != nil {
					return fmt.Errorf("读取 --body-file 失败: %w", err)
				}
				v := string(raw)
				req.BodyMD = &v
				changed = true
			} else if editBody {
				v, err := editInEditor(current.BodyMD)
				if err != nil {
					return err
				}
				req.BodyMD = &v
				changed = true
			} else if bodyFlag != "" {
				v := bodyFlag
				req.BodyMD = &v
				changed = true
			}
			if cmd.Flags().Changed("status") {
				v := status
				req.Status = &v
				changed = true
			}
			if cmd.Flags().Changed("priority") {
				v := priority
				req.Priority = &v
				changed = true
			}
			if clearAssignee && cmd.Flags().Changed("assignee") {
				return usageError("--assignee 和 --clear-assignee 不能同时使用")
			}
			if clearAssignee {
				req.ClearAssignee = true
				changed = true
			} else if cmd.Flags().Changed("assignee") {
				ref := assignee
				if ref == "" {
					req.ClearAssignee = true
				} else {
					mid, err := resolveAssigneeRef(cmd.Context(), env, ref)
					if err != nil {
						return err
					}
					req.AssigneeUserID = mid
				}
				changed = true
			}
			if !changed {
				return usageError("没有需要修改的字段")
			}
			item, err := env.client.UpdateItem(cmd.Context(), id, req)
			if err != nil {
				return err
			}
			if c.jsonOut {
				return c.printJSON(item)
			}
			fmt.Fprintf(c.out, "已更新 #%d %s（版本 %d）\n", item.ID, item.Title, item.Version)
			return nil
		},
	}
	cmd.Flags().StringVar(&titleFlag, "title", "", "新标题")
	cmd.Flags().StringVar(&bodyFlag, "body", "", "新 Markdown 正文")
	cmd.Flags().StringVar(&bodyFile, "body-file", "", "从文件读取新正文")
	cmd.Flags().BoolVar(&editBody, "edit", false, "使用 $EDITOR 编辑正文")
	cmd.Flags().StringVar(&status, "status", "", "新状态")
	cmd.Flags().StringVar(&priority, "priority", "", "新优先级")
	cmd.Flags().StringVar(&assignee, "assignee", "", "新负责人用户名或 me")
	cmd.Flags().BoolVar(&clearAssignee, "clear-assignee", false, "清除负责人")
	cmd.Flags().IntVar(&version, "version", 0, "显式指定所基于的版本号（默认使用刚读取到的版本）")
	return cmd
}

func (c *CLI) newKindStatusCmd(kind string) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "status <id> <状态>",
		Short: "修改" + itemTitleKind(kind) + "状态",
		Long:  "状态可选: " + allowedStatuses(kind) + "。只有管理员和组长可以修改状态。",
		Args:  cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			env, err := c.loadClientEnv(true)
			if err != nil {
				return err
			}
			id, err := strconv.ParseInt(args[0], 10, 64)
			if err != nil || id <= 0 {
				return usageError("条目 ID 必须是正整数")
			}
			current, err := env.client.Item(cmd.Context(), id)
			if err != nil {
				return err
			}
			if current.Kind != kind {
				return usageError("条目 #%d 的类型是 %s，不是 %s", id, current.Kind, kind)
			}
			status := args[1]
			item, err := env.client.UpdateItem(cmd.Context(), id, protocol.UpdateWorkItemRequest{
				Version: current.Version, Status: &status,
			})
			if err != nil {
				return err
			}
			if c.jsonOut {
				return c.printJSON(item)
			}
			fmt.Fprintf(c.out, "条目 #%d 状态已改为 %s\n", item.ID, statusLabel(item.Kind, item.Status))
			return nil
		},
	}
	return cmd
}

func (c *CLI) newItemShowCmd() *cobra.Command {
	var history bool
	cmd := &cobra.Command{
		Use:   "show <id>",
		Short: "查看工作项详情",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			env, err := c.loadClientEnv(true)
			if err != nil {
				return err
			}
			id, err := strconv.ParseInt(args[0], 10, 64)
			if err != nil || id <= 0 {
				return usageError("条目 ID 必须是正整数")
			}
			item, err := env.client.Item(cmd.Context(), id)
			if err != nil {
				return err
			}
			var historyEntries []protocol.WorkItemHistory
			if history {
				historyEntries, err = env.client.ItemHistory(cmd.Context(), id)
				if err != nil {
					return err
				}
			}
			if c.jsonOut {
				if history {
					return c.printJSON(struct {
						Item    protocol.WorkItem          `json:"item"`
						History []protocol.WorkItemHistory `json:"history"`
					}{Item: item, History: historyEntries})
				}
				return c.printJSON(item)
			}
			fmt.Fprintf(c.out, "#%d [%s] %s\n", item.ID, kindLabel(item.Kind), item.Title)
			fmt.Fprintf(c.out, "状态: %s    优先级: %s    负责人: %s\n",
				statusLabel(item.Kind, item.Status), priorityLabel(item.Priority), emptyDash(item.Assignee))
			fmt.Fprintf(c.out, "创建者: %s    更新者: %s    版本: %d\n",
				item.CreatedBy, item.UpdatedBy, item.Version)
			fmt.Fprintf(c.out, "创建时间: %s    更新时间: %s\n\n",
				formatTime(item.CreatedAt), formatTime(item.UpdatedAt))
			if item.BodyMD == "" {
				fmt.Fprintln(c.out, "(无正文)")
			} else {
				fmt.Fprintln(c.out, item.BodyMD)
			}
			if history {
				fmt.Fprintln(c.out)
				rows := make([][]string, 0, len(historyEntries))
				for _, h := range historyEntries {
					rows = append(rows, []string{
						strconv.Itoa(h.Version), h.ChangedBy, formatTime(h.CreatedAt),
						h.Snapshot.Title, statusLabel(h.Snapshot.Kind, h.Snapshot.Status),
						priorityLabel(h.Snapshot.Priority),
					})
				}
				c.printTable([]string{"版本", "修改人", "时间", "标题", "状态", "优先级"}, rows)
			}
			return nil
		},
	}
	cmd.Flags().BoolVar(&history, "history", false, "同时显示历史版本")
	return cmd
}

func (c *CLI) newItemListCmd() *cobra.Command {
	var kind, status, priority, query, cursor, assignee string
	var mine bool
	var limit int
	cmd := &cobra.Command{
		Use:   "list",
		Short: "跨类型列出工作项",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			env, err := c.loadClientEnv(true)
			if err != nil {
				return err
			}
			q := url.Values{}
			if kind != "" {
				q.Set("kind", kind)
			}
			if status != "" {
				q.Set("status", status)
			}
			if priority != "" {
				q.Set("priority", priority)
			}
			if query != "" {
				q.Set("q", query)
			}
			if limit < 1 || limit > 500 {
				return usageError("--limit 需要在 1 到 500 之间")
			}
			q.Set("limit", strconv.Itoa(limit))
			if cursor != "" {
				q.Set("cursor", cursor)
			}
			if mine && assignee != "" {
				return usageError("--mine 和 --assignee 不能同时使用")
			}
			if mine {
				q.Set("mine", "true")
			}
			if assignee != "" {
				id, err := resolveAssigneeRef(cmd.Context(), env, assignee)
				if err != nil {
					return err
				}
				q.Set("assignee_id", strconv.FormatInt(*id, 10))
			}
			resp, err := env.client.Items(cmd.Context(), q)
			if err != nil {
				return err
			}
			if c.jsonOut {
				return c.printJSON(resp)
			}
			rows := make([][]string, 0, len(resp.Items))
			for _, item := range resp.Items {
				rows = append(rows, []string{
					strconv.FormatInt(item.ID, 10), kindLabel(item.Kind), item.Title,
					statusLabel(item.Kind, item.Status), priorityLabel(item.Priority),
					emptyDash(item.Assignee), item.CreatedBy,
				})
			}
			c.printTable([]string{"ID", "类型", "标题", "状态", "优先级", "负责人", "创建者"}, rows)
			if resp.NextCursor != "" {
				fmt.Fprintf(c.out, "\n更多结果: --cursor %s\n", resp.NextCursor)
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&kind, "kind", "", "类型: direction、bug 或 memo")
	cmd.Flags().StringVar(&status, "status", "", "按状态过滤")
	cmd.Flags().StringVar(&priority, "priority", "", "按优先级过滤")
	cmd.Flags().StringVar(&query, "query", "", "按标题或正文关键字过滤")
	cmd.Flags().StringVar(&cursor, "cursor", "", "翻页游标")
	cmd.Flags().StringVar(&assignee, "assignee", "", "按负责人用户名过滤（也可用 me）")
	cmd.Flags().BoolVar(&mine, "mine", false, "只显示分配给当前用户的条目")
	cmd.Flags().IntVar(&limit, "limit", 50, "最多返回条数（1-500）")
	return cmd
}

func emptyDash(value string) string {
	if strings.TrimSpace(value) == "" {
		return "-"
	}
	return value
}

func resolveAssigneeRef(ctx context.Context, env *clientEnv, ref string) (*int64, error) {
	ref = strings.TrimSpace(ref)
	if ref == "" {
		return nil, errors.New("负责人用户名不能为空")
	}
	if strings.EqualFold(ref, "me") {
		me, err := env.client.Me(ctx)
		if err != nil {
			return nil, err
		}
		ref = me.User.Username
	}
	member, err := resolveMemberRef(ctx, env.client, ref)
	if err != nil {
		return nil, err
	}
	id := member.ID
	return &id, nil
}

func editInEditor(initial string) (string, error) {
	editor := os.Getenv("EDITOR")
	if editor == "" {
		editor = os.Getenv("VISUAL")
	}
	if editor == "" {
		if runtime.GOOS == "windows" {
			editor = "notepad"
		} else {
			editor = "vi"
		}
	}
	f, err := os.CreateTemp("", "wherare-*.md")
	if err != nil {
		return "", err
	}
	path := f.Name()
	defer os.Remove(path)
	if _, err := f.WriteString(initial); err != nil {
		_ = f.Close()
		return "", err
	}
	if err := f.Close(); err != nil {
		return "", err
	}
	fields := strings.Fields(editor)
	if len(fields) == 0 {
		return "", errors.New("$EDITOR 为空")
	}
	args := append(fields[1:], path)
	command := exec.Command(fields[0], args...)
	command.Stdin = os.Stdin
	command.Stdout = os.Stdout
	command.Stderr = os.Stderr
	if err := command.Run(); err != nil {
		return "", fmt.Errorf("编辑器退出异常: %w", err)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	return string(raw), nil
}
