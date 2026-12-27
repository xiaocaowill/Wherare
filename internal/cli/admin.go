package cli

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"wherare/internal/protocol"
)

func (c *CLI) newMembersCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "members",
		Short: "查看和管理工作组成员",
	}
	cmd.AddCommand(&cobra.Command{
		Use:   "list",
		Short: "列出工作组成员",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			env, err := c.loadClientEnv(true)
			if err != nil {
				return err
			}
			members, err := env.client.Members(cmd.Context())
			if err != nil {
				return err
			}
			if c.jsonOut {
				return c.printJSON(protocol.MemberList{Members: members})
			}
			rows := make([][]string, 0, len(members))
			for _, m := range members {
				state := "正常"
				if m.Disabled {
					state = "已停用"
				}
				rows = append(rows, []string{
					strconv.FormatInt(m.ID, 10), m.Username, emptyDash(m.DisplayName),
					roleLabel(m.Role), state, formatTime(m.JoinedAt),
				})
			}
			c.printTable([]string{"ID", "用户名", "显示名称", "角色", "状态", "加入时间"}, rows)
			return nil
		},
	}, c.newMembersSetRoleCmd())
	return cmd
}

func (c *CLI) newMembersSetRoleCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "set-role <用户名|ID> <leader|member>",
		Short: "任命或撤销组长（仅管理员）",
		Args:  cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			role := strings.ToLower(args[1])
			if role != protocol.RoleLeader && role != protocol.RoleMember {
				return usageError("角色只能是 leader 或 member")
			}
			env, err := c.loadClientEnv(true)
			if err != nil {
				return err
			}
			member, err := resolveMemberRef(cmd.Context(), env.client, args[0])
			if err != nil {
				return err
			}
			if err := env.client.UpdateMemberRole(cmd.Context(), member.ID, role); err != nil {
				return err
			}
			if c.jsonOut {
				return c.printJSON(map[string]any{
					"user_id": member.ID, "username": member.Username, "role": role,
				})
			}
			fmt.Fprintf(c.out, "%s 的角色已设为 %s\n", member.Username, roleLabel(role))
			return nil
		},
	}
}

func (c *CLI) newInvitesCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "invites",
		Short: "管理工作组邀请码（仅管理员）",
	}
	cmd.AddCommand(c.newInviteCreateCmd(), c.newInviteListCmd(), c.newInviteRevokeCmd())
	return cmd
}

func (c *CLI) newInviteCreateCmd() *cobra.Command {
	var expiresRaw string
	var maxUses int
	cmd := &cobra.Command{
		Use:   "create",
		Short: "创建邀请码",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			env, err := c.loadClientEnv(true)
			if err != nil {
				return err
			}
			expires, err := parseDurationArg(expiresRaw)
			if err != nil {
				return usageError("%v", err)
			}
			if expires < time.Minute {
				return usageError("邀请码有效期至少 1 分钟")
			}
			if maxUses < 1 {
				return usageError("--max-uses 必须至少为 1")
			}
			invite, err := env.client.CreateInvite(cmd.Context(), int64(expires/time.Second), maxUses)
			if err != nil {
				return err
			}
			if c.jsonOut {
				return c.printJSON(invite)
			}
			fmt.Fprintf(c.out, "邀请码: %s\n", invite.Code)
			fmt.Fprintf(c.out, "有效期至: %s\n", formatTime(invite.ExpiresAt))
			fmt.Fprintf(c.out, "最多使用次数: %d\n", invite.MaxUses)
			fmt.Fprintln(c.out, "注意: 邀请码只在创建时显示一次，请妥善保存。")
			return nil
		},
	}
	cmd.Flags().StringVar(&expiresRaw, "expires", "24h", "有效期（例如 24h、1d）")
	cmd.Flags().IntVar(&maxUses, "max-uses", 1, "最大使用次数")
	return cmd
}

func (c *CLI) newInviteListCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "list",
		Short: "列出邀请码",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			env, err := c.loadClientEnv(true)
			if err != nil {
				return err
			}
			invites, err := env.client.Invites(cmd.Context())
			if err != nil {
				return err
			}
			if c.jsonOut {
				return c.printJSON(protocol.InviteList{Invites: invites})
			}
			now := time.Now().UTC()
			rows := make([][]string, 0, len(invites))
			for _, inv := range invites {
				state := "有效"
				if inv.RevokedAt != nil {
					state = "已撤销"
				} else if !inv.ExpiresAt.After(now) {
					state = "已过期"
				} else if inv.UsedCount >= inv.MaxUses {
					state = "已用完"
				}
				rows = append(rows, []string{
					inv.ID, inv.CreatedBy, formatTime(inv.ExpiresAt),
					fmt.Sprintf("%d/%d", inv.UsedCount, inv.MaxUses), state, formatTime(inv.CreatedAt),
				})
			}
			c.printTable([]string{"ID", "创建者", "有效期至", "使用次数", "状态", "创建时间"}, rows)
			return nil
		},
	}
}

func (c *CLI) newInviteRevokeCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "revoke <id>",
		Short: "撤销未使用的邀请码",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			env, err := c.loadClientEnv(true)
			if err != nil {
				return err
			}
			if err := env.client.RevokeInvite(cmd.Context(), args[0]); err != nil {
				return err
			}
			if c.jsonOut {
				return c.printJSON(map[string]any{"revoked": args[0]})
			}
			fmt.Fprintf(c.out, "已撤销邀请码 %s\n", args[0])
			return nil
		},
	}
}

func (c *CLI) newAuditCmd() *cobra.Command {
	var limit int
	var cursor string
	cmd := &cobra.Command{
		Use:   "audit",
		Short: "查看审计记录（仅管理员）",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			env, err := c.loadClientEnv(true)
			if err != nil {
				return err
			}
			if limit < 1 || limit > 500 {
				return usageError("--limit 需要在 1 到 500 之间")
			}
			q := mapToValues(map[string]string{
				"limit": strconv.Itoa(limit), "cursor": cursor,
			})
			resp, err := env.client.Audit(cmd.Context(), q)
			if err != nil {
				return err
			}
			if c.jsonOut {
				return c.printJSON(resp)
			}
			rows := make([][]string, 0, len(resp.Entries))
			for _, entry := range resp.Entries {
				actor := entry.Actor
				if actor == "" {
					actor = entry.ActorType
				}
				details := "-"
				if entry.Details != nil {
					if raw, err := json.Marshal(entry.Details); err == nil {
						details = string(raw)
					}
				}
				if len([]rune(details)) > 80 {
					details = string([]rune(details)[:80]) + "..."
				}
				rows = append(rows, []string{
					formatTime(entry.CreatedAt), actor, entry.Action,
					entry.TargetType + "/" + entry.TargetID, details,
				})
			}
			c.printTable([]string{"时间", "操作者", "动作", "目标", "详情"}, rows)
			if resp.NextCursor != "" {
				fmt.Fprintf(c.out, "\n更多结果: --cursor %s\n", resp.NextCursor)
			}
			return nil
		},
	}
	cmd.Flags().IntVar(&limit, "limit", 50, "最多返回条数（1-500）")
	cmd.Flags().StringVar(&cursor, "cursor", "", "翻页游标")
	return cmd
}

func (c *CLI) newSettingsCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "settings",
		Short: "查看和修改同步默认配置",
	}
	cmd.AddCommand(&cobra.Command{
		Use:   "show",
		Short: "显示同步默认配置",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			env, err := c.loadClientEnv(true)
			if err != nil {
				return err
			}
			settings, err := env.client.Settings(cmd.Context())
			if err != nil {
				return err
			}
			if c.jsonOut {
				return c.printJSON(protocol.SettingsResponse{Settings: settings})
			}
			fmt.Fprintf(c.out, "首次回溯窗口: %d 天\n", settings.WindowDays)
			fmt.Fprintf(c.out, "每分支条数上限: %d\n", settings.MaxCommits)
			fmt.Fprintf(c.out, "定时同步间隔: %d 分钟\n", settings.IntervalMinutes)
			fmt.Fprintf(c.out, "增量重叠窗口: %d 秒\n", settings.OverlapSeconds)
			return nil
		},
	})
	cmd.AddCommand(c.newSettingsSetCmd())
	return cmd
}

func (c *CLI) newSettingsSetCmd() *cobra.Command {
	var windowDays, maxCommits, intervalMinutes, overlapSeconds int
	cmd := &cobra.Command{
		Use:   "set",
		Short: "修改同步默认配置（仅管理员）",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			env, err := c.loadClientEnv(true)
			if err != nil {
				return err
			}
			req := protocol.UpdateSettingsRequest{}
			changed := false
			if cmd.Flags().Changed("window-days") {
				v := windowDays
				req.WindowDays = &v
				changed = true
			}
			if cmd.Flags().Changed("max-commits") {
				v := maxCommits
				req.MaxCommits = &v
				changed = true
			}
			if cmd.Flags().Changed("interval-minutes") {
				v := intervalMinutes
				req.IntervalMinutes = &v
				changed = true
			}
			if cmd.Flags().Changed("overlap-seconds") {
				v := overlapSeconds
				req.OverlapSeconds = &v
				changed = true
			}
			if !changed {
				return usageError("至少需要指定一个配置项")
			}
			settings, err := env.client.UpdateSettings(cmd.Context(), req)
			if err != nil {
				return err
			}
			if c.jsonOut {
				return c.printJSON(protocol.SettingsResponse{Settings: settings})
			}
			fmt.Fprintf(c.out, "已更新同步默认配置：回溯 %d 天，每分支最多 %d 条，间隔 %d 分钟，重叠 %d 秒\n",
				settings.WindowDays, settings.MaxCommits, settings.IntervalMinutes, settings.OverlapSeconds)
			return nil
		},
	}
	cmd.Flags().IntVar(&windowDays, "window-days", 0, "首次回溯天数")
	cmd.Flags().IntVar(&maxCommits, "max-commits", 0, "每分支最多抓取条数")
	cmd.Flags().IntVar(&intervalMinutes, "interval-minutes", 0, "定时同步间隔（分钟）")
	cmd.Flags().IntVar(&overlapSeconds, "overlap-seconds", 0, "增量重叠窗口（秒）")
	return cmd
}
