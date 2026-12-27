package cli

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/signal"
	"strings"

	"github.com/spf13/cobra"

	"wherare/internal/buildinfo"
	"wherare/internal/client"
	"wherare/internal/protocol"
	"wherare/internal/store"
)

type ExitError struct {
	Code int
	Err  error
}

func (e *ExitError) Error() string {
	if e.Err == nil {
		return fmt.Sprintf("exit %d", e.Code)
	}
	return e.Err.Error()
}

func (e *ExitError) Unwrap() error { return e.Err }

func exitWith(code int, err error) error {
	return &ExitError{Code: code, Err: err}
}

func usageError(format string, args ...any) error {
	return exitWith(2, fmt.Errorf(format, args...))
}

type CLI struct {
	configPath string
	serverName string
	dataDir    string
	jsonOut    bool
	in         io.Reader
	out        io.Writer
	errOut     io.Writer
	reader     *bufio.Reader
}

func Execute() int {
	c := &CLI{in: os.Stdin, out: os.Stdout, errOut: os.Stderr}
	root := c.newRoot()
	ctx, stop := signal.NotifyContext(context.Background(), shutdownSignals()...)
	defer stop()
	if err := root.ExecuteContext(ctx); err != nil {
		return c.reportError(err)
	}
	return 0
}

func NewRoot() *cobra.Command {
	c := &CLI{in: os.Stdin, out: os.Stdout, errOut: os.Stderr}
	return c.newRoot()
}

func (c *CLI) newRoot() *cobra.Command {
	root := &cobra.Command{
		Use:           "wherare",
		Short:         "Wherare 局域网工作组与 GitHub 协作命令行工具",
		Version:       buildinfo.Version,
		SilenceUsage:  true,
		SilenceErrors: true,
	}
	root.SetOut(c.out)
	root.SetErr(c.errOut)
	root.SetVersionTemplate("Wherare {{.Version}}\n")
	root.PersistentFlags().StringVar(&c.configPath, "config", "", "客户端配置文件路径")
	root.PersistentFlags().StringVar(&c.serverName, "server", "", "服务器配置名（默认使用当前默认服务器）")
	root.PersistentFlags().BoolVar(&c.jsonOut, "json", false, "以 JSON 输出（适用于读命令和部分写命令）")
	root.SetFlagErrorFunc(func(cmd *cobra.Command, err error) error {
		return exitWith(2, err)
	})

	root.AddCommand(c.newJoinCmd())
	root.AddCommand(c.newLoginCmd())
	root.AddCommand(c.newLogoutCmd())
	root.AddCommand(c.newStatusCmd())
	root.AddCommand(c.newWhoamiCmd())
	root.AddCommand(c.newPasswdCmd())
	root.AddCommand(c.newReposCmd())
	root.AddCommand(c.newSyncCmd())
	root.AddCommand(c.newCommitsCmd())
	root.AddCommand(c.newKindGroupCmd(protocol.KindDirection, "directions", "工作方向（管理员和组长发布）"))
	root.AddCommand(c.newKindGroupCmd(protocol.KindBug, "bugs", "Bug 报告（组员可以直接提交）"))
	root.AddCommand(c.newKindGroupCmd(protocol.KindMemo, "memos", "工作备忘与意见（组员可以直接提交）"))
	root.AddCommand(c.newItemsCmd())
	root.AddCommand(c.newBoardCmd())
	root.AddCommand(c.newMembersCmd())
	root.AddCommand(c.newInvitesCmd())
	root.AddCommand(c.newAuditCmd())
	root.AddCommand(c.newSettingsCmd())
	root.AddCommand(c.newServerCmd())
	return root
}

func (c *CLI) reportError(err error) int {
	if errors.Is(err, context.Canceled) {
		fmt.Fprintln(c.errOut, "已取消")
		return 130
	}
	var exitErr *ExitError
	if errors.As(err, &exitErr) {
		if exitErr.Err != nil {
			fmt.Fprintln(c.errOut, "错误:", exitErr.Err)
		}
		return exitErr.Code
	}
	var apiErr *client.APIError
	if errors.As(err, &apiErr) {
		msg := apiErr.Message
		if msg == "" {
			msg = apiErr.Error()
		}
		if apiErr.CurrentVersion > 0 {
			msg = fmt.Sprintf("%s（当前版本: %d）", msg, apiErr.CurrentVersion)
		}
		fmt.Fprintln(c.errOut, "错误:", msg)
		return codeForAPIError(apiErr)
	}
	switch {
	case errors.Is(err, store.ErrLastAdmin):
		fmt.Fprintln(c.errOut, "错误: 必须至少保留一个可用管理员")
		return 5
	case errors.Is(err, store.ErrUsernameTaken):
		fmt.Fprintln(c.errOut, "错误: 用户名已存在")
		return 5
	case errors.Is(err, store.ErrInviteInvalid):
		fmt.Fprintln(c.errOut, "错误: 邀请码无效、已过期、已撤销或已用完")
		return 2
	case errors.Is(err, store.ErrConflict):
		fmt.Fprintln(c.errOut, "错误: 资源已存在或状态冲突")
		return 5
	case errors.Is(err, store.ErrNotFound):
		fmt.Fprintln(c.errOut, "错误: 未找到指定资源")
		return 1
	}
	if isUsageError(err) {
		fmt.Fprintln(c.errOut, "错误:", err)
		return 2
	}
	var netErr net.Error
	if errors.As(err, &netErr) {
		fmt.Fprintln(c.errOut, "错误:", err)
		return 6
	}
	if errors.Is(err, context.DeadlineExceeded) {
		fmt.Fprintln(c.errOut, "错误:", err)
		return 6
	}
	fmt.Fprintln(c.errOut, "错误:", err)
	return 1
}

func codeForAPIError(e *client.APIError) int {
	switch e.StatusCode {
	case 400, 422:
		return 2
	case 401:
		return 3
	case 403:
		return 4
	case 409:
		return 5
	case 429:
		return 1
	}
	if e.Code == "unauthenticated" {
		return 3
	}
	if e.Code == "forbidden" {
		return 4
	}
	if e.Code == "conflict" {
		return 5
	}
	if e.Code == "validation_failed" {
		return 2
	}
	if e.Code == "github_unavailable" || e.StatusCode >= 500 {
		return 6
	}
	return 1
}

func isUsageError(err error) bool {
	msg := strings.ToLower(err.Error())
	for _, needle := range []string{
		"unknown command", "unknown flag", "unknown shorthand flag",
		"flag needs an argument", "invalid argument", "requires at least",
		"requires exactly", "accepts at most", "accepts ", "arg(s)",
		"bad flag syntax", "no help topic",
	} {
		if strings.Contains(msg, needle) {
			return true
		}
	}
	return false
}
