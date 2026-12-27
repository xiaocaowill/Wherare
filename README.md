# Wherare

Wherare 是一个便于社团内同步开发进度、工作安排的小工具：一台机器作为工作组服务器，其他机器通过 `wherare join` 加入工作组、登录或注册账号，然后同步并查看 GitHub 仓库的提交记录，以及由管理员/组长发布的**工作方向**、**Bug** 和**工作备忘/意见**。

项目以一个 Go 可执行文件同时提供 `server` 与客户端子命令，支持 Linux 和 Windows（macOS 可编译，但不作为一等支持目标）。

> 当前版本为 `0.1.0`。已实现账号、会话、邀请、角色、TLS 指纹加入、GitHub 全分支提交同步、工作项、审计、备份恢复和 HTTP API；这是可运行的 MVP，而不是最终形态。

## 功能概览

- 服务端账号管理：初始化管理员、邀请注册、登录/退出、修改密码、停用/启用账号、管理员/组长/组员角色。
- 局域网安全：自签 CA + 服务器证书，客户端首次加入时确认 CA 指纹，之后固定信任该 CA 并校验主机名/IP；口令使用 Argon2id，会话只保存令牌哈希。
- GitHub 提交同步：直接调用 GitHub REST API，不依赖 `gh` 或 SDK；同步当前远端全部分支；首次默认回溯 30 天、每个分支最多 256 条；按 SHA 去重并记录提交与分支的关联。
- 历史补抓：管理员和组长可以指定时间范围和分支，补抓更早的提交；补抓不修改增量同步进度。
- 工作项：工作方向、Bug、备忘/意见统一存储，带状态、优先级、负责人、版本号和历史快照；并发修改使用乐观锁。
- 组员可直接提交 Bug 和意见：立即对所有成员可见，不需要“待确认/审核”流程；组员只能修改自己提交项的标题和正文。
- 同步调度与容错：定时增量同步、同一仓库并发请求合并、触发最小间隔、GitHub 限流识别、失败退避、保留旧缓存。
- 运维能力：SQLite WAL、在线一致性备份、需要停止服务端的恢复、审计记录、服务端实例锁、结构化日志、systemd 示例。
- 客户端体验：中文人读输出、稳定 JSON 字段、非 TTY 自动关闭提示、稳定的错误码和退出码。

## 架构

```text
  ┌──────────── 局域网 ────────────┐
  │                                │
  │  成员机器 wherare ──┐          │
  │  组长机器 wherare ──┼──▶ Wherare 服务端 ──▶ GitHub REST API
  │  管理员机器 wherare ┘     │
  │                         ├─ HTTP API / HTTPs
  │                         ├─ SQLite（WAL）
  │                         ├─ TLS CA + 服务器证书
  │                         ├─ GitHub 同步器 + 定时调度
  │                         └─ 审计 / 备份
  └────────────────────────────────┘
```

- GitHub Token 只从服务端环境变量读取，不写入数据库、不返回客户端。
- 客户端只访问服务端 API，不直接访问 GitHub。
- 默认面向局域网；不提供公网部署、mDNS 自动发现、Web 管理页或 TUI。

## 权限模型

| 能力 | 管理员 | 组长 | 组员 |
|---|---|---|---|
| 创建/管理邀请码、设置组长 | ✅ | ❌ | ❌ |
| 修改同步默认配置、查看审计 | ✅ | ❌ | ❌ |
| 添加/删除 GitHub 仓库 | ✅ | ✅ | ❌ |
| 触发历史补抓 | ✅ | ✅ | ❌ |
| 触发普通增量同步 | ✅ | ✅ | ✅ |
| 发布/编辑工作方向 | ✅ | ✅ | ❌ |
| 创建 Bug、备忘/意见 | ✅ | ✅ | ✅ |
| 修改任意工作项（状态、优先级、负责人等） | ✅ | ✅ | ❌ |
| 修改自己提交的 Bug/备忘的标题和正文 | ✅ | ✅ | ✅（仅自己的条目） |
| 查看提交、工作项、成员、历史 | ✅ | ✅ | ✅ |

补充规则：

- 管理员由 `users.is_admin` 表示；本地服务器账号管理命令（`wherare server user ...`）可以创建管理员/组长/组员。
- 组员创建 Bug 时默认状态为 `open`，创建备忘/意见时默认状态为 `active`；不需要组长或管理员确认。
- 工作项不物理删除，只通过状态归档/关闭；每次修改保存完整历史快照。
- 历史补抓的操作会进入审计记录：`sync.trigger`（含 `mode=history`）。

## 快速开始

### 1. 获取 Wherare

需要 Go 1.27 或更高版本：

```bash
go build -trimpath -o wherare ./cmd/wherare
```

预编译产物通过 GitHub Releases 发布：

- 发布页：<https://github.com/xiaocaowill/Wherare/releases>
- 推送 `v*` 标签会触发 [`.github/workflows/release.yml`](.github/workflows/release.yml)，自动构建并上传 Linux、Windows、macOS 的 amd64/arm64 二进制及 `SHA256SUMS`；
- 本地执行 `make build-linux`、`make build-windows`、`make build-darwin` 会在 `dist/` 生成产物；`dist/` 已加入 `.gitignore`，不会提交到仓库。

### 2. 初始化并启动服务器

服务器默认把数据放在用户配置目录下的 `wherare/server`；生产部署建议显式指定 `--data`：

```bash
sudo install -d -o wherare -g wherare -m 0700 /var/lib/wherare
sudo -u wherare ./wherare server init \
  --data /var/lib/wherare \
  --listen 0.0.0.0:7443 \
  --group "My Team" \
  --username admin
```

`server init` 会创建数据库、工作组、管理员、CA 与服务器证书，并打印 CA 指纹和连接地址。密码通过交互式隐藏输入读取；自动化场景使用 `--password-stdin`，密码不会作为命令行参数出现。

启动：

```bash
wherare server run --data /var/lib/wherare
```

获取服务器信息（CA 指纹、连接地址、账号统计）：

```bash
wherare server info --data /var/lib/wherare
```

### 3. 配置 GitHub Token（推荐）

公共仓库可以不配置 Token 读取，但匿名请求按来源 IP 每小时只有 60 次额度；对于“全部分支 + 多仓库”的同步，实际使用中应配置 Token：

```bash
export GITHUB_TOKEN=ghp_xxxxxxxxxxxxxxxx
wherare server run --data /var/lib/wherare
```

Token 权限建议：

- 细粒度 Token：目标仓库的 `Contents: Read` 和 `Metadata: Read`。
- 经典 Token：公共仓库至少 `public_repo`，私有仓库使用 `repo`。

可选环境变量：

- `WHERARE_GITHUB_API_URL`：覆盖 GitHub API 基础地址（例如 GitHub Enterprise）；未设置时回退到 `GITHUB_API_URL`，再回退到 `https://api.github.com`。
- 服务和客户端可遵循标准 `HTTPS_PROXY` 规则访问 GitHub。

### 4. 管理员登录并创建邀请码

在任意一台机器上加入服务器：

```bash
wherare join https://192.168.1.10:7443 --name office
```

首次加入时会显示服务器 CA 指纹，请与服务器上 `wherare server info` 的 `CA 指纹` 比对后确认。确认后按提示登录管理员账号。

管理员登录后创建邀请码：

```bash
wherare --server office invites create --expires 24h --max-uses 1
```

也可以在服务器本机执行：

```bash
wherare server invite create --data /var/lib/wherare --expires 24h --max-uses 1
```

邀请码只显示一次，服务端只保存哈希。

### 5. 新成员加入并注册

交互方式：

```bash
wherare join https://192.168.1.10:7443 --name office
```

确认 CA 指纹后选择“使用邀请码注册新账号”，输入邀请码、用户名和密码。

脚本/非交互方式：

```bash
printf '%s\n' 'A-Strong-Password-123' | wherare join \
  https://192.168.1.10:7443 \
  --name office \
  --fingerprint 'AA:BB:CC:...' \
  --register \
  --invite 'XXXX-XXXX-XXXX-XXXX' \
  --username alice \
  --display-name 'Alice'
```

非交互模式下必须提供 `--fingerprint` 和 `--username`；注册时密码从标准输入读取，不通过命令行参数传递。

已有账号登录：

```bash
wherare --server office login --username alice
```

### 6. 添加仓库并同步

管理员或组长：

```bash
wherare --server office repos add org/app
wherare --server office sync --repo org/app
```

所有成员都可以触发普通增量同步，但会有短时间最小触发间隔，并且并发请求会合并为同一个同步任务。`sync` 默认等待任务结束；使用 `--no-wait` 只创建任务。

### 7. 查看内容与维护工作项

```bash
wherare --server office commits --repo org/app --since 7d
wherare --server office directions add "发布 1.0" --body "完成核心功能"
wherare --server office bugs add "登录偶发超时" --body-file bug.md
wherare --server office bugs edit 1 --title "登录偶发超时（补充）"
wherare --server office bugs status 1 in_progress
wherare --server office memos add "下周联调安排"
wherare --server office items show 1 --history
wherare --server office board
```

`bugs status`、`bugs edit` 中的状态/优先级/负责人修改只有管理员和组长可以执行；组员编辑自己提交的 Bug/意见时只能改标题和正文。使用 `--mine` 可以只看分配给自己的条目。

## GitHub 同步语义

### 全部分支与首次窗口

- 同步当前远端所有 `refs/heads`，暂不包括标签和 Pull Request refs。
- 首次同步默认回溯 **30 天**，同时每个分支最多 **256 条**提交；两个限制同时生效，先到者停止，并在同步任务中标记 `truncated=true`。
- 这里的“最多 256 条”按**每个分支**计算，这样才能在全部分支的要求下提供一致的安全上限。
- 分支列表和提交列表都使用 GitHub Link 分页，每页最多 100 条。
- 同一个提交出现在多个分支时只保存一份提交记录，并在提交-分支关联表中记录所有分支；查询时可按分支过滤。

### 增量、补抓和水位

- 远端分支 head 未变化的，跳过提交抓取。
- 新分支按首次同步规则处理。
- 已同步过的分支从上次增量同步时间向前多保留 `overlap_seconds`（默认 300 秒）作为重叠窗口。
- 历史补抓必须指定 `--since`，可指定 `--until` 和 `--branch`；不修改增量水位，只补提交缓存。
- 增量同步/补抓都只由提交的**作者时间**进行时间窗口筛选，不是 push 时间。强制推送产生旧作者时间的新提交时，可能需要手动补抓时间区间。
- 如果首次或增量同步触发了 256 条上限，超过上限的较旧提交不会自动在后续增量中补齐；需要管理员/组长用更窄的时间区间执行历史补抓。这是有意的额度保护行为，任务会明确显示截断标记。

### 失败与限流

- GitHub 返回的 `x-ratelimit-*` 与 `Retry-After` 会被识别；限流时记录错误并在重置/退避后重试。
- 普通网络错误按 1 分钟、5 分钟、15 分钟、1 小时逐级退避。
- 同步失败时保留旧缓存，仓库状态中保留上次成功时间、最近错误、连续失败次数和下次重试时间。
- 同一仓库同时只运行一个同步任务；普通并发请求会合并。
- 分页抓取过程中失败时不会丢失已写入的提交：已完成的提交按 `(repo_id, sha)` 去重保存，下次同步会从分支水位重新开始。页级断点续传尚未实现。

## 命令速查

### 客户端

```text
wherare join <https://host:port> [--name NAME] [--fingerprint FP] [--register] [--invite CODE]
wherare login [--username NAME]
wherare logout
wherare status
wherare whoami
wherare passwd

wherare repos list
wherare repos add <owner/repo> [--window-days N] [--max-commits N]
wherare repos update <id|owner/repo> [--window-days N] [--max-commits N]
wherare repos remove <id|owner/repo> [--yes]
wherare repos branches <id|owner/repo>

wherare sync [--repo NAME] [--since TIME] [--until TIME] [--branch NAME] [--history] [--no-wait]
wherare commits [--repo NAME] [--branch NAME] [--since TIME] [--until TIME]
                  [--author TEXT] [--query TEXT] [--cursor CURSOR] [--limit N]

wherare directions list|add|edit|status
wherare bugs list|add|edit|status
wherare memos list|add|edit|status
wherare items show <id> [--history]
wherare items list [--kind ...] [--status ...] [--priority ...] [--query ...] [--mine]
wherare board

wherare members list
wherare members set-role <user|id> <leader|member>
wherare invites create [--expires 24h] [--max-uses N]
wherare invites list
wherare invites revoke <id>
wherare audit [--limit N] [--cursor CURSOR]
wherare settings show
wherare settings set [--window-days N] [--max-commits N]
                       [--interval-minutes N] [--overlap-seconds N]
```

时间参数支持 RFC 3339、`YYYY-MM-DD`，以及 `30d`、`12h` 这类相对于当前时间的长度。

### 服务端本机命令

```text
wherare server init [--data DIR] [--listen ADDR] [--group NAME] [--username NAME]
                    [--display-name NAME] [--session-days N] [--password-stdin]
                    [--tls-name HOST ...]
wherare server run [--data DIR] [--listen ADDR] [--log-json]
wherare server info [--data DIR]
wherare server backup --out PATH [--force]
wherare server restore --in BACKUP --data DIR [--force]
wherare server user list
wherare server user add <name> [--admin] [--leader] [--display-name NAME] [--password-stdin]
wherare server user passwd <name> [--password-stdin]
wherare server user disable|enable|promote|demote <name>
wherare server invite create|list|revoke ...
```

`server run` 默认监听初始化时保存的地址；`--listen` 可在本次运行时临时覆盖。`server init` 的 `--listen` 默认 `0.0.0.0:7443`，`--session-days` 默认 30。

### JSON、退出码与终端行为

- 所有主要读命令和大部分写命令支持全局 `--json`；JSON 字段名稳定，错误通过 HTTP/CLI 错误码表达。
- 默认输出中文；当前不输出 ANSI 颜色，因此非 TTY 不会遇到颜色控制符。
- 退出码：

| 退出码 | 含义 |
|---|---|
| 0 | 成功 |
| 1 | 一般错误（含 404、限流或任务失败） |
| 2 | 参数/校验错误 |
| 3 | 未认证/会话失效 |
| 4 | 权限不足 |
| 5 | 版本冲突或资源冲突 |
| 6 | 网络、TLS 或服务端不可用 |
| 130 | 用户取消 |

## 配置文件与数据目录

### 客户端

默认位置由 `os.UserConfigDir()` 决定：

- Linux：`~/.config/wherare/`
- Windows：`%AppData%\wherare\`

主要文件：

```text
config.toml         服务器列表、默认服务器
tokens.toml         每个服务器配置对应的会话令牌（0600）
<name>.ca.crt       固定信任的服务器 CA 证书（0600）
```

示例：

```toml
default_server = "office"

[servers.office]
url = "https://192.168.1.10:7443"
ca_file = "office.ca.crt"
fingerprint = "AA:BB:..."
username = "alice"
```

使用 `--config <path>` 可以指定另一份客户端配置；`--server <name>` 选择服务器；`join --name <name>` 会覆盖已有同名条目需要 `--force`。

### 服务端

默认数据目录是 `<UserConfigDir>/wherare/server`，或通过 `--data` 指定：

```text
wherare.db          SQLite 数据库（WAL 模式）
config.toml         监听地址、工作组、会话天数、额外 TLS SAN 名称
tls/ca.crt          CA 证书
tls/ca.key          CA 私钥（0600）
tls/server.crt      服务器证书
tls/server.key      服务器私钥（0600）
server.lock         实例锁
```

`config.toml` 示例：

```toml
listen = "0.0.0.0:7443"
group_name = "My Team"
session_days = 30
tls_names = ["wherare.example.lan"]
```

服务器证书会在启动时检查：临近过期（30 天内）或当前主机名/局域网 IP/额外 `tls_names` 未被 SAN 覆盖时自动重签，CA 保持不变。服务器 IP 变化后重启服务端即可让客户端继续信任原有 CA。

## 备份与恢复

### 备份（可在线执行）

```bash
wherare server backup \
  --data /var/lib/wherare \
  --out /backup/wherare-2026-12-27.tar.gz
```

备份使用 SQLite `VACUUM INTO` 的一致性快照，并打包：

- `wherare.db`
- `config.toml`
- TLS CA/服务器证书与私钥
- `manifest.json`

备份包含 TLS 私钥，必须按敏感文件保护。备份文件权限为 `0600`。覆盖已有文件需要 `--force`（交互终端会提示）。

### 恢复（必须先停止服务端）

```bash
# 先停止服务端；恢复目标可以是空目录，或追加 --force 将旧数据移到 .pre-restore-* 后缀目录
wherare server restore \
  --in /backup/wherare-2026-12-27.tar.gz \
  --data /var/lib/wherare \
  --force
```

恢复会校验归档路径安全性、必要文件、SQLite 完整性、工作组和可用管理员。若目标目录被服务端实例锁占用会直接拒绝恢复；恢复完成后启动服务端即可。

## Windows 作为服务器

Windows 二进制与 Linux 使用同一套命令：

```powershell
.\wherare.exe server init --data C:\ProgramData\Wherare `
  --listen 0.0.0.0:7443 --username admin
.\wherare.exe server run --data C:\ProgramData\Wherare
```

建议把数据目录放在明确的、仅服务账号可访问的位置（例如 `C:\ProgramData\Wherare`），并使用任务计划程序托管前台进程：

1. 创建专用 Windows 用户（或使用计划任务的服务账号）。
2. 任务计划程序 → 创建任务 → 触发器“启动时”。
3. 操作：启动 `C:\Wherare\wherare.exe`，参数 `server run --data C:\ProgramData\Wherare`，起始于程序所在目录。
4. 勾选“不管用户是否登录都要运行”，配置失败后重启。
5. 防火墙只允许局域网访问 TCP 7443：

```powershell
New-NetFirewallRule -DisplayName "Wherare" -Direction Inbound `
  -Protocol TCP -LocalPort 7443 -Action Allow -RemoteAddress LocalSubnet
```

当前版本不内置 Windows 服务包装器；使用任务计划程序或前台运行。若需要真正的 Windows 服务，可在后续版本增加 `golang.org/x/sys/windows/svc` 封装。

## Linux systemd 部署

仓库提供示例：[contrib/systemd/wherare.service](contrib/systemd/wherare.service)。典型步骤：

```bash
sudo useradd --system --home /var/lib/wherare --shell /usr/sbin/nologin wherare
sudo install -d -o wherare -g wherare -m 0700 /var/lib/wherare
sudo install -m 0755 wherare /usr/local/bin/wherare
sudo -u wherare /usr/local/bin/wherare server init --data /var/lib/wherare
sudo install -m 0600 -o root -g root /dev/null /etc/wherare/wherare.env
# 在 /etc/wherare/wherare.env 中写入 GITHUB_TOKEN=...
sudo systemctl daemon-reload
sudo systemctl enable --now wherare
sudo journalctl -u wherare -f
```

更多部署细节、防火墙、升级和故障排查见 [docs/DEPLOYMENT.md](docs/DEPLOYMENT.md)。

## 安全与测试

- TLS：自签 CA（ECDSA P-256）+ 服务器证书；客户端首次比对 CA SHA-256 指纹，之后固定 CA 并校验主机名/IP。
- 密码：Argon2id（当前参数 64 MiB、3 次迭代、并行度 2），参数可升级，不在命令行参数中传递。
- 会话：32 字节随机令牌，数据库只存 SHA-256 哈希；默认 30 天，`server init --session-days` 可配置。
- 邀请码：随机生成、按易读分组、只存哈希、支持过期/次数/撤销，消耗在事务中完成。
- 服务端权限在业务层强制校验，不依赖 CLI 隐藏命令；组员写接口返回 403。
- 登录失败按 IP + 用户名限流；用户不存在和密码错误返回同一提示。
- 审计记录登录成功/失败、角色调整、邀请、仓库、同步触发、工作项修改、配置修改。
- 日志不会输出密码、会话令牌、邀请码或 GitHub Token。
- 服务端仅面向局域网；不要把 7443 直接暴露到公网。防火墙限制来源网段，TLS 证书私钥权限保持 `0600`。

测试：

```bash
go test ./...
go test -race ./...
go vet ./...
```

当前测试覆盖密码/会话、邀请并发、SQLite 并发事务、工作项版本冲突、GitHub 客户端分页/限流、同步引擎全分支/截断/补抓/并发合并、HTTP 权限矩阵、TLS 客户端固定校验、备份恢复和 CLI 参数解析。CI 配置见 [.github/workflows/ci.yml](.github/workflows/ci.yml)。

## 已知边界

- 一台服务器目前只使用一个工作组（数据库按多组预留表结构，但 API/CLI 不做多组切换）。
- 不做 GitHub webhook / PR / Issue 集成，不做标签和评论/讨论串。
- 不支持终端 TUI、Web 管理页、mDNS 自动发现。
- 不支持每个仓库独立 Token；GitHub 凭据是服务端级环境变量。
- 不做 Windows 服务包装器；使用前台或任务计划程序。
- 部分列表（成员、仓库、邀请码）返回完整列表；提交、工作项、审计支持游标分页。
- 同步失败依赖分支水位与 SHA 去重恢复，尚未实现页级断点续传。
- 数据与 TLS 私钥在磁盘上未做应用层加密；依赖操作系统文件权限和服务账号隔离。
- macOS 可编译（已做交叉编译检查），但不是主要支持平台。
- Windows 仅做交叉编译验证，未在真实 Windows 主机上执行完整集成测试；首次 Windows 部署建议先做小规模验证。

## 文档

- [部署与运维](docs/DEPLOYMENT.md)
- [按角色操作手册](docs/OPERATIONS.md)
- [安全说明](docs/SECURITY.md)
- [HTTP API](docs/API.md)
- [方案与实现对照](docs/DESIGN.md)
- [systemd 示例](contrib/systemd/wherare.service)
- [环境变量示例](contrib/wherare.env.example)
- [GoReleaser 配置](.goreleaser.yaml)

## 许可证

本仓库按 GNU General Public License v3.0 发布，见 [LICENSE](LICENSE)。
