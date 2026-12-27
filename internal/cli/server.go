package cli

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"wherare/internal/auth"
	"wherare/internal/config"
	"wherare/internal/netcfg"
	"wherare/internal/protocol"
	"wherare/internal/server"
	"wherare/internal/store"
)

var localUsernamePattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{2,31}$`)

func (c *CLI) newServerCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "server",
		Short: "服务端本机管理",
	}
	cmd.PersistentFlags().StringVar(&c.dataDir, "data", "", "服务端数据目录（默认 <用户配置目录>/wherare/server）")
	cmd.AddCommand(
		c.newServerInitCmd(),
		c.newServerRunCmd(),
		c.newServerInfoCmd(),
		c.newServerBackupCmd(),
		c.newServerRestoreCmd(),
		c.newServerUserCmd(),
		c.newServerInviteCmd(),
	)
	return cmd
}

func (c *CLI) resolveDataDir() (string, error) {
	dir, err := config.DataDir(c.dataDir)
	if err != nil {
		return "", err
	}
	return dir, nil
}

func (c *CLI) openLocalStore(ctx context.Context) (*store.Store, string, error) {
	dir, err := c.resolveDataDir()
	if err != nil {
		return nil, "", err
	}
	dbPath := filepath.Join(dir, "wherare.db")
	if _, err := os.Stat(dbPath); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, dir, exitWith(1, fmt.Errorf("数据目录 %s 尚未初始化，请先运行 wherare server init --data %q", dir, dir))
		}
		return nil, dir, err
	}
	st, err := store.Open(dbPath)
	if err != nil {
		return nil, dir, err
	}
	if err := st.Migrate(ctx); err != nil {
		_ = st.Close()
		return nil, dir, err
	}
	if _, err := st.GetGroup(ctx); err != nil {
		_ = st.Close()
		return nil, dir, exitWith(1, errors.New("数据库尚未初始化；请先运行 wherare server init"))
	}
	return st, dir, nil
}

func (c *CLI) localPassword(passwordStdin bool, prompt string, confirm bool) (string, error) {
	if passwordStdin {
		password, err := c.readRawLine()
		if err != nil {
			return "", err
		}
		if password == "" {
			return "", errors.New("密码不能为空")
		}
		return password, nil
	}
	if !c.isTTY() {
		return "", usageError("非交互模式下需要使用 --password-stdin 从标准输入提供密码")
	}
	return c.readSecret(prompt, confirm)
}

func (c *CLI) auditLocal(ctx context.Context, st *store.Store, action, targetType, targetID string, details any) error {
	if details == nil {
		details = map[string]any{}
	}
	return st.AddAudit(ctx, "local", nil, action, targetType, targetID, details, time.Now().UTC())
}

func (c *CLI) newServerInitCmd() *cobra.Command {
	var listen, groupName, username, displayName string
	var passwordStdin bool
	var sessionDays int
	var tlsNames []string
	cmd := &cobra.Command{
		Use:   "init",
		Short: "初始化服务器数据目录、管理员账号和 TLS 证书",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			dir, err := c.resolveDataDir()
			if err != nil {
				return err
			}
			username = strings.TrimSpace(username)
			if username == "" {
				if !c.isTTY() {
					return usageError("非交互模式下需要提供 --username")
				}
				username, err = c.readPrompt("管理员用户名: ")
				if err != nil {
					return err
				}
				username = strings.TrimSpace(username)
			}
			if !localUsernamePattern.MatchString(username) {
				return usageError("用户名需要 3-32 个字符，只能包含字母、数字、点、下划线和连字符，且以字母或数字开头")
			}
			if displayName == "" {
				displayName = username
			}
			if len([]rune(displayName)) > 64 {
				return usageError("显示名称不能超过 64 个字符")
			}
			password, err := c.localPassword(passwordStdin, "管理员密码: ", true)
			if err != nil {
				return err
			}
			if err := validatePasswordClient(password); err != nil {
				return usageError("%v", err)
			}
			hash, err := auth.HashPassword(password)
			if err != nil {
				return err
			}
			result, err := server.InitServer(cmd.Context(), server.InitOptions{
				DataDir: dir, Listen: listen, GroupName: groupName,
				AdminUsername: username, AdminDisplay: displayName,
				PasswordHash: hash, SessionDays: sessionDays, ExtraTLSNames: tlsNames,
			})
			if err != nil {
				return err
			}
			urls := netcfg.ShareURLs(result.Listen)
			if c.jsonOut {
				return c.printJSON(map[string]any{
					"data_dir": result.DataDir, "listen": result.Listen,
					"group_name": result.GroupName, "admin": result.Admin.Username,
					"ca_fingerprint": result.Cert.CAFingerprint, "urls": urls,
				})
			}
			fmt.Fprintf(c.out, "服务器初始化完成。\n\n")
			fmt.Fprintf(c.out, "数据目录: %s\n", result.DataDir)
			fmt.Fprintf(c.out, "监听地址: %s\n", result.Listen)
			fmt.Fprintf(c.out, "工作组: %s\n", result.GroupName)
			fmt.Fprintf(c.out, "管理员: %s\n", result.Admin.Username)
			fmt.Fprintf(c.out, "CA 指纹: %s\n", result.Cert.CAFingerprint)
			fmt.Fprintln(c.out, "连接地址:")
			for _, u := range urls {
				fmt.Fprintf(c.out, "  %s\n", u)
			}
			fmt.Fprintln(c.out, "\n下一步:")
			fmt.Fprintf(c.out, "  wherare server run --data %q\n", result.DataDir)
			fmt.Fprintln(c.out, "客户端加入时需要确认上面的 CA 指纹。服务器默认只面向局域网，请配置防火墙，不要直接暴露到公网。")
			return nil
		},
	}
	cmd.Flags().StringVar(&listen, "listen", config.DefaultServerConfig().Listen, "监听地址，例如 0.0.0.0:7443")
	cmd.Flags().StringVar(&groupName, "group", config.DefaultServerConfig().GroupName, "工作组名称")
	cmd.Flags().StringVar(&username, "username", "", "管理员用户名")
	cmd.Flags().StringVar(&displayName, "display-name", "", "管理员显示名称")
	cmd.Flags().BoolVar(&passwordStdin, "password-stdin", false, "从标准输入读取管理员密码")
	cmd.Flags().IntVar(&sessionDays, "session-days", 30, "登录会话有效天数（1-3650）")
	cmd.Flags().StringArrayVar(&tlsNames, "tls-name", nil, "额外加入服务器证书 SAN 的主机名（可重复）")
	return cmd
}

func (c *CLI) newServerRunCmd() *cobra.Command {
	var listen string
	var logJSON bool
	cmd := &cobra.Command{
		Use:   "run",
		Short: "在前台运行服务器（Windows 可用任务计划程序托管）",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			dir, err := c.resolveDataDir()
			if err != nil {
				return err
			}
			var handler slog.Handler
			options := &slog.HandlerOptions{Level: slog.LevelInfo}
			if logJSON {
				handler = slog.NewJSONHandler(c.errOut, options)
			} else {
				handler = slog.NewTextHandler(c.errOut, options)
			}
			log := slog.New(handler)
			slog.SetDefault(log)
			return server.Run(cmd.Context(), server.RunOptions{
				DataDir: dir, Listen: listen, Logger: log,
			})
		},
	}
	cmd.Flags().StringVar(&listen, "listen", "", "临时覆盖监听地址（默认使用初始化时保存的值）")
	cmd.Flags().BoolVar(&logJSON, "log-json", false, "使用 JSON 日志格式")
	return cmd
}

type serverInfoOutput struct {
	DataDir           string              `json:"data_dir"`
	Listen            string              `json:"listen"`
	Group             protocol.Group      `json:"group"`
	ActiveAdmins      int                 `json:"active_admins"`
	Members           int                 `json:"members"`
	Repos             int                 `json:"repos"`
	Invites           int                 `json:"invites"`
	URLs              []string            `json:"urls"`
	CAFingerprint     string              `json:"ca_fingerprint"`
	ServerFingerprint string              `json:"server_fingerprint"`
	ServerCertExpires time.Time           `json:"server_cert_expires_at"`
	Cert              netcfg.CertInfo     `json:"certificate"`
	Config            config.ServerConfig `json:"config"`
}

func (c *CLI) newServerInfoCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "info",
		Short: "显示服务器地址、CA 指纹和基本统计",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			st, dir, err := c.openLocalStore(ctx)
			if err != nil {
				return err
			}
			defer st.Close()
			cfg, err := config.LoadServerConfig(dir)
			if err != nil {
				return err
			}
			group, err := st.GetGroup(ctx)
			if err != nil {
				return err
			}
			admins, err := st.CountActiveAdmins(ctx)
			if err != nil {
				return err
			}
			members, err := st.ListMembers(ctx)
			if err != nil {
				return err
			}
			repos, err := st.ListRepos(ctx, group.ID)
			if err != nil {
				return err
			}
			invites, err := st.ListInvites(ctx)
			if err != nil {
				return err
			}
			cert, err := netcfg.InspectCertificate(dir)
			if err != nil {
				return err
			}
			urls := netcfg.ShareURLs(cfg.Listen)
			out := serverInfoOutput{
				DataDir: dir, Listen: cfg.Listen, Group: group, ActiveAdmins: admins,
				Members: len(members), Repos: len(repos), Invites: len(invites),
				URLs: urls, CAFingerprint: cert.CAFingerprint,
				ServerFingerprint: cert.ServerFingerprint,
				ServerCertExpires: cert.ServerExpiresAt, Cert: cert, Config: cfg,
			}
			if c.jsonOut {
				return c.printJSON(out)
			}
			fmt.Fprintf(c.out, "数据目录: %s\n", out.DataDir)
			fmt.Fprintf(c.out, "工作组: %s (#%d)\n", out.Group.Name, out.Group.ID)
			fmt.Fprintf(c.out, "监听地址: %s\n", out.Listen)
			fmt.Fprintln(c.out, "连接地址:")
			for _, u := range out.URLs {
				fmt.Fprintf(c.out, "  %s\n", u)
			}
			fmt.Fprintf(c.out, "CA 指纹: %s\n", out.CAFingerprint)
			fmt.Fprintf(c.out, "服务器证书指纹: %s\n", out.ServerFingerprint)
			fmt.Fprintf(c.out, "服务器证书到期: %s\n", out.ServerCertExpires.Local().Format("2006-01-02 15:04"))
			fmt.Fprintf(c.out, "会话有效期: %d 天\n", out.Config.SessionDays)
			fmt.Fprintf(c.out, "账号: %d 个成员，%d 个可用管理员\n", out.Members, out.ActiveAdmins)
			fmt.Fprintf(c.out, "仓库: %d 个，邀请码: %d 个\n", out.Repos, out.Invites)
			return nil
		},
	}
}

func (c *CLI) newServerBackupCmd() *cobra.Command {
	var outPath string
	var force bool
	cmd := &cobra.Command{
		Use:   "backup",
		Short: "备份数据库、配置和 TLS 证书",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			if strings.TrimSpace(outPath) == "" {
				return usageError("必须使用 --out 指定备份文件路径")
			}
			dir, err := c.resolveDataDir()
			if err != nil {
				return err
			}
			if _, err := os.Stat(outPath); err == nil && !force {
				if !c.isTTY() {
					return usageError("备份文件已存在；非交互模式下需要 --force 覆盖")
				}
				ok, err := c.confirm(fmt.Sprintf("备份文件 %s 已存在，覆盖？", outPath), false)
				if err != nil {
					return err
				}
				if !ok {
					fmt.Fprintln(c.out, "已取消")
					return nil
				}
			}
			if err := server.Backup(cmd.Context(), dir, outPath); err != nil {
				return err
			}
			if c.jsonOut {
				return c.printJSON(map[string]any{"backup": outPath, "data_dir": dir})
			}
			fmt.Fprintf(c.out, "备份完成: %s\n", outPath)
			fmt.Fprintln(c.out, "备份包含数据库和 TLS 私钥，请像保护密码一样保护它。")
			return nil
		},
	}
	cmd.Flags().StringVar(&outPath, "out", "", "备份文件路径（.tar.gz）")
	cmd.Flags().BoolVar(&force, "force", false, "覆盖已存在的备份文件")
	return cmd
}

func (c *CLI) newServerRestoreCmd() *cobra.Command {
	var inPath string
	var force bool
	cmd := &cobra.Command{
		Use:   "restore",
		Short: "从备份恢复数据目录（必须先停止服务器）",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			if strings.TrimSpace(inPath) == "" {
				return usageError("必须使用 --in 指定备份文件路径")
			}
			dir, err := c.resolveDataDir()
			if err != nil {
				return err
			}
			if _, err := os.Stat(dir); err == nil && !force {
				entries, _ := os.ReadDir(dir)
				if len(entries) > 0 {
					if !c.isTTY() {
						return usageError("目标数据目录不是空的；非交互模式下需要 --force")
					}
					ok, err := c.confirm(fmt.Sprintf("目标数据目录 %s 非空，原数据会被移动到带 .pre-restore- 后缀的目录。继续？", dir), false)
					if err != nil {
						return err
					}
					if !ok {
						fmt.Fprintln(c.out, "已取消")
						return nil
					}
					force = true
				}
			}
			oldPath, err := server.Restore(cmd.Context(), inPath, dir, force)
			if err != nil {
				return err
			}
			if c.jsonOut {
				return c.printJSON(map[string]any{"data_dir": dir, "previous_data_dir": oldPath})
			}
			fmt.Fprintf(c.out, "恢复完成: %s\n", dir)
			if oldPath != "" {
				fmt.Fprintf(c.out, "原数据目录已移动到: %s\n", oldPath)
			}
			fmt.Fprintf(c.out, "运行 `wherare server run --data %q` 启动服务器。\n", dir)
			return nil
		},
	}
	cmd.Flags().StringVar(&inPath, "in", "", "备份文件路径（.tar.gz）")
	cmd.Flags().BoolVar(&force, "force", false, "覆盖非空的目标数据目录")
	return cmd
}

func (c *CLI) newServerUserCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "user",
		Short: "管理本地账号",
	}
	cmd.AddCommand(
		c.newServerUserListCmd(),
		c.newServerUserAddCmd(),
		c.newServerUserPasswdCmd(),
		c.newServerUserToggleCmd("disable", false),
		c.newServerUserToggleCmd("enable", true),
		c.newServerPromoteCmd("promote", true),
		c.newServerPromoteCmd("demote", false),
	)
	return cmd
}

func (c *CLI) newServerUserListCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "list",
		Short: "列出所有账号",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			st, _, err := c.openLocalStore(cmd.Context())
			if err != nil {
				return err
			}
			defer st.Close()
			members, err := st.ListMembers(cmd.Context())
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
					roleLabel(m.Role), state, formatTime(m.CreatedAt),
				})
			}
			c.printTable([]string{"ID", "用户名", "显示名称", "角色", "状态", "创建时间"}, rows)
			return nil
		},
	}
}

func (c *CLI) newServerUserAddCmd() *cobra.Command {
	var displayName string
	var admin, leader, passwordStdin bool
	cmd := &cobra.Command{
		Use:   "add <用户名>",
		Short: "添加账号",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			username := strings.TrimSpace(args[0])
			if !localUsernamePattern.MatchString(username) {
				return usageError("用户名需要 3-32 个字符，只能包含字母、数字、点、下划线和连字符，且以字母或数字开头")
			}
			if displayName == "" {
				displayName = username
			}
			if len([]rune(displayName)) > 64 {
				return usageError("显示名称不能超过 64 个字符")
			}
			password, err := c.localPassword(passwordStdin, "密码: ", true)
			if err != nil {
				return err
			}
			if err := validatePasswordClient(password); err != nil {
				return usageError("%v", err)
			}
			hash, err := auth.HashPassword(password)
			if err != nil {
				return err
			}
			st, _, err := c.openLocalStore(cmd.Context())
			if err != nil {
				return err
			}
			defer st.Close()
			group, err := st.GetGroup(cmd.Context())
			if err != nil {
				return err
			}
			role := protocol.RoleMember
			if leader || admin {
				role = protocol.RoleLeader
			}
			user, err := st.CreateUser(cmd.Context(), group.ID, username, displayName, hash, admin, role, time.Now().UTC())
			if err != nil {
				return err
			}
			if err := c.auditLocal(cmd.Context(), st, "user.add", "user", strconv.FormatInt(user.ID, 10),
				map[string]any{"username": user.Username, "admin": admin, "role": role}); err != nil {
				return err
			}
			if c.jsonOut {
				return c.printJSON(user)
			}
			fmt.Fprintf(c.out, "已添加账号 %s (#%d, %s)\n", user.Username, user.ID, roleLabel(role))
			return nil
		},
	}
	cmd.Flags().StringVar(&displayName, "display-name", "", "显示名称")
	cmd.Flags().BoolVar(&admin, "admin", false, "创建管理员账号")
	cmd.Flags().BoolVar(&leader, "leader", false, "设为组长")
	cmd.Flags().BoolVar(&passwordStdin, "password-stdin", false, "从标准输入读取密码")
	return cmd
}

func (c *CLI) newServerUserPasswdCmd() *cobra.Command {
	var passwordStdin bool
	cmd := &cobra.Command{
		Use:   "passwd <用户名>",
		Short: "重置账号密码并注销该账号的所有会话",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			password, err := c.localPassword(passwordStdin, "新密码: ", true)
			if err != nil {
				return err
			}
			if err := validatePasswordClient(password); err != nil {
				return usageError("%v", err)
			}
			hash, err := auth.HashPassword(password)
			if err != nil {
				return err
			}
			st, _, err := c.openLocalStore(cmd.Context())
			if err != nil {
				return err
			}
			defer st.Close()
			u, err := st.GetUserAuthByUsername(cmd.Context(), args[0])
			if err != nil {
				return err
			}
			if err := st.UpdatePasswordHash(cmd.Context(), u.User.ID, hash); err != nil {
				return err
			}
			if err := st.RevokeUserSessionsExcept(cmd.Context(), u.User.ID, "", time.Now().UTC()); err != nil {
				return err
			}
			if err := c.auditLocal(cmd.Context(), st, "user.passwd", "user", strconv.FormatInt(u.User.ID, 10),
				map[string]any{"username": u.User.Username}); err != nil {
				return err
			}
			if c.jsonOut {
				return c.printJSON(map[string]any{"username": u.User.Username, "password_reset": true})
			}
			fmt.Fprintf(c.out, "已重置 %s 的密码并注销其所有会话\n", u.User.Username)
			return nil
		},
	}
	cmd.Flags().BoolVar(&passwordStdin, "password-stdin", false, "从标准输入读取密码")
	return cmd
}

func (c *CLI) newServerUserToggleCmd(name string, enable bool) *cobra.Command {
	short := "停用账号"
	if enable {
		short = "启用账号"
	}
	return &cobra.Command{
		Use:   name + " <用户名>",
		Short: short,
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			st, _, err := c.openLocalStore(cmd.Context())
			if err != nil {
				return err
			}
			defer st.Close()
			u, err := st.GetUserAuthByUsername(cmd.Context(), args[0])
			if err != nil {
				return err
			}
			if err := st.SetUserDisabled(cmd.Context(), u.User.ID, !enable, time.Now().UTC()); err != nil {
				return err
			}
			action := "user.disable"
			if enable {
				action = "user.enable"
			}
			if err := c.auditLocal(cmd.Context(), st, action, "user", strconv.FormatInt(u.User.ID, 10),
				map[string]any{"username": u.User.Username}); err != nil {
				return err
			}
			if c.jsonOut {
				return c.printJSON(map[string]any{"username": u.User.Username, "disabled": !enable})
			}
			if enable {
				fmt.Fprintf(c.out, "已启用账号 %s\n", u.User.Username)
			} else {
				fmt.Fprintf(c.out, "已停用账号 %s\n", u.User.Username)
			}
			return nil
		},
	}
}

func (c *CLI) newServerPromoteCmd(name string, promote bool) *cobra.Command {
	short := "设为管理员"
	if !promote {
		short = "撤销管理员"
	}
	return &cobra.Command{
		Use:   name + " <用户名>",
		Short: short,
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			st, _, err := c.openLocalStore(cmd.Context())
			if err != nil {
				return err
			}
			defer st.Close()
			u, err := st.GetUserAuthByUsername(cmd.Context(), args[0])
			if err != nil {
				return err
			}
			if err := st.SetUserAdmin(cmd.Context(), u.User.ID, promote); err != nil {
				return err
			}
			action := "user.demote"
			if promote {
				action = "user.promote"
			}
			if err := c.auditLocal(cmd.Context(), st, action, "user", strconv.FormatInt(u.User.ID, 10),
				map[string]any{"username": u.User.Username}); err != nil {
				return err
			}
			if c.jsonOut {
				return c.printJSON(map[string]any{"username": u.User.Username, "is_admin": promote})
			}
			if promote {
				fmt.Fprintf(c.out, "%s 已设为管理员\n", u.User.Username)
			} else {
				fmt.Fprintf(c.out, "%s 的管理员权限已撤销\n", u.User.Username)
			}
			return nil
		},
	}
}

func (c *CLI) newServerInviteCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "invite",
		Short: "在服务器本机管理邀请码",
	}
	cmd.AddCommand(c.newLocalInviteCreateCmd(), c.newLocalInviteListCmd(), c.newLocalInviteRevokeCmd())
	return cmd
}

func (c *CLI) newLocalInviteCreateCmd() *cobra.Command {
	var expiresRaw string
	var maxUses int
	cmd := &cobra.Command{
		Use:   "create",
		Short: "创建邀请码",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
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
			st, _, err := c.openLocalStore(cmd.Context())
			if err != nil {
				return err
			}
			defer st.Close()
			group, err := st.GetGroup(cmd.Context())
			if err != nil {
				return err
			}
			code, err := auth.GenerateInviteCode()
			if err != nil {
				return err
			}
			id, err := auth.RandomID("inv_")
			if err != nil {
				return err
			}
			now := time.Now().UTC()
			expiresAt := now.Add(expires)
			if err := st.CreateInvite(cmd.Context(), id, group.ID, auth.HashInviteCode(code), nil,
				expiresAt, maxUses, now); err != nil {
				return err
			}
			if err := c.auditLocal(cmd.Context(), st, "invite.create", "invite", id,
				map[string]any{"max_uses": maxUses, "expires_at": expiresAt}); err != nil {
				return err
			}
			invite := protocol.Invite{
				ID: id, CreatedBy: "local", ExpiresAt: expiresAt, MaxUses: maxUses,
				UsedCount: 0, CreatedAt: now, Code: code,
			}
			if c.jsonOut {
				return c.printJSON(invite)
			}
			fmt.Fprintf(c.out, "邀请码: %s\n", code)
			fmt.Fprintf(c.out, "有效期至: %s\n", formatTime(expiresAt))
			fmt.Fprintf(c.out, "最多使用次数: %d\n", maxUses)
			fmt.Fprintln(c.out, "注意: 邀请码只在创建时显示一次，请妥善保存。")
			return nil
		},
	}
	cmd.Flags().StringVar(&expiresRaw, "expires", "24h", "有效期（例如 24h、1d）")
	cmd.Flags().IntVar(&maxUses, "max-uses", 1, "最大使用次数")
	return cmd
}

func (c *CLI) newLocalInviteListCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "list",
		Short: "列出邀请码",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			st, _, err := c.openLocalStore(cmd.Context())
			if err != nil {
				return err
			}
			defer st.Close()
			invites, err := st.ListInvites(cmd.Context())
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
					fmt.Sprintf("%d/%d", inv.UsedCount, inv.MaxUses), state,
				})
			}
			c.printTable([]string{"ID", "创建者", "有效期至", "使用次数", "状态"}, rows)
			return nil
		},
	}
}

func (c *CLI) newLocalInviteRevokeCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "revoke <id>",
		Short: "撤销未使用的邀请码",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			st, _, err := c.openLocalStore(cmd.Context())
			if err != nil {
				return err
			}
			defer st.Close()
			if err := st.RevokeInvite(cmd.Context(), args[0], time.Now().UTC()); err != nil {
				return err
			}
			if err := c.auditLocal(cmd.Context(), st, "invite.revoke", "invite", args[0], nil); err != nil {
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
