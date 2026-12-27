# HTTP API

服务端在 HTTPS 上提供 `/api/v1` JSON API。客户端 `wherare` 即通过该 API 工作，也可以由脚本直接调用。

## 约定

- 基址：`https://<server>:7443/api/v1`
- 请求/响应：UTF-8 JSON。
- 时间：UTC RFC 3339 字符串；数据库内部使用 Unix 秒。
- 认证：除 `GET /health`、`POST /auth/login`、`POST /auth/register` 外，全部需要：

```http
Authorization: Bearer <session-token>
```

- 请求体最多 1 MiB；工作项正文最多 64 KiB。
- JSON 解码严格：未知字段会被拒绝。
- 错误统一格式：

```json
{
  "error": {
    "code": "forbidden",
    "message": "只有组长或管理员可以执行此操作"
  }
}
```

- 工作项版本冲突的错误会额外带 `current_version`：

```json
{
  "error": {
    "code": "conflict",
    "message": "工作项已被其他人修改，请刷新后重试",
    "current_version": 7
  }
}
```

### 错误码

| 错误码 | 常见 HTTP 状态 | 含义 |
|---|---|---|
| `validation_failed` | 400 | 参数/业务校验失败 |
| `unauthenticated` | 401 | 缺少/失效会话或登录失败 |
| `forbidden` | 403 | 权限不足 |
| `not_found` | 404 | 资源不存在 |
| `conflict` | 409 | 资源冲突、版本冲突、同步冲突 |
| `rate_limited` | 429 | 登录、同步触发或 GitHub 限流 |
| `github_unavailable` | 502 | 访问 GitHub 失败 |
| `internal_error` | 500/503 | 服务端内部错误或正在关闭 |

### 分页

- `GET /commits`：不透明游标 `next_cursor`，通过 `cursor` 传回；
- `GET /items`、`GET /audit`：数字 ID 游标，通过 `cursor` 传回；
- 其它列表（成员、仓库、邀请、分支）当前返回完整列表；
- 列表 `limit` 最大 500（提交默认 50，工作项默认 50，审计默认 50）。

## 公共接口

### `GET /health`

```json
{
  "name": "wherare",
  "version": "0.1.0",
  "protocol": 1,
  "min_client_version": "0.1.0",
  "github_token_configured": true,
  "github_mode": "token",
  "time": "2026-12-27T05:00:00Z"
}
```

`github_mode` 为 `token` 或 `anonymous`。不返回 Token 本身。

### `POST /auth/login`

请求：

```json
{"username": "alice", "password": "..."}
```

成功返回：

```json
{
  "token": "...",
  "expires_at": "2027-01-26T05:00:00Z",
  "user": {"id": 2, "username": "alice", "display_name": "Alice", "is_admin": false, "disabled": false, "created_at": "..."},
  "role": "leader",
  "group": {"id": 1, "name": "My Team", "created_at": "..."}
}
```

失败统一返回 401 `unauthenticated`，不区分用户名不存在与密码错误。登录失败按 IP+用户名限流，超出时 429 `rate_limited`。

### `POST /auth/register`

请求：

```json
{
  "username": "alice",
  "display_name": "Alice",
  "password": "...",
  "invite_code": "XXXX-XXXX-XXXX-XXXX"
}
```

成功返回 201，与登录响应相同的结构（包含会话令牌）。用户名大小写不敏感唯一，格式为 3–32 个 `[A-Za-z0-9._-]` 且以字母/数字开头。

## 账号、工作组与邀请

所有接口需要认证，除非另行说明。

| 方法与路径 | 权限 | 说明 |
|---|---|---|
| `POST /auth/logout` | 本人 | 吊销当前会话，204 |
| `GET /me` | 任意登录用户 | 当前用户、角色、工作组、服务端版本 |
| `POST /me/password` | 本人 | `{old_password,new_password}`，204；吊销其它会话 |
| `GET /group` | 任意登录用户 | 当前工作组 |
| `GET /members` | 任意登录用户 | 成员及角色/停用状态 |
| `PATCH /members/{id}` | 管理员 | `{role:"leader"|"member"}` |
| `GET /invites` | 管理员 | 邀请码列表（不返回明文 code） |
| `POST /invites` | 管理员 | 创建邀请码，返回明文 code 一次 |
| `DELETE /invites/{id}` | 管理员 | 撤销未使用且未过期的邀请码 |

创建邀请码请求：

```json
{"expires_in_seconds": 86400, "max_uses": 1}
```

`expires_in_seconds` 默认 86400，范围 60 秒–30 天；`max_uses` 默认 1，范围 1–1000。

管理员账号的成员角色不能通过 `PATCH /members/{id}` 修改（管理员身份由 `is_admin` 决定）；至少保留一个可用管理员。

## 仓库、分支与同步

| 方法与路径 | 权限 | 说明 |
|---|---|---|
| `GET /repos` | 任意登录用户 | 仓库、分支统计、同步状态 |
| `POST /repos` | 管理员/组长 | 添加仓库 |
| `GET /repos/{id}` | 任意登录用户 | 单个仓库 |
| `PATCH /repos/{id}` | 管理员/组长 | 修改仓库级覆盖配置 |
| `DELETE /repos/{id}` | 管理员/组长 | 删除仓库及提交缓存 |
| `GET /repos/{id}/branches` | 任意登录用户 | 已缓存分支 |
| `POST /repos/{id}/sync` | 见下 | 触发该仓库同步 |
| `POST /sync` | 见下 | 触发指定仓库同步 |
| `GET /sync/runs/{id}` | 任意登录用户 | 查询任务状态 |
| `GET /sync/status` | 任意登录用户 | 仓库状态、默认配置、GitHub 模式 |

添加仓库：

```json
{"full_name": "org/app", "window_days": 14, "max_commits": 128}
```

`window_days`/`max_commits` 可省略（使用全局默认）。`0` 在仓库更新中表示清除覆盖、回退到全局默认；新增时 `0` 视为未设置。添加时先调用 GitHub 仓库接口验证可访问性；无 Token 时私有仓库会直接返回 400。

触发同步：

```json
{
  "repo_id": 1,
  "mode": "incremental",
  "since": "2026-01-01T00:00:00Z",
  "until": "2026-02-01T00:00:00Z",
  "branch": "dev"
}
```

- `mode=incremental`：普通增量，所有登录用户可触发，会合并并发请求并受最小触发间隔约束；
- `mode=history`：历史补抓，仅管理员/组长，必须提供 `since`，`until` 默认当前时间，`branch` 可选；不改变增量水位；
- `mode` 为空时，如提供 `since`/`until`/`branch` 则按 `history` 处理，否则按 `incremental`；
- 同一仓库已有历史任务或不同模式任务时返回 409。

响应为 `SyncRun`，此时通常为 202：

```json
{
  "id": "run_...",
  "repo_id": 1,
  "repo": "org/app",
  "mode": "incremental",
  "trigger": "api",
  "triggered_by": "alice",
  "status": "running",
  "started_at": "...",
  "pages": 0,
  "fetched": 0,
  "upserted": 0,
  "truncated": false,
  "branches_processed": 0,
  "branches_skipped": 0
}
```

`status` 为 `running`、`success` 或 `failed`。同步完成后通过 `GET /sync/runs/{id}` 查看 `finished_at`、计数和错误。

## 提交查询

`GET /commits` 查询参数：

| 参数 | 说明 |
|---|---|
| `repo_id` 或 `repo` | 仓库 ID 或 `owner/repo`；不能同时给出不一致值 |
| `branch` | 分支名，按提交-分支关联过滤 |
| `since` / `until` | RFC 3339 或 `YYYY-MM-DD` |
| `author` | 作者/提交者姓名或邮箱子串 |
| `q` | 提交说明或 SHA 关键字 |
| `limit` | 1–500，默认 50 |
| `cursor` | 上一页的 `next_cursor` |

返回：

```json
{
  "commits": [
    {
      "id": 15,
      "repo_id": 1,
      "repo": "org/app",
      "sha": "abc...",
      "author_name": "Alice",
      "author_email": "alice@example.com",
      "committer_name": "Alice",
      "committer_email": "alice@example.com",
      "committed_at": "...",
      "summary": "fix login",
      "message": "fix login\n\n...",
      "html_url": "https://github.com/org/app/commit/abc...",
      "fetched_at": "...",
      "branches": ["main", "dev"]
    }
  ],
  "next_cursor": "..."
}
```

提交只保存一份，`branches` 是关联的所有分支。

## 工作项

| 方法与路径 | 权限 | 说明 |
|---|---|---|
| `GET /items` | 任意登录用户 | 过滤列表 |
| `POST /items` | 见下 | 创建 |
| `GET /items/{id}` | 任意登录用户 | 详情 |
| `PATCH /items/{id}` | 见下 | 修改，必须带 `version` |
| `GET /items/{id}/history` | 任意登录用户 | 历史版本 |

列表查询参数：`kind`、`status`、`priority`、`q`、`mine=true`、`assignee_id`、`created_by_id`、`limit`、`cursor`。

类型与状态：

| kind | 允许状态 | 默认状态 |
|---|---|---|
| `direction` | `active`、`paused`、`done` | `active` |
| `bug` | `open`、`in_progress`、`fixed`、`wontfix` | `open` |
| `memo` | `active`、`archived` | `active` |

优先级：`low`、`normal`、`high`、`urgent`。

创建请求：

```json
{
  "kind": "bug",
  "title": "登录超时",
  "body_md": "...",
  "status": "open",
  "priority": "normal",
  "assignee_user_id": 2
}
```

- 管理员/组长可创建任意类型，并可设置状态、优先级、负责人；
- 组员不能创建 `direction`，不能设置状态、优先级、负责人；
- 组员创建的 Bug 默认 `open`、备忘/意见默认 `active`，无需审核，立即可见；
- 组员不能修改自己条目的状态、优先级、负责人。

修改请求需要当前版本，并可以只带要修改的字段：

```json
{
  "version": 3,
  "title": "...",
  "body_md": "...",
  "status": "in_progress",
  "priority": "high",
  "assignee_user_id": 2,
  "clear_assignee": false
}
```

`assignee_user_id` 与 `clear_assignee=true` 不能同时使用。成功时版本加 1 并写入历史；版本不匹配返回 409 和 `current_version`。

## 审计与配置

| 方法与路径 | 权限 | 说明 |
|---|---|---|
| `GET /audit` | 管理员 | `limit`/`cursor`，审计列表 |
| `GET /settings` | 任意登录用户 | 当前同步默认配置 |
| `PATCH /settings` | 管理员 | 修改同步默认配置 |

配置字段：

```json
{
  "window_days": 30,
  "max_commits": 256,
  "interval_minutes": 10,
  "overlap_seconds": 300
}
```

`PATCH` 可只带部分字段。校验范围：`window_days` 1–3650，`max_commits` 1–10000，`interval_minutes` 1–1440，`overlap_seconds` 0–3600。

## 备注

- API 版本固定在路径中的 `v1`，`/health` 的 `protocol` 字段为 1。
- 没有内建 CORS，不支持浏览器跨域调用；它是给 CLI/受控脚本使用的服务端 API。
- 仓库/成员/邀请等小列表当前没有分页。
- 数据库中的会话/邀请/用户 ID 与 GitHub 数据都只存在于服务端；客户端不保存提交缓存。
