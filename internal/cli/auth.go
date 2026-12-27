package cli

import (
	"context"
	"encoding/pem"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"wherare/internal/client"
	"wherare/internal/config"
	"wherare/internal/netcfg"
	"wherare/internal/protocol"
)

var serverNamePattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,31}$`)

func (c *CLI) newJoinCmd() *cobra.Command {
	var name, fingerprint, username, displayName, invite string
	var register, force bool
	cmd := &cobra.Command{
		Use:   "join <https://服务器:端口>",
		Short: "加入一个 Wherare 工作组服务器",
		Long:  "连接服务器并显示 CA 指纹，确认后保存该证书；随后登录已有账号或使用邀请码注册。",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			if ctx == nil {
				ctx = context.Background()
			}
			if strings.TrimSpace(name) == "" {
				name = "default"
			}
			if !serverNamePattern.MatchString(name) {
				return usageError("服务器配置名只能包含字母、数字、点、下划线和连字符，且不超过 32 个字符")
			}
			normalized, addr, err := normalizeServerURL(args[0])
			if err != nil {
				return usageError("%v", err)
			}
			chain, err := netcfg.FetchChains(addr, 10*time.Second)
			if err != nil {
				return exitWith(6, err)
			}
			caCert, err := netcfg.CAFromChain(chain)
			if err != nil {
				return exitWith(6, err)
			}
			caFP := netcfg.Fingerprint(caCert)
			if fingerprint != "" {
				if normalizeFingerprint(fingerprint) != normalizeFingerprint(caFP) {
					return exitWith(6, fmt.Errorf("服务器 CA 指纹不匹配：期望 %s，实际 %s", fingerprint, caFP))
				}
			} else {
				if !c.isTTY() {
					return exitWith(2, errors.New("非交互模式下需要提供 --fingerprint <CA指纹>"))
				}
				fmt.Fprintln(c.out, "服务器提供的证书:")
				fmt.Fprintf(c.out, "  CA 指纹:     %s\n", caFP)
				for _, cert := range chain {
					fmt.Fprintf(c.out, "  %s 指纹: %s\n", cert.Subject.CommonName, netcfg.Fingerprint(cert))
				}
				ok, err := c.confirm("请确认 CA 指纹与服务器本机 wherare server info 显示的一致", false)
				if err != nil {
					return err
				}
				if !ok {
					return errors.New("已取消加入")
				}
			}

			configPath, err := config.ClientConfigPath(c.configPath)
			if err != nil {
				return err
			}
			cfg, err := config.LoadClientConfig(configPath)
			if err != nil {
				return err
			}
			if _, exists := cfg.Servers[name]; exists && !force {
				return exitWith(1, fmt.Errorf("服务器配置名 %q 已存在；请换一个 --name，或加 --force 重新加入", name))
			}
			caFile := name + ".ca.crt"
			caPath := filepath.Join(filepath.Dir(configPath), caFile)
			if err := os.MkdirAll(filepath.Dir(configPath), 0o700); err != nil {
				return err
			}
			caPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: caCert.Raw})
			if err := writePrivateFile(caPath, caPEM); err != nil {
				return err
			}
			entry := config.ClientServer{
				URL: normalized, CAFile: caFile, Fingerprint: caFP, Username: username,
			}
			cfg.Servers[name] = entry
			if cfg.DefaultServer == "" || name == "default" {
				cfg.DefaultServer = name
			}
			if err := config.SaveClientConfig(configPath, cfg); err != nil {
				return err
			}
			if force {
				tokenPath := config.TokenStorePath(configPath)
				if tokens, err := config.LoadTokenStore(tokenPath); err == nil {
					delete(tokens.Tokens, name)
					_ = config.SaveTokenStore(tokenPath, tokens)
				}
			}

			cl, err := client.New(normalized, caPEM, "")
			if err != nil {
				return err
			}
			if !register && invite != "" {
				register = true
			}
			if c.isTTY() && !cmd.Flags().Changed("register") && invite == "" {
				yes, err := c.confirm("使用邀请码注册新账号？（选择否则登录已有账号）", false)
				if err != nil {
					return err
				}
				register = yes
			}
			if register {
				if strings.TrimSpace(invite) == "" {
					if !c.isTTY() {
						return exitWith(2, errors.New("注册新账号需要提供 --invite <邀请码>"))
					}
					invite, err = c.readPrompt("邀请码: ")
					if err != nil {
						return err
					}
				}
			}
			if strings.TrimSpace(username) == "" {
				if !c.isTTY() {
					return exitWith(2, errors.New("非交互模式下需要提供 --username"))
				}
				username, err = c.readPrompt("用户名: ")
				if err != nil {
					return err
				}
			}
			username = strings.TrimSpace(username)
			password, err := c.readSecret("密码: ", register)
			if err != nil {
				return err
			}
			if register {
				if err := validatePasswordClient(password); err != nil {
					return usageError("%v", err)
				}
			}
			var resp protocol.AuthResponse
			if register {
				if displayName == "" {
					displayName = username
				}
				resp, err = cl.Register(ctx, protocol.RegisterRequest{
					Username: username, DisplayName: displayName,
					Password: password, InviteCode: invite,
				})
			} else {
				resp, err = cl.Login(ctx, username, password)
			}
			if err != nil {
				return err
			}
			tokenPath := config.TokenStorePath(configPath)
			tokens, err := config.LoadTokenStore(tokenPath)
			if err != nil {
				return err
			}
			tokens.Tokens[name] = resp.Token
			if err := config.SaveTokenStore(tokenPath, tokens); err != nil {
				return err
			}
			entry.Username = resp.User.Username
			cfg.Servers[name] = entry
			if cfg.DefaultServer == "" {
				cfg.DefaultServer = name
			}
			if err := config.SaveClientConfig(configPath, cfg); err != nil {
				return err
			}
			if !c.jsonOut {
				fmt.Fprintf(c.out, "已加入服务器 %s (%s)\n", name, normalized)
			}
			c.printAuthSummary(resp, name, normalized)
			return nil
		},
	}
	cmd.Flags().StringVar(&name, "name", "default", "本地服务器配置名")
	cmd.Flags().StringVar(&fingerprint, "fingerprint", "", "预先确认的 CA 指纹（非交互模式必需）")
	cmd.Flags().StringVar(&username, "username", "", "用户名")
	cmd.Flags().StringVar(&displayName, "display-name", "", "显示名称（注册时使用）")
	cmd.Flags().StringVar(&invite, "invite", "", "邀请码（提供后使用注册流程）")
	cmd.Flags().BoolVar(&register, "register", false, "注册新账号而不是登录已有账号")
	cmd.Flags().BoolVar(&force, "force", false, "覆盖已有的同名服务器配置")
	return cmd
}

func (c *CLI) newLoginCmd() *cobra.Command {
	var username string
	cmd := &cobra.Command{
		Use:   "login",
		Short: "登录已加入的服务器",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			env, err := c.loadClientEnv(false)
			if err != nil {
				return err
			}
			if strings.TrimSpace(username) == "" {
				username = env.server.Username
			}
			if username == "" {
				if !c.isTTY() {
					return usageError("非交互模式下需要提供 --username")
				}
				username, err = c.readPrompt("用户名: ")
				if err != nil {
					return err
				}
			}
			password, err := c.readSecret("密码: ", false)
			if err != nil {
				return err
			}
			resp, err := env.client.Login(cmd.Context(), strings.TrimSpace(username), password)
			if err != nil {
				return err
			}
			if err := env.saveToken(resp.Token); err != nil {
				return err
			}
			entry := env.server
			entry.Username = resp.User.Username
			if err := env.saveServer(entry, false); err != nil {
				return err
			}
			c.printAuthSummary(resp, env.name, env.server.URL)
			return nil
		},
	}
	cmd.Flags().StringVar(&username, "username", "", "用户名（默认使用上次登录的用户名）")
	return cmd
}

func (c *CLI) newLogoutCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "logout",
		Short: "退出登录并清除本地会话令牌",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			env, err := c.loadClientEnv(false)
			if err != nil {
				return err
			}
			if env.token == "" {
				if c.jsonOut {
					return c.printJSON(map[string]any{"logged_out": true})
				}
				fmt.Fprintln(c.out, "当前未登录")
				return nil
			}
			logoutErr := env.client.Logout(cmd.Context())
			if logoutErr != nil {
				var apiErr *client.APIError
				if !errors.As(logoutErr, &apiErr) || apiErr.StatusCode != 401 {
					_ = env.saveToken("")
					return fmt.Errorf("本地令牌已清除，但服务器注销失败: %w", logoutErr)
				}
			}
			if err := env.saveToken(""); err != nil {
				return err
			}
			if c.jsonOut {
				return c.printJSON(map[string]any{"logged_out": true})
			}
			fmt.Fprintln(c.out, "已退出登录")
			return nil
		},
	}
}

type statusOutput struct {
	Server string               `json:"server"`
	URL    string               `json:"url"`
	Health protocol.Health      `json:"health"`
	Auth   *protocol.MeResponse `json:"auth,omitempty"`
}

func (c *CLI) newStatusCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "status",
		Short: "显示服务器连接、GitHub 模式和登录状态",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			env, err := c.loadClientEnv(false)
			if err != nil {
				return err
			}
			health, err := env.client.Health(cmd.Context())
			if err != nil {
				return err
			}
			var me *protocol.MeResponse
			if env.token != "" {
				resp, err := env.client.Me(cmd.Context())
				if err != nil {
					return err
				}
				me = &resp
			}
			if c.jsonOut {
				return c.printJSON(statusOutput{Server: env.name, URL: env.server.URL, Health: health, Auth: me})
			}
			fmt.Fprintf(c.out, "服务器: %s (%s)\n", env.name, env.server.URL)
			fmt.Fprintf(c.out, "服务: %s %s，协议版本 %d\n", health.Name, health.Version, health.Protocol)
			if health.GitHubTokenConfigured {
				fmt.Fprintln(c.out, "GitHub: 已配置 Token（认证模式）")
			} else {
				fmt.Fprintln(c.out, "GitHub: 未配置 Token（匿名模式，只适合少量公共仓库）")
			}
			if me == nil {
				fmt.Fprintln(c.out, "登录状态: 未登录")
			} else {
				fmt.Fprintf(c.out, "登录状态: %s (%s) @ %s\n", me.User.Username, roleLabel(me.Role), me.Group.Name)
			}
			return nil
		},
	}
}

func (c *CLI) newWhoamiCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "whoami",
		Short: "显示当前登录用户",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			env, err := c.loadClientEnv(true)
			if err != nil {
				return err
			}
			me, err := env.client.Me(cmd.Context())
			if err != nil {
				return err
			}
			if c.jsonOut {
				return c.printJSON(me)
			}
			fmt.Fprintf(c.out, "%s (%s) @ %s\n", me.User.Username, roleLabel(me.Role), me.Group.Name)
			return nil
		},
	}
}

func (c *CLI) newPasswdCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "passwd",
		Short: "修改当前账号密码",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			env, err := c.loadClientEnv(true)
			if err != nil {
				return err
			}
			oldPassword, err := c.readSecret("当前密码: ", false)
			if err != nil {
				return err
			}
			newPassword, err := c.readSecret("新密码: ", true)
			if err != nil {
				return err
			}
			if err := validatePasswordClient(newPassword); err != nil {
				return usageError("%v", err)
			}
			if err := env.client.ChangePassword(cmd.Context(), oldPassword, newPassword); err != nil {
				return err
			}
			if c.jsonOut {
				return c.printJSON(map[string]any{"password_changed": true})
			}
			fmt.Fprintln(c.out, "密码已修改，其他会话已失效")
			return nil
		},
	}
}

func writePrivateFile(path string, data []byte) error {
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return err
	}
	if err := os.Chmod(tmp, 0o600); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}
