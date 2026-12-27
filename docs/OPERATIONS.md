# Wherare 操作手册

本文档面向实际使用 Wherare 的两类人：

- **客户端用户**：在成员机器上加入服务器、查看提交和工作项，并以组员、组长或管理员身份执行操作；
- **服务器管理员**：在服务器所在机器上初始化、配置、启动、备份和维护服务。

适用版本为 **0.1.0**。服务端和客户端是同一个可执行文件：Linux 下叫 `wherare`，Windows 下叫 `wherare.exe`。下文统一写 `wherare`，实际执行时替换成你的二进制路径。

## 1. 先分清两个概念

### 1.1 客户端角色

通过 `join`/`login` 登录之后的账号有三种角色：

| 角色 | 说明 |
|---|---|
| 组员 | 查看全部内容，提交 Bug/备忘，编辑自己提交的内容 |
| 组长 | 组员能力 + 工作方向、状态/优先级/负责人、仓库管理和历史补抓 |
| 管理员 | 组长能力 + 邀请码、成员角色、同步配置、审计 |

### 1.2 服务器本机管理员

`wherare server ...` 命令直接操作服务器数据目录，不经过客户端登录。只要能访问服务器主机和数据目录，就可以执行；它不等同于客户端里的“管理员账号”。

例如：

- 创建/停用账号、重置密码、提升管理员：在服务器本机执行 `wherare server user ...`；
- 创建邀请码、仓库、工作项、修改角色：通常用管理员客户端执行。

> 当前版本没有“远程新增账号/停用账号/重置他人密码”的客户端接口，这类操作必须在服务器本机执行。

## 2. 最短操作路径

### 组员

```text
安装客户端 → join 服务器 → 登录/注册 → repos/commits/items 查看
```

### 管理员

```text
server init → server run → 管理员登录 → 创建邀请码
→ 添加仓库 → 触发同步 → 组员查看
```

## 3. 安装客户端

### Linux

从 GitHub Releases 下载对应版本，或从构建产物的 `dist/` 目录拷贝：

```bash
chmod +x wherare-linux-amd64
./wherare-linux-amd64 --version
```

可以重命名为 `wherare`，或移动到 PATH 中：

```bash
sudo install -m 0755 wherare-linux-amd64 /usr/local/bin/wherare
wherare --version
```

### Windows

使用 `wherare-windows-amd64.exe`（或 arm64 版本），可以复制并重命名为 `wherare.exe`。在 PowerShell 中：

```powershell
.\wherare.exe --version
```

如果文件是从网络下载的，Windows 可能提示“已阻止”；在文件属性中解除阻止，或执行：

```powershell
Unblock-File .\wherare.exe
```

### macOS

提供 `wherare-darwin-amd64` / `wherare-darwin-arm64`，但 macOS 仍属于实验性支持。首次运行如被 Gatekeeper 拦截，需要按系统提示允许运行。

客户端不需要额外安装 Go、SQLite 或 GitHub CLI。

## 4. 首次连接服务器

### 4.1 获取连接信息

向管理员获取：

1. 服务器地址，例如 `https://192.168.1.10:7443`；
2. 服务器 CA 指纹。

管理员可以在服务器本机执行：

```bash
wherare server info --data <数据目录>
```

会显示连接地址、CA 指纹和账号统计。

### 4.2 加入服务器

```bash
wherare join https://<服务器地址>:7443 --name <配置名>
```

例如：

```bash
wherare join https://192.168.1.10:7443 --name office
```

客户端会显示服务器证书链和 CA 指纹。请把它与服务器本机 `server info` 显示的 CA 指纹比对：

```text
请确认 CA 指纹与服务器本机 wherare server info 显示的一致 [y/N] y
```

这里需要输入 **`y` 或 `n`**，不要输入指纹本身。

确认后，客户端会保存 CA 证书、服务器地址、CA 指纹，并继续询问登录或注册。

### 4.3 注册新账号

新账号必须使用邀请码注册。管理员先创建邀请码：

```bash
# 管理员客户端
wherare invites create --expires 24h --max-uses 1
```

或服务器本机：

```bash
wherare server invite create --expires 24h --max-uses 1 --data <数据目录>
```

注册时：

```text
使用邀请码注册新账号？（选择否则登录已有账号） [y/N] y
邀请码: XXXX-XXXX-XXXX-XXXX
用户名: alice
密码: 至少 10 个字符
再次输入密码: 再次输入
```

用户名要求：

- 3–32 个字符；
- 只能包含字母、数字、点（`.`）、下划线（`_`）、连字符（`-`）；
- 以字母或数字开头。

密码要求：

- 至少 10 个 Unicode 字符；
- 不强制大小写/数字/符号组合；
- 不会通过命令行参数传递。

邀请码只显示一次，服务端只保存哈希；邀请码有有效期和最大使用次数。

### 4.4 登录已有账号

首次连接还是需要先执行 `join`，然后选择登录已有账号。已经加入过服务器后，直接：

```bash
wherare --server office login --username alice
```

如果只有一台服务器，可以省略 `--server`。

### 4.5 非交互注册示例

适用于脚本或自动化。密码从标准输入读取：

```bash
read -s -p '密码: ' PASSWORD; echo
printf '%s\n' "$PASSWORD" | wherare join https://192.168.1.10:7443 \
  --name office \
  --fingerprint 'AA:BB:CC:...' \
  --register \
  --invite 'XXXX-XXXX-XXXX-XXXX' \
  --username alice \
  --display-name 'Alice'
unset PASSWORD
```

非交互模式必须提供 `--fingerprint` 和 `--username`；`--invite` 表示注册，不提供则按登录流程处理。

### 4.6 验证连接

```bash
wherare --server office status
wherare --server office whoami
wherare --server office repos list
```

`status` 会显示服务器版本、GitHub 是 Token 模式还是匿名模式，以及当前登录身份和角色。

### 4.7 客户端配置位置

默认配置目录：

- Linux：`~/.config/wherare/`
- Windows：`%AppData%\wherare\`

其中：

- `config.toml`：服务器列表、默认服务器、CA 指纹、用户名；
- `tokens.toml`：会话令牌，权限应为 `0600`；
- `<name>.ca.crt`：固定信任的服务器 CA 证书。

使用 `--config <路径>` 可指定另一份客户端配置；使用 `--name <名称>`/`--server <名称>` 可在多台服务器之间切换。

## 5. 客户端命令

### 5.1 所有登录角色可用

```text
status
whoami
logout
passwd

repos list
repos branches <id|owner/repo>

commits [--repo ...] [--branch ...] [--since ...] [--until ...]
        [--author ...] [--query ...] [--limit N] [--cursor ...]

directions list
bugs list
memos list
items list [--kind ...]
items show <id> [--history]
board

members list
settings show
```

常用的只读示例：

```bash
wherare repos list
wherare repos branches org/app
wherare commits --repo org/app --branch main --since 30d --limit 20
wherare commits --repo org/app --author alice --json
wherare bugs list --status open
wherare items show 12 --history
wherare board
```

JSON 输出：

```bash
wherare repos list --json
wherare commits --repo org/app --limit 20 --json
```

### 5.2 组员

组员可创建 Bug、备忘/意见，并编辑自己提交条目的标题和正文：

```bash
wherare bugs add "登录偶发超时" --body "复现步骤..."
wherare memos add "下周联调安排"
wherare bugs edit 12 --title "新标题" --body "补充信息"
```

组员也可以触发普通增量同步：

```bash
wherare sync --repo org/app
```

组员不能：

- 创建、编辑工作方向；
- 修改任意条目的状态、优先级、负责人；
- 修改别人提交的内容；
- 添加/删除仓库；
- 执行历史补抓；
- 管理邀请码、成员角色、同步配置、审计。

组员创建条目时不能设置 `--status`、`--priority`、`--assignee`，服务端会返回 403。

### 5.3 组长

组长可以使用组员的全部命令，另外：

```bash
# 工作方向
wherare directions add "发布 1.0" --body "完成核心功能"
wherare directions edit 3 --title "..." --body "..."
wherare directions status 3 paused

# 任意工作项的状态/优先级/负责人
wherare bugs status 12 in_progress
wherare bugs edit 12 --priority high --assignee alice
wherare memos status 4 archived

# 仓库管理
wherare repos add org/app
wherare repos update org/app --window-days 14 --max-commits 500
wherare repos remove org/app --yes

# 历史补抓
wherare sync --repo org/app --history \
  --since 2026-01-01 --until 2026-02-01 --branch dev
```

状态必须与类型匹配：

| 类型 | 状态 |
|---|---|
| `direction` | `active`、`paused`、`done` |
| `bug` | `open`、`in_progress`、`fixed`、`wontfix` |
| `memo` | `active`、`archived` |

优先级：`low`、`normal`、`high`、`urgent`。

### 5.4 管理员

管理员可以使用组长全部命令，另外：

```bash
# 邀请码
wherare invites create --expires 24h --max-uses 1
wherare invites list
wherare invites revoke inv_xxx

# 成员角色（只能设置 leader/member）
wherare members set-role alice leader
wherare members set-role alice member

# 全局同步配置
wherare settings show
wherare settings set \
  --window-days 30 --max-commits 256 \
  --interval-minutes 10 --overlap-seconds 300

# 审计
wherare audit --limit 50
```

管理员不能通过客户端：

- 创建、停用账号或重置别人的密码（需服务器本机 `server user ...`）；
- 把某人提升为管理员（需服务器本机 `server user promote ...`）。

### 5.5 权限总表

| 操作 | 组员 | 组长 | 管理员 |
|---|---|---|---|
| 查看仓库、分支、提交、工作项、成员、历史 | ✅ | ✅ | ✅ |
| 触发普通增量同步 | ✅ | ✅ | ✅ |
| 创建 Bug、备忘/意见 | ✅ | ✅ | ✅ |
| 编辑自己条目的标题/正文 | ✅ | ✅ | ✅ |
| 编辑任意条目全部字段 | ❌ | ✅ | ✅ |
| 创建/编辑工作方向 | ❌ | ✅ | ✅ |
| 修改状态、优先级、负责人 | ❌ | ✅ | ✅ |
| 添加/修改/删除仓库 | ❌ | ✅ | ✅ |
| 历史补抓 | ❌ | ✅ | ✅ |
| 创建/查看/撤销邀请码 | ❌ | ❌ | ✅ |
| 修改成员角色 | ❌ | ❌ | ✅ |
| 修改同步默认配置 | ❌ | ❌ | ✅ |
| 查看审计 | ❌ | ❌ | ✅ |

## 6. 服务器部署与启动

### 6.1 初始化

服务器数据目录需要由专用账号持有，权限建议 `0700`：

```bash
wherare server init \
  --data /var/lib/wherare \
  --listen 0.0.0.0:7443 \
  --group "My Team" \
  --username admin
```

可选参数：

```text
--display-name NAME      管理员显示名称
--session-days 30        会话有效天数
--tls-name HOST          额外证书 SAN 主机名，可重复
--password-stdin         从标准输入读取密码
```

初始化会创建：

- SQLite 数据库；
- 唯一工作组；
- 管理员账号；
- CA 和服务器证书；
- `config.toml`。

`server init` 只应在首次部署时执行；已经初始化的数据目录再次执行会提示已初始化。

### 6.2 启动与停止

前台启动：

```bash
wherare server run --data /var/lib/wherare
```

- 按 `Ctrl+C` 停止；
- 运行期间会持有数据目录实例锁，同一数据目录不能启动第二个服务端；
- `--listen` 可临时覆盖配置文件里的监听地址；
- `--log-json` 输出 JSON 日志。

如果需要常驻，可以用 systemd 或 Windows 任务计划程序托管。当前版本不内置 Windows 服务包装器。

### 6.3 查看服务器信息

```bash
wherare server info --data /var/lib/wherare
```

显示：

- 监听地址和可连接 URL；
- CA 指纹和服务器证书指纹；
- 工作组、可用管理员数、成员数、仓库数；
- 会话有效期。

### 6.4 启动配置

`config.toml` 位于数据目录：

```toml
listen = "0.0.0.0:7443"
group_name = "My Team"
session_days = 30
tls_names = ["wherare.example.lan"]
```

| 字段 | 作用 | 修改后 |
|---|---|---|
| `listen` | 监听地址 | 需重启 |
| `group_name` | 初始化时写入的工作组名称 | 当前版本没有在线改名命令 |
| `session_days` | 新会话有效期 | 需重启；只影响此后创建的新会话 |
| `tls_names` | 额外证书 SAN 主机名 | 需重启；启动时自动重签服务器证书 |

服务器证书会在启动时自动检查：临近过期（30 天内）或 SAN 不含当前主机名/局域网 IP/`tls_names` 时重签；CA 保持不变，已加入的客户端通常不需要重新加入。

### 6.5 GitHub 连接

服务端从进程环境读取：

```text
GITHUB_TOKEN           GitHub Token（可选）
WHERARE_GITHUB_API_URL 自定义 GitHub API 地址（可选，未设置时回退 GITHUB_API_URL）
```

没有 Token 时进入匿名模式，只能读取公共仓库，匿名额度约为来源 IP 每小时 60 次。私有仓库或较频繁同步需要 Token。

停止服务端后，在同一个终端启动：

```bash
read -s -p 'GitHub Token: ' GITHUB_TOKEN; echo
export GITHUB_TOKEN
wherare server run --data /var/lib/wherare
```

Token 只保存在服务器进程环境中，不写入数据库，不返回客户端。建议使用 systemd `EnvironmentFile`（权限 `0600`）持久化，或只在自己的配置文件中管理，不要提交到仓库。

## 7. 服务器端日常配置

以下操作可以通过任意已登录的管理员客户端执行，立即生效，无需重启。

### 7.1 配置要同步的仓库

仓库配置保存在服务器数据库，不在 `config.toml` 中。

```bash
# 添加仓库（管理员或组长）
wherare repos add org/app

# 首次回溯天数和每分支上限的仓库级覆盖
wherare repos add org/app --window-days 30 --max-commits 256

# 修改覆盖
wherare repos update org/app --window-days 7 --max-commits 100

# 0 表示恢复使用全局默认值
wherare repos update org/app --window-days 0 --max-commits 0

# 删除仓库，同时删除其提交缓存
wherare repos remove org/app --yes
```

添加后不会立刻完成历史抓取；可以手动执行：

```bash
wherare sync --repo org/app
```

也可以等待服务端定时调度。`repos add` 会先调用 GitHub 仓库接口验证仓库可访问。

### 7.2 同步和限流配置

```bash
wherare settings show
wherare settings set \
  --window-days 30 \
  --max-commits 256 \
  --interval-minutes 10 \
  --overlap-seconds 300
```

含义：

- `window-days`：首次同步回溯天数；
- `max-commits`：每个分支最多抓取条数；
- `interval-minutes`：定时同步间隔；
- `overlap-seconds`：增量同步的重叠窗口。

修改同步默认配置只允许管理员；仓库级覆盖可以由管理员或组长设置。

### 7.3 成员和角色

远程客户端可以查看成员，并设置组长/组员：

```bash
wherare members list
wherare members set-role alice leader
wherare members set-role alice member
```

服务器本机管理账号：

```bash
wherare server user list --data /var/lib/wherare
wherare server user add bob --data /var/lib/wherare
wherare server user add bob --leader --data /var/lib/wherare
wherare server user add admin2 --admin --data /var/lib/wherare
wherare server user passwd bob --data /var/lib/wherare
wherare server user disable bob --data /var/lib/wherare
wherare server user enable bob --data /var/lib/wherare
wherare server user promote bob --data /var/lib/wherare
wherare server user demote bob --data /var/lib/wherare
```

说明：

- 至少保留一个可用管理员；
- 停用账号会立即吊销其所有会话；
- 本机重置密码会吊销该账号的全部会话；
- 管理员身份只能通过本机 `server user promote/demote` 修改。

### 7.4 邀请码

```bash
# 客户端管理员
wherare invites create --expires 24h --max-uses 1
wherare invites list
wherare invites revoke inv_xxx

# 服务器本机
wherare server invite create --data /var/lib/wherare --expires 24h --max-uses 1
wherare server invite list --data /var/lib/wherare
wherare server invite revoke inv_xxx --data /var/lib/wherare
```

邀请码只在创建时显示一次。

### 7.5 审计

管理员查看：

```bash
wherare audit --limit 50
wherare audit --limit 50 --cursor 100
```

审计包含登录成功/失败、角色变更、邀请码操作、仓库操作、同步触发、工作项修改和配置修改；服务器本机管理操作会记为 `local` 操作者。

## 8. 提交同步规则

当前同步器直接调用 GitHub REST API，不 clone 仓库，行为如下：

- 同步当前远端所有 `refs/heads`，不含标签和 PR refs；
- 首次默认回溯 30 天，同时每分支最多 256 条，两个限制先到者停止；
- 每个仓库内按 `(repo_id, sha)` 唯一保存提交，跨分支重复提交只保存一份，并记录所在分支；
- 远端分支 head 未变化的，后续增量同步跳过；
- 已同步分支使用上次增量时间减去 `overlap-seconds` 作为起点；
- 新分支按首次窗口抓取；
- 历史补抓由管理员或组长执行，必须指定 `--since`，可选 `--until`/`--branch`，不会改变增量水位；
- 同步任务显示 `truncated=true` 表示触发条数上限；超过上限的旧提交不会自动补齐，需要管理员用更窄时间区间补抓；
- 同步失败保留旧缓存，记录 `last_error`、连续失败次数和下次重试时间；
- GitHub 限流和网络错误按退避时间重试，匿名模式约 60 次/小时，建议配置 Token。

## 9. 运维

### 9.1 健康检查

```bash
curl --cacert <CA证书> https://<server>:7443/api/v1/health
```

会返回服务版本、协议版本、GitHub 模式和是否配置 Token。

### 9.2 备份与恢复

在线备份（服务端运行中也能执行）：

```bash
wherare server backup \
  --data /var/lib/wherare \
  --out /backup/wherare-2026-12-27.tar.gz
```

备份包含数据库快照、`config.toml`、CA/服务器证书和私钥、manifest。**备份包含私钥，必须按敏感文件保护。**

恢复必须先停止服务端：

```bash
wherare server restore \
  --in /backup/wherare-2026-12-27.tar.gz \
  --data /var/lib/wherare \
  --force
```

- 没加 `--force` 时目标目录必须为空；
- 加 `--force` 时旧数据会被移动到 `<data>.pre-restore-*` 目录；
- 运行中的服务端会阻止恢复；
- 恢复会校验归档路径安全、SQLite 完整性和管理员账号。

### 9.3 日志和防火墙

- 服务端日志默认输出到前台终端；`--log-json` 可切换为 JSON。
- 防火墙不由 Wherare 管理；建议只允许局域网网段访问 7443，例如：

```bash
sudo ufw allow from 192.168.0.0/16 to any port 7443 proto tcp
```

- 不要把 7443 直接暴露到公网。

## 10. Windows 说明

Windows 客户端和服务端与 Linux 使用同一套命令，只需把 `wherare` 换成 `wherare.exe` 或对应 exe 文件。

服务端示例：

```powershell
.\wherare.exe server init --data C:\ProgramData\Wherare --listen 0.0.0.0:7443 --username admin
.\wherare.exe server run --data C:\ProgramData\Wherare
```

当前版本自带跨平台实例锁、TLS 和 SQLite 文件处理，但不内置 Windows 服务包装器。长期运行可以使用任务计划程序：

1. 创建任务，触发器设为“启动时”；
2. 操作设为 `C:\Wherare\wherare.exe`，参数 `server run --data C:\ProgramData\Wherare`；
3. 选择“不管用户是否登录都要运行”；
4. 配置失败后重启；
5. 使用 Windows 防火墙只允许局域网访问 TCP 7443。

## 11. 常见问题

| 现象 | 处理 |
|---|---|
| CA 确认提示后反复重问 | 这里要输入 `y` 或 `n`，不要输入指纹字符串 |
| `服务器配置名已存在` | 该客户端已保存同名服务器；用 `--name 新名称`，或加 `--force` 后重新 `join` |
| `--name --force local` 提示参数数量错误 | 正确写法：`--name local --force` |
| 密码长度错误 | 密码至少 10 个字符；失败时邀请码不会被消耗，可以重试 |
| 邀请码无效/已用完 | 让管理员重新创建邀请码；邀请码默认 24h、1 次 |
| 组员写 `direction` 返回 403 | 工作方向只有管理员/组长可发布 |
| 组员改状态/优先级/负责人返回 403 | 这些字段只有管理员/组长可修改 |
| 私有仓库添加失败 | 服务端未配置 `GITHUB_TOKEN` 或 Token 权限不足 |
| 同步显示 `truncated=true` | 触发 256 条/分支上限；用更窄的 `--since/--until` 历史补抓 |
| GitHub 429 | 匿名额度不足或文件过多，配置 Token，等待 `Retry-After` |
| 服务端启动报数据目录被占用 | 已有服务端使用同一数据目录；先停止原进程 |
| 连接不上服务器 | 检查服务端是否运行、URL、局域网、TCP 7443 防火墙 |
| 恢复失败 | 先停止服务端；目标非空时加 `--force` |
| 工作项修改返回 409 | 版本过期，刷新条目后重试；响应会带当前版本 |
| 审计返回 403 | 只有管理员可以查看审计 |

## 12. 安全清单

- [ ] 客户端首次 `join` 时人工核对 CA 指纹；
- [ ] 服务器只监听局域网地址，并用防火墙限制来源网段；
- [ ] 使用专用低权限账号运行服务端，数据目录权限 `0700`；
- [ ] `tokens.toml`、CA/服务器私钥、`config.toml` 权限保持 `0600`；
- [ ] GitHub Token 只放在服务端环境，权限最小化；
- [ ] 至少保留两个可用管理员；
- [ ] 定期执行备份，并保护包含 TLS 私钥的备份归档；
- [ ] 不把 7443 暴露到公网；
- [ ] 升级前备份，升级后检查迁移和证书。

## 13. 相关文档

- [项目 README](../README.md)
- [部署与运维](DEPLOYMENT.md)
- [HTTP API](API.md)
- [安全说明](SECURITY.md)
- [方案与实现对照](DESIGN.md)
