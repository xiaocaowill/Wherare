# 部署与运维

本文覆盖从零部署、GitHub 凭据、客户端接入、服务托管、升级、备份恢复和故障排查。安全边界和凭据设计见 [SECURITY.md](SECURITY.md)，接口细节见 [API.md](API.md)。

## 1. 前置条件

- Linux（主支持）或 Windows（支持作为服务端，但仅做交叉编译验证，尚未在真实 Windows 主机上跑完整集成测试）。
- 服务端机器需要能访问 GitHub API（`https://api.github.com` 或企业 API 地址）。
- 服务端监听端口默认为 TCP 7443，客户端在同一局域网内可以访问。
- 从源码构建需要 Go 1.27+；使用发布产物不需要 Go。
- 服务器数据目录应由专用系统账号持有，权限 `0700`。

## 2. 构建与安装（Linux）

```bash
CGO_ENABLED=0 go build -trimpath -ldflags '-s -w' -o wherare ./cmd/wherare
sudo install -m 0755 wherare /usr/local/bin/wherare
```

也可以使用 `make build`（输出到 `bin/wherare`）或 GoReleaser 配置生成多平台产物。

## 3. 从零初始化服务器

下面以 `/var/lib/wherare` 为数据目录、`wherare` 为服务账号：

```bash
sudo useradd --system --home /var/lib/wherare --shell /usr/sbin/nologin wherare
sudo install -d -o wherare -g wherare -m 0700 /var/lib/wherare
sudo -u wherare /usr/local/bin/wherare server init \
  --data /var/lib/wherare \
  --listen 0.0.0.0:7443 \
  --group "My Team" \
  --username admin
```

初始化步骤：

1. 创建数据目录和 SQLite 数据库；
2. 执行内嵌迁移；
3. 创建唯一的工作组；
4. 创建管理员；
5. 生成 ECDSA P-256 CA 与服务器证书；
6. 写入 `config.toml`。

管理员密码通过隐藏输入读取。自动化场景：

```bash
printf '%s\n' "$ADMIN_PASSWORD" | \
  wherare server init --data /var/lib/wherare --listen 0.0.0.0:7443 \
  --group "My Team" --username admin --password-stdin
```

至少使用 10 个字符；系统不强制大小写/数字/符号组合。

查看初始化结果：

```bash
wherare server info --data /var/lib/wherare
```

记下 `CA 指纹` 和连接地址，客户端首次加入时需要比对。服务器证书 SAN 自动包含：

- `localhost`
- 主机名
- 当前所有非链路本地/组播的网卡 IP（含回环）
- `--tls-name` 额外指定的主机名

## 4. GitHub Token 与网络

Token 只从服务端进程环境读取，不写入数据库，不通过 API 返回：

```bash
export GITHUB_TOKEN=ghp_xxxxxxxx
```

systemd 使用 `/etc/wherare/wherare.env`（权限 `0600`）提供：

```text
GITHUB_TOKEN=ghp_xxxxxxxx
# 可选：GitHub Enterprise API 地址
# WHERARE_GITHUB_API_URL=https://github.example.com/api/v3
```

权限建议：

- 细粒度 Token：`Contents: Read` + `Metadata: Read`；
- 经典 Token：公共仓库 `public_repo`，私有仓库 `repo`。

没有 Token 时以匿名模式运行：公共仓库可读，额度约为来源 IP 每小时 60 次，私有仓库添加时直接拒绝。服务端支持标准代理环境变量（`HTTPS_PROXY` 等）。

## 5. systemd 托管

示例 unit 在 [contrib/systemd/wherare.service](../contrib/systemd/wherare.service)：

```bash
sudo install -d -m 0755 -o root -g root /etc/wherare
sudo install -m 0600 -o root -g root contrib/wherare.env.example /etc/wherare/wherare.env
# 编辑 /etc/wherare/wherare.env，填入 GITHUB_TOKEN
sudo install -m 0644 contrib/systemd/wherare.service /etc/systemd/system/wherare.service
sudo systemctl daemon-reload
sudo systemctl enable --now wherare
sudo systemctl status wherare
sudo journalctl -u wherare -f
```

unit 使用：

- 非 root 的 `wherare` 用户；
- `StateDirectory=wherare`，对应 `/var/lib/wherare`；
- `UMask=0077`；
- `ProtectSystem=strict`、`ProtectHome=true`，只允许写数据目录；
- `Restart=on-failure`。

### 防火墙

只允许局域网访问 7443。例如使用 ufw：

```bash
sudo ufw allow from 192.168.0.0/16 to any port 7443 proto tcp
```

不要把端口直接映射到公网。服务端自身不提供公网部署、账号锁定解锁或 Web 认证层。

## 6. 客户端首次接入

在成员机器：

```bash
wherare join https://192.168.1.10:7443 --name office
```

1. 客户端连接服务器，展示 CA 指纹和证书链；
2. 用户与服务器本机 `wherare server info` 显示的 CA 指纹比对；
3. 确认后保存 CA 证书与服务器配置；
4. 选择登录已有账号，或使用邀请码注册。

管理员创建邀请码：

```bash
# 已登录的客户端
wherare --server office invites create --expires 24h --max-uses 1

# 或在服务器本机
wherare server invite create --data /var/lib/wherare --expires 24h --max-uses 1
```

注册/登录后：

```bash
wherare --server office status
wherare --server office whoami
```

非交互注册示例：

```bash
printf '%s\n' "$USER_PASSWORD" | wherare join \
  https://192.168.1.10:7443 \
  --name office \
  --fingerprint "CA-FINGERPRINT-FROM-SERVER" \
  --register --invite "INVITE-CODE" --username alice --display-name "Alice"
```

如果服务器重装导致 CA 变化，客户端会拒绝连接；核对新指纹后使用：

```bash
wherare join https://192.168.1.10:7443 --name office --force
```

## 7. 仓库、同步与配置

管理员或组长添加仓库：

```bash
wherare --server office repos add org/app
```

默认同步配置：

- 首次回溯窗口：30 天；
- 每分支最多 256 条；
- 定时同步间隔：10 分钟；
- 增量重叠窗口：300 秒。

在线修改（管理员）：

```bash
wherare --server office settings show
wherare --server office settings set --window-days 30 --max-commits 256 \
  --interval-minutes 10 --overlap-seconds 300
```

仓库级覆盖（组长/管理员）：

```bash
wherare --server office repos add org/app --window-days 14 --max-commits 128
wherare --server office repos update org/app --max-commits 0   # 0 恢复使用全局默认值
```

触发同步：

```bash
wherare --server office sync --repo org/app
wherare --server office sync --repo org/app --no-wait

# 历史补抓（管理员/组长，必须指定 since）
wherare --server office sync --repo org/app --history \
  --since 2026-01-01 --until 2026-02-01 --branch dev
```

同步任务状态包含 `truncated`、分支处理/跳过数量、抓取/新增数量、错误信息。定时同步与手动同步会合并到同一仓库的同一个运行任务。

## 8. 备份与恢复

### 在线备份

```bash
install -d -m 0700 /backup/wherare
wherare server backup --data /var/lib/wherare \
  --out /backup/wherare/wherare-2026-12-27.tar.gz
```

备份使用 SQLite `VACUUM INTO` 一致性快照，归档内含数据库、配置、CA 和服务器证书/私钥、manifest。归档权限为 `0600`，应使用单独的加密/离线介质保存。

### 恢复

先停止服务端（systemd：`sudo systemctl stop wherare`；Windows：停止计划任务）：

```bash
wherare server restore \
  --in /backup/wherare/wherare-2026-12-27.tar.gz \
  --data /var/lib/wherare \
  --force
```

`--force` 会先把原数据目录移动到 `<path>.pre-restore-YYYYMMDD-HHMMSS`，再安装恢复结果。没有 `--force` 时目标目录必须为空。恢复前会检查：

- 归档路径不包含 `..`、绝对路径或链接条目；
- 必要文件（数据库、配置、TLS 文件）存在；
- SQLite `PRAGMA integrity_check` 通过；
- 工作组存在且至少有一个可用管理员；
- 目标目录没有被运行中的服务端持有实例锁。

恢复完成后再启动服务端。备份中的 CA 会被保留，因此原客户端的 CA 指纹仍然有效。

## 9. 升级

1. 备份；
2. 停止服务端；
3. 替换二进制；
4. 启动服务端（启动时自动执行尚未应用的数据库迁移并检查/重签服务器证书）；
5. 检查 `wherare server info` 和日志。

```bash
sudo systemctl stop wherare
sudo install -m 0755 ./wherare /usr/local/bin/wherare
sudo systemctl start wherare
sudo journalctl -u wherare -n 100
```

如果升级引入新的迁移，请先用测试备份在临时数据目录验证恢复/启动流程。

## 10. Windows 服务器

Windows 上的代码路径与 Linux 共用，文件锁、TLS、SQLite 和路径处理均跨平台。当前版本不内置 Windows 服务包装器，推荐使用任务计划程序运行前台进程。

示例：

```powershell
.\wherare.exe server init --data C:\ProgramData\Wherare `
  --listen 0.0.0.0:7443 --group "My Team" --username admin
.\wherare.exe server run --data C:\ProgramData\Wherare
```

任务计划程序建议：

- 使用专用服务账号；
- 触发器：启动时；
- 操作：`C:\Wherare\wherare.exe`，参数 `server run --data C:\ProgramData\Wherare`；
- 起始于：`C:\Wherare`；
- “不管用户是否登录都要运行”；
- 失败时重新启动；
- 将数据目录 ACL 限制为服务账号和必要的管理员。

防火墙：

```powershell
New-NetFirewallRule -DisplayName "Wherare" -Direction Inbound `
  -Protocol TCP -LocalPort 7443 -Action Allow -RemoteAddress LocalSubnet
```

Windows 注意事项：

- 服务端证书 SAN 在启动时获取当前网卡 IP；网络切换后重启服务端。
- 路径可使用 `--data "D:\Wherare Data"`，包含空格时请加引号。
- Windows 控制台没有 systemd 的日志轮转，建议将 stdout/stderr 重定向到文件或使用集中日志采集。
- 如果使用任务计划程序，确保服务端环境的 `PATH` 或显式环境中包含所需变量；GitHub Token 可通过任务计划程序的“环境变量”或系统环境变量提供。

## 11. 配置参考

### 服务端 `config.toml`

```toml
listen = "0.0.0.0:7443"
group_name = "My Team"
session_days = 30
tls_names = ["wherare.example.lan"]
```

- `session_days` 在初始化时通过 `--session-days` 设置；之后可修改此文件并重启服务端。
- `tls_names` 可手动追加，或初始化时用多个 `--tls-name`。
- `--listen` 在 `server run` 上仅临时覆盖配置文件。

### 客户端 `config.toml`

```toml
default_server = "office"

[servers.office]
url = "https://192.168.1.10:7443"
ca_file = "office.ca.crt"
fingerprint = "AA:BB:CC:..."
username = "alice"
```

会话令牌存放在同目录的 `tokens.toml`，CA 证书为 `<name>.ca.crt`。这两个文件均按 `0600` 创建/使用。

## 12. 故障排查

| 现象 | 可能原因与处理 |
|---|---|
| `服务器尚未初始化` | 数据目录下没有数据库，先执行 `server init` |
| `数据目录已被另一个 Wherare 服务端进程占用` | 已有 `server run` 在运行，或遗留进程持有 `server.lock`；先停止旧进程/服务 |
| `listen on ... address already in use` | 7443 已被占用；修改监听地址或停止占用进程 |
| 客户端提示 CA 指纹不匹配 | 服务器重装/换 CA，或有人冒充；核对 `server info` 后决定是否 `join --force` |
| 客户端 TLS 证书错误 | 服务器 IP/主机名变化、系统时间错误或证书未覆盖当前地址；重启服务端触发 SAN 重签，并核对系统时间 |
| 添加私有仓库时报需要 Token | 服务端未设置 `GITHUB_TOKEN`，或 Token 权限不足 |
| GitHub 429 / `rate_limited` | 匿名 60 次/小时额度不足，配置 Token；等待 `Retry-After` 或重置时间 |
| 同步 `truncated=true` | 达到每分支 256 条上限；用更窄的 `--since/--until` 历史补抓缺失区间 |
| `该仓库正在执行其他同步任务` | 同一仓库已有同步；等待完成或使用 `--no-wait` 查看现有任务 |
| 登录返回 429 | 登录失败尝试过多，等待约 1 分钟或换网络/用户名；检查审计记录 |
| `必须至少保留一个可用的管理员` | 增加/启用另一个管理员后再降级当前管理员 |
| 恢复被拒绝 | 目标目录非空且未加 `--force`，或被服务端实例锁占用；先停止服务端，必要时加 `--force` |
| 更新/删除工作项返回 409 | 版本过期；重新获取条目后重试，响应会带当前版本 |
| 组员写入返回 403 | 权限限制；由管理员/组长执行，或让组员只编辑自己的 Bug/备忘 |

## 13. 运维注意

- 当前只支持单工作组，但数据库表结构已为多组预留；不要手工插入额外组行。
- 服务端日志会记录请求方法、路径、状态、耗时和用户，不记录密码、令牌、邀请码或 GitHub Token。
- 定时同步器每 30 秒检查一次到期仓库；实际间隔按 `sync_interval_minutes` 控制。
- 失败退避会在仓库状态表中保留；手动触发会绕过“下次重试时间”，但仍受 5 秒触发最小间隔约束。
- 备份/恢复是唯一支持的数据迁移路径；不要直接复制正在写入的 SQLite 主库文件。
