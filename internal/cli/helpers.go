package cli

import (
	"bufio"
	"context"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jedib0t/go-pretty/v6/table"
	"golang.org/x/term"

	"wherare/internal/buildinfo"
	"wherare/internal/client"
	"wherare/internal/config"
	"wherare/internal/netcfg"
	"wherare/internal/protocol"
)

func (c *CLI) isTTY() bool {
	f, ok := c.in.(*os.File)
	return ok && term.IsTerminal(int(f.Fd()))
}

func (c *CLI) buffered() *bufio.Reader {
	// A single cached reader is important when multiple lines are piped in.
	if c.reader == nil {
		c.reader = bufio.NewReader(c.in)
	}
	return c.reader
}

func (c *CLI) readRawLine() (string, error) {
	line, err := c.buffered().ReadString('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		return "", err
	}
	if line == "" && errors.Is(err, io.EOF) {
		return "", errors.New("需要从标准输入读取内容，但输入已结束")
	}
	return strings.TrimRight(line, "\r\n"), nil
}

func (c *CLI) readPrompt(prompt string) (string, error) {
	if c.isTTY() {
		fmt.Fprint(c.out, prompt)
	}
	return c.readRawLine()
}

func (c *CLI) readSecret(prompt string, confirm bool) (string, error) {
	if c.isTTY() {
		f, ok := c.in.(*os.File)
		if !ok {
			return "", errors.New("当前输入不是终端")
		}
		fmt.Fprint(c.out, prompt)
		raw, err := term.ReadPassword(int(f.Fd()))
		fmt.Fprintln(c.out)
		if err != nil {
			return "", err
		}
		secret := string(raw)
		if secret == "" {
			return "", errors.New("密码不能为空")
		}
		if confirm {
			fmt.Fprint(c.out, "再次输入密码: ")
			raw2, err := term.ReadPassword(int(f.Fd()))
			fmt.Fprintln(c.out)
			if err != nil {
				return "", err
			}
			if string(raw2) != secret {
				return "", errors.New("两次输入的密码不一致")
			}
		}
		return secret, nil
	}
	secret, err := c.readRawLine()
	if err != nil {
		return "", err
	}
	if secret == "" {
		return "", errors.New("密码不能为空")
	}
	return secret, nil
}

func (c *CLI) confirm(prompt string, defaultYes bool) (bool, error) {
	suffix := "[y/N]"
	if defaultYes {
		suffix = "[Y/n]"
	}
	for {
		line, err := c.readPrompt(prompt + " " + suffix + " ")
		if err != nil {
			return false, err
		}
		line = strings.ToLower(strings.TrimSpace(line))
		if line == "" {
			return defaultYes, nil
		}
		switch line {
		case "y", "yes":
			return true, nil
		case "n", "no":
			return false, nil
		}
		if !c.isTTY() {
			return false, errors.New("请输入 y 或 n")
		}
	}
}

func (c *CLI) printJSON(v any) error {
	encoder := json.NewEncoder(c.out)
	encoder.SetIndent("", "  ")
	encoder.SetEscapeHTML(false)
	return encoder.Encode(v)
}

func (c *CLI) printTable(headers []string, rows [][]string) {
	t := table.NewWriter()
	t.SetOutputMirror(c.out)
	t.SetStyle(table.StyleLight)
	t.Style().Options.SeparateRows = false
	t.AppendHeader(stringsToRow(headers))
	for _, row := range rows {
		t.AppendRow(stringsToRow(row))
	}
	t.Render()
}

func stringsToRow(values []string) table.Row {
	row := make(table.Row, len(values))
	for i, v := range values {
		row[i] = v
	}
	return row
}

func formatTime(t time.Time) string {
	if t.IsZero() {
		return "-"
	}
	return t.Local().Format("2006-01-02 15:04")
}

func formatDuration(seconds int64) string {
	d := time.Duration(seconds) * time.Second
	return d.Round(time.Second).String()
}

func mapToValues(values map[string]string) url.Values {
	out := url.Values{}
	for k, v := range values {
		if v != "" {
			out.Set(k, v)
		}
	}
	return out
}

func shortSHA(sha string) string {
	if len(sha) > 7 {
		return sha[:7]
	}
	return sha
}

func priorityLabel(p string) string {
	switch p {
	case protocol.PriorityLow:
		return "低"
	case protocol.PriorityNormal:
		return "普通"
	case protocol.PriorityHigh:
		return "高"
	case protocol.PriorityUrgent:
		return "紧急"
	}
	return p
}

func statusLabel(kind, status string) string {
	switch kind {
	case protocol.KindDirection:
		switch status {
		case protocol.StatusDirectionActive:
			return "进行中"
		case protocol.StatusDirectionPaused:
			return "暂停"
		case protocol.StatusDirectionDone:
			return "已完成"
		}
	case protocol.KindBug:
		switch status {
		case protocol.StatusBugOpen:
			return "待处理"
		case protocol.StatusBugInProgress:
			return "处理中"
		case protocol.StatusBugFixed:
			return "已修复"
		case protocol.StatusBugWontFix:
			return "不修复"
		}
	case protocol.KindMemo:
		switch status {
		case protocol.StatusMemoActive:
			return "有效"
		case protocol.StatusMemoArchived:
			return "已归档"
		}
	}
	return status
}

func roleLabel(role string) string {
	switch role {
	case protocol.RoleAdmin:
		return "管理员"
	case protocol.RoleLeader:
		return "组长"
	case protocol.RoleMember:
		return "组员"
	}
	return role
}

func kindLabel(kind string) string {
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

var durationPattern = regexp.MustCompile(`^(\d+)([smhdw])$`)

func parseDurationArg(value string) (time.Duration, error) {
	value = strings.TrimSpace(value)
	if d, err := time.ParseDuration(value); err == nil {
		return d, nil
	}
	if m := durationPattern.FindStringSubmatch(value); m != nil {
		n, err := strconv.ParseInt(m[1], 10, 64)
		if err != nil {
			return 0, err
		}
		switch m[2] {
		case "s":
			return time.Duration(n) * time.Second, nil
		case "m":
			return time.Duration(n) * time.Minute, nil
		case "h":
			return time.Duration(n) * time.Hour, nil
		case "d":
			return time.Duration(n) * 24 * time.Hour, nil
		case "w":
			return time.Duration(n) * 7 * 24 * time.Hour, nil
		}
	}
	return 0, fmt.Errorf("无效的时间长度 %q（示例: 30d、12h、2026-01-01）", value)
}

func parseTimeArg(value string, now time.Time) (*time.Time, error) {
	value = strings.TrimSpace(value)
	if value == "" {
		return nil, nil
	}
	if t, err := time.Parse(time.RFC3339Nano, value); err == nil {
		t = t.UTC()
		return &t, nil
	}
	if t, err := time.Parse("2006-01-02", value); err == nil {
		t = t.UTC()
		return &t, nil
	}
	if d, err := parseDurationArg(value); err == nil {
		t := now.Add(-d).UTC()
		return &t, nil
	}
	return nil, fmt.Errorf("无效的时间 %q（示例: 30d、2026-01-01、2026-01-01T12:00:00Z）", value)
}

type clientEnv struct {
	configPath string
	config     config.ClientConfig
	name       string
	server     config.ClientServer
	token      string
	client     *client.Client
}

func (c *CLI) loadClientEnv(requireAuth bool) (*clientEnv, error) {
	configPath, err := config.ClientConfigPath(c.configPath)
	if err != nil {
		return nil, err
	}
	cfg, err := config.LoadClientConfig(configPath)
	if err != nil {
		return nil, err
	}
	name := strings.TrimSpace(c.serverName)
	if name == "" {
		name = cfg.DefaultServer
	}
	if name == "" {
		if len(cfg.Servers) == 1 {
			for n := range cfg.Servers {
				name = n
			}
		} else if len(cfg.Servers) == 0 {
			return nil, exitWith(1, errors.New("尚未加入任何服务器，请先运行 wherare join <https://地址:端口>"))
		} else {
			return nil, exitWith(1, errors.New("存在多个服务器配置，请使用 --server <名称> 指定"))
		}
	}
	entry, ok := cfg.Servers[name]
	if !ok {
		return nil, exitWith(1, fmt.Errorf("未找到服务器配置 %q", name))
	}
	caPath := config.ResolvePath(configPath, entry.CAFile)
	caPEM, err := os.ReadFile(caPath)
	if err != nil {
		return nil, fmt.Errorf("读取 CA 证书失败: %w", err)
	}
	if entry.Fingerprint != "" {
		fp, err := caFingerprintFromPEM(caPEM)
		if err != nil {
			return nil, fmt.Errorf("解析 CA 证书失败: %w", err)
		}
		if normalizeFingerprint(fp) != normalizeFingerprint(entry.Fingerprint) {
			return nil, errors.New("本地 CA 证书指纹与配置不一致；如服务器确实重装过，请重新 join")
		}
	}
	tokenPath := config.TokenStorePath(configPath)
	tokens, err := config.LoadTokenStore(tokenPath)
	if err != nil {
		return nil, err
	}
	token := tokens.Tokens[name]
	if requireAuth && token == "" {
		return nil, exitWith(3, errors.New("尚未登录，请先运行 wherare login"))
	}
	cl, err := client.New(entry.URL, caPEM, token)
	if err != nil {
		return nil, err
	}
	return &clientEnv{
		configPath: configPath, config: cfg, name: name, server: entry,
		token: token, client: cl,
	}, nil
}

func (e *clientEnv) saveToken(token string) error {
	path := config.TokenStorePath(e.configPath)
	store, err := config.LoadTokenStore(path)
	if err != nil {
		return err
	}
	if token == "" {
		delete(store.Tokens, e.name)
	} else {
		store.Tokens[e.name] = token
	}
	return config.SaveTokenStore(path, store)
}

func (e *clientEnv) saveServer(entry config.ClientServer, makeDefault bool) error {
	e.config.Servers[e.name] = entry
	if makeDefault || e.config.DefaultServer == "" {
		e.config.DefaultServer = e.name
	}
	return config.SaveClientConfig(e.configPath, e.config)
}

func caFingerprintFromPEM(caPEM []byte) (string, error) {
	block, _ := pem.Decode(caPEM)
	if block == nil {
		return "", errors.New("invalid certificate PEM")
	}
	cert, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		return "", err
	}
	return netcfg.Fingerprint(cert), nil
}

func normalizeFingerprint(fp string) string {
	fp = strings.ToUpper(fp)
	replacer := strings.NewReplacer(":", "", " ", "", "-", "")
	return replacer.Replace(fp)
}

func normalizeServerURL(raw string) (string, string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", "", errors.New("服务器地址不能为空")
	}
	if !strings.Contains(raw, "://") {
		raw = "https://" + raw
	}
	parsed, err := url.Parse(raw)
	if err != nil {
		return "", "", fmt.Errorf("无效的服务器地址: %w", err)
	}
	if strings.ToLower(parsed.Scheme) != "https" {
		return "", "", errors.New("服务器地址必须使用 https://")
	}
	host := parsed.Hostname()
	port := parsed.Port()
	if host == "" {
		return "", "", errors.New("服务器地址缺少主机名")
	}
	if port == "" {
		port = "7443"
	}
	addr := net.JoinHostPort(host, port)
	normalized := "https://" + addr
	return normalized, addr, nil
}

func resolveRepoRef(ctx context.Context, cl *client.Client, ref string) (protocol.Repo, error) {
	repos, err := cl.Repos(ctx)
	if err != nil {
		return protocol.Repo{}, err
	}
	if strings.TrimSpace(ref) == "" {
		if len(repos) == 1 {
			return repos[0], nil
		}
		if len(repos) == 0 {
			return protocol.Repo{}, errors.New("还没有配置任何 GitHub 仓库")
		}
		return protocol.Repo{}, errors.New("存在多个仓库，请使用 --repo 指定")
	}
	ref = strings.TrimSpace(ref)
	if id, err := strconv.ParseInt(ref, 10, 64); err == nil {
		for _, r := range repos {
			if r.ID == id {
				return r, nil
			}
		}
	}
	for _, r := range repos {
		if strings.EqualFold(r.FullName, ref) {
			return r, nil
		}
	}
	return protocol.Repo{}, fmt.Errorf("未找到仓库 %q", ref)
}

func resolveMemberRef(ctx context.Context, cl *client.Client, ref string) (protocol.Member, error) {
	members, err := cl.Members(ctx)
	if err != nil {
		return protocol.Member{}, err
	}
	ref = strings.TrimSpace(ref)
	if id, err := strconv.ParseInt(ref, 10, 64); err == nil {
		for _, m := range members {
			if m.ID == id {
				return m, nil
			}
		}
	}
	for _, m := range members {
		if strings.EqualFold(m.Username, ref) {
			return m, nil
		}
	}
	return protocol.Member{}, fmt.Errorf("未找到成员 %q", ref)
}

func validatePasswordClient(password string) error {
	n := utf8.RuneCountInString(password)
	if n < 10 {
		return errors.New("密码长度至少需要 10 个字符")
	}
	if n > 128 {
		return errors.New("密码长度不能超过 128 个字符")
	}
	return nil
}

func (c *CLI) printAuthSummary(resp protocol.AuthResponse, serverName, url string) {
	if c.jsonOut {
		_ = c.printJSON(resp)
		return
	}
	fmt.Fprintf(c.out, "已登录服务器 %s (%s)\n", serverName, url)
	fmt.Fprintf(c.out, "用户: %s (%s)\n", resp.User.Username, roleLabel(resp.Role))
	fmt.Fprintf(c.out, "工作组: %s\n", resp.Group.Name)
	fmt.Fprintf(c.out, "版本: %s，协议: %d\n", buildinfo.Version, buildinfo.ProtocolVersion)
}

func isTerminalOutput(w io.Writer) bool {
	f, ok := w.(*os.File)
	return ok && term.IsTerminal(int(f.Fd()))
}
