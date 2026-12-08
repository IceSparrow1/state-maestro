# StateMaestro

外置 FSM 状态编排 MCP Server：作为多 Agent 协作团队（`leader` + `designer` / `coder` / `reviewer`）的外部状态中枢与进度看板。

- **确定性**：状态迁移由一张固定规则表决定；未定义的 `(state, event)` 组合直接拒绝，不改变状态、不写脏轨迹。
- **事务一致**：快照更新与轨迹追加在同一个 SQLite 事务内完成，要么都生效，要么都不生效。
- **架构克制**：Go 标准库 + MCP Go SDK + 纯 Go SQLite 驱动，无 CGO，依赖极简。

## 边界

本服务**只负责状态机与轨迹管理**：

- 不执行任何 Git 命令，不读写业务代码库，不拉起任何子 Bot。
- 不收集子 Bot 的执行 loop 日志，只记录状态跃迁级别的结果摘要与证据引用（文件路径、文件名、Git ref 等）。

## 快速开始

需要 Go 1.25.12 或更高版本（`go.mod` 声明 `go 1.25.12`；本机 Go 版本较低时，`GOTOOLCHAIN=auto` 会自动切换工具链）。

```bash
go build -o state-maestro ./cmd/state-maestro

# 纯 Go 的 SQLite 驱动，无 CGO，可直接交叉编译
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -o state-maestro-linux-amd64 ./cmd/state-maestro
```

### Streamable HTTP（推荐，供外部 Bot Team App 与其他 Agent 跨端连接）

```bash
export STATE_MAESTRO_AUTH_TOKEN="$(openssl rand -hex 32)"
./state-maestro -transport http -addr 127.0.0.1:8765
```

用 curl 验证（Streamable HTTP 规范要求 `Accept` 同时声明两种媒体类型）：

```bash
URL=http://127.0.0.1:8765/mcp
H1='Content-Type: application/json'
H2='Accept: application/json, text/event-stream'
H3="Authorization: Bearer $STATE_MAESTRO_AUTH_TOKEN"
mcp() { curl -s -X POST -H "$H1" -H "$H2" -H "$H3" -d "$1" $URL; }

curl -s http://127.0.0.1:8765/healthz                     # {"status":"ok"}

# 列出工具
mcp '{"jsonrpc":"2.0","id":1,"method":"tools/list"}'; echo

# 创建任务，返回快照与给 leader 的 action / next_bot / instruction
CREATED=$(mcp '{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"fsm_create","arguments":{"project":"shop","worktree":"feature/login","worktree_path":"/repo/feature-login","metadata":{"title":"登录改造"}}}}')
printf '%s\n' "$CREATED"

# 提交事件推进状态机（task_id 取自上一步的响应）
TASK_ID=$(printf '%s' "$CREATED" | grep -o '"task_id":"t-[a-z2-7]*"' | head -1 | cut -d'"' -f4)
mcp "{\"jsonrpc\":\"2.0\",\"id\":3,\"method\":\"tools/call\",\"params\":{\"name\":\"fsm_transition\",\"arguments\":{\"task_id\":\"$TASK_ID\",\"event\":\"START_DESIGN\",\"summary\":\"开始设计\"}}}"; echo
```

HTTP 端点的行为：

- 端点默认在 `/mcp`，另有不鉴权的健康检查 `/healthz`；访问其他路径返回 404 并提示端点位置。
- **无状态**：不下发 `Mcp-Session-Id`，不要求先 `initialize`，每个请求独立处理；只接受 `POST`，响应体是普通 JSON（不是 SSE）。
- 收到 `SIGINT` / `SIGTERM` 后优雅退出。

### stdio（本地调试）

```bash
./state-maestro -transport stdio
```

stdio 模式下 stdout 是协议通道，日志只写 stderr。手工调试时可以用管道灌入 JSON-RPC，但要**保持 stdin 打开到响应返回**——stdin 关闭即视为会话结束，之后再到达的响应会被丢弃：

```bash
{
  printf '%s\n' '{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"manual","version":"0"}}}'
  printf '%s\n' '{"jsonrpc":"2.0","method":"notifications/initialized"}'
  printf '%s\n' '{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"fsm_list_tasks","arguments":{}}}'
  sleep 1   # 等响应写回后再关闭 stdin
} | ./state-maestro -transport stdio
```

## 配置

启动参数与环境变量等价，优先级为 **命令行 flag > 环境变量 > 默认值**。

| Flag | 环境变量 | 默认值 | 说明 |
| --- | --- | --- | --- |
| `-transport` | `STATE_MAESTRO_TRANSPORT` | `http` | `http` 或 `stdio` |
| `-addr` | `STATE_MAESTRO_ADDR` | `127.0.0.1:8765` | HTTP 监听地址 `host:port` |
| `-db` | `STATE_MAESTRO_DB` | `~/.state-maestro/state-maestro.db` | SQLite 文件路径；父目录自动创建，支持开头的 `~` |
| `-token` | `STATE_MAESTRO_AUTH_TOKEN` | 空 | Bearer Token，为空表示不鉴权 |
| `-mcp-path` | `STATE_MAESTRO_MCP_PATH` | `/mcp` | MCP 端点路径 |
| `-log-level` | `STATE_MAESTRO_LOG_LEVEL` | `info` | `debug` / `info` / `warn` / `error` |

```bash
./state-maestro -h
```

默认数据库放在用户目录下，是为了不被 stdio 模式下 MCP 客户端的任意工作目录污染。所有实例（包括 stdio 与 HTTP）指向同一个文件时共享同一份状态；SQLite 的 WAL 与 `busy_timeout` 保证多进程读写安全。

### 鉴权

配置了 Token 后，MCP 端点要求请求头 `Authorization: Bearer <token>`（scheme 大小写不敏感）；缺失或错误时返回 `401` 并带 `WWW-Authenticate: Bearer realm="state-maestro"`。Token 比较使用常数时间算法，且不会出现在日志与用法说明里。

未配置 Token 时不鉴权，启动日志会给出警告。HTTP 模式未启用鉴权时，能访问该端口的客户端都可以读写全部任务。

## MCP 客户端接入

### ZCode

写入 `~/.zcode/cli/config.json`（用户级）或 `<repo>/.zcode/config.json`（工作区级）的 `mcp.servers`，改完重启会话：

```json
{
  "mcp": {
    "servers": {
      "state-maestro": {
        "type": "http",
        "url": "http://127.0.0.1:8765/mcp",
        "headers": { "Authorization": "Bearer <TOKEN>" }
      }
    }
  }
}
```

stdio 方式（由客户端拉起进程；配置文件里请写绝对路径，不要添加表外字段）：

```json
{
  "mcp": {
    "servers": {
      "state-maestro": {
        "type": "stdio",
        "command": "/absolute/path/state-maestro",
        "args": ["-transport", "stdio"]
      }
    }
  }
}
```

### 其他使用 `mcpServers` 配置格式的客户端

```json
{
  "mcpServers": {
    "state-maestro": {
      "type": "http",
      "url": "http://127.0.0.1:8765/mcp",
      "headers": { "Authorization": "Bearer <TOKEN>" }
    }
  }
}
```

### TypeScript / JavaScript（`@modelcontextprotocol/sdk` 1.x）

```ts
import { Client } from "@modelcontextprotocol/sdk/client/index.js";
import { StreamableHTTPClientTransport } from "@modelcontextprotocol/sdk/client/streamableHttp.js";

const transport = new StreamableHTTPClientTransport(new URL("http://127.0.0.1:8765/mcp"), {
  requestInit: { headers: { Authorization: `Bearer ${process.env.STATE_MAESTRO_AUTH_TOKEN}` } },
});
const client = new Client({ name: "leader", version: "1.0.0" });
await client.connect(transport);

const created = await client.callTool({
  name: "fsm_create",
  arguments: { project: "shop", worktree: "feature/login", worktree_path: "/repo/feature-login" },
});
const task = created.structuredContent; // { task_id, state, action, next_bot, instruction, ... }

const moved = await client.callTool({
  name: "fsm_transition",
  arguments: { task_id: task.task_id, event: "START_DESIGN", summary: "开始设计" },
});
if (moved.isError) throw new Error(moved.content[0].text); // 形如 "[ILLEGAL_TRANSITION] ..."

await client.close();
```

stdio 方式把 transport 换成：

```ts
import { StdioClientTransport } from "@modelcontextprotocol/sdk/client/stdio.js";

const transport = new StdioClientTransport({
  command: "/absolute/path/state-maestro",
  args: ["-transport", "stdio"],
});
```

### Go（`github.com/modelcontextprotocol/go-sdk`）

完整可运行的示例见 [`examples/http-client`](examples/http-client/main.go) 与 [`examples/stdio-client`](examples/stdio-client/main.go)。核心用法：

```go
client := mcp.NewClient(&mcp.Implementation{Name: "leader", Version: "1.0.0"}, nil)
session, err := client.Connect(ctx, &mcp.StreamableClientTransport{
	Endpoint:   "http://127.0.0.1:8765/mcp",
	HTTPClient: &http.Client{Transport: bearerTransport{token: "<TOKEN>"}}, // 自定义 http.RoundTripper：给请求加 Authorization 头
}, nil)
if err != nil {
	return err // 协议层错误（网络、鉴权）
}
defer session.Close()

res, err := session.CallTool(ctx, &mcp.CallToolParams{
	Name:      "fsm_transition",
	Arguments: map[string]any{"task_id": "t-xxxxxxxxxxxx", "event": "START_DESIGN", "summary": "开始设计"},
})
if err != nil {
	return err
}
if res.IsError {
	return errors.New(resultText(res)) // 业务拒绝：Content 里的文本形如 "[ILLEGAL_TRANSITION] ..."
}
raw, _ := json.Marshal(res.StructuredContent) // 结构化结果
```

直接运行示例：

```bash
go run ./examples/http-client -url http://127.0.0.1:8765/mcp -token <TOKEN>
go run ./examples/stdio-client -server /absolute/path/state-maestro
```

## 工具

所有工具同时返回文本内容与结构化内容（`structuredContent`），结构化内容由 `outputSchema` 约束。入参先按 `inputSchema` 校验：禁止未知参数、类型不符、缺少必填项，取值必须在 `enum` 内。枚举型入参（`fsm_transition` 的 `event` / `actor` / `target_state`、`fsm_get_trajectory` 的 `order`、`fsm_list_tasks` 的 `state`）都带标准的 `enum` 约束，Agent 客户端可直接做结构化约束解码。

| 工具 | 作用 | 只读 |
| --- | --- | --- |
| `fsm_create` | 创建任务（初始状态 `CREATED`） | |
| `fsm_get_state` | 读取当前状态快照（不含轨迹） | ✓ |
| `fsm_transition` | 提交事件，推进状态机 | |
| `fsm_get_trajectory` | 分页读取迁移轨迹 | ✓ |
| `fsm_list_tasks` | 精简的任务看板 | ✓ |

### `fsm_create`

| 参数 | 必填 | 说明 |
| --- | --- | --- |
| `project` | ✓ | 项目名 |
| `worktree` | ✓ | 分支 / worktree 标识 |
| `worktree_path` | ✓ | 该 worktree 的目录路径 |
| `task_id` | | 自定义任务 ID；不传则生成 `t-` 加 12 位小写 base32 |
| `evidence` | | 初始证据引用（对象） |
| `metadata` | | 自定义描述信息（对象） |
| `max_code_retries` | | 最多允许自动重试的次数，默认 3，不能为负；0 表示首次失败即熔断 |
| `max_review_bounces` | | 最多允许审查打回的次数，默认 3，不能为负；0 表示首次打回即熔断 |

同一 `(project, worktree)` 同时只允许一个未完结（非 `DONE` / `ABORTED`）的任务；该约束由数据库的部分唯一索引保证，任务完结后可以重新创建。业务锚点（`project` / `worktree` / `worktree_path`）创建后不可变。

### `fsm_get_state`

`task_id`，或 `project` + `worktree`（二选一）。按 `(project, worktree)` 查询时优先返回活跃任务；没有活跃任务则返回最近更新（`updated_at` 最新）的终态任务。

返回轻量快照，共 13 个字段：`task_id`、`project`、`worktree`、`worktree_path`、`state`、`guards`、`evidence`、`metadata`、`action`、`next_bot`、`instruction`、`created_at`、`updated_at`。

### `fsm_transition`

| 参数 | 必填 | 说明 |
| --- | --- | --- |
| `task_id` | ✓ | 任务 ID |
| `event` | ✓ | 事件名，见下方迁移规则 |
| `summary` | ✓ | 结果摘要；去首尾空白并截断到 500 字符 |
| `actor` | | `leader` / `designer` / `coder` / `reviewer` / `user`，默认 `leader` |
| `is_same_issue` | | leader 判定本次失败/打回与上一轮是同一问题；仅 `CODE_FAILED` / `REVIEW_REJECTED` 有效，默认 `false` |
| `target_state` | 仅 `HUMAN_RESUME` | `DESIGNING` / `CODING` / `REVIEWING` 之一 |
| `evidence_patch` | | 增量合并到 `evidence` |
| `metadata_patch` | | 增量合并到 `metadata` |

返回迁移后的快照（同 `fsm_get_state`），外加 `from_state`、`event`、`seq`（本次迁移在轨迹中的序号）。发生熔断时 `state` 为 `BLOCKED`，原因在 `guards.block_reason`。

### `fsm_get_trajectory`

`task_id`（必填）；`limit`（默认 20，1–200）、`offset`（默认 0）、`order`（`asc` 从早到晚 / `desc` 最新在前，默认 `asc`）。`offset` 作用于排序后的结果集。

返回 `{ task_id, total, limit, offset, order, items[] }`（`items` 为空时是 `[]`，不是 `null`），每项含 `seq`、`from_state`、`event`、`to_state`、`actor`、`summary`、`evidence_delta`（本次提交的增量，未提交时为 `null`）、`created_at`。

### `fsm_list_tasks`

`project`、`worktree`、`state`、`active_only`（只看未完结任务）、`limit`（默认 50，1–500）均为可选。

返回 `{ tasks[], count }`（`tasks` 为空时是 `[]`），最近更新的在前。每项含 `task_id`、`project`、`worktree`、`worktree_path`、`state`、`updated_at` 与 `metadata` 摘要（只保留顶层标量，字符串截断到 200 字符）；不含 `guards` 与 `evidence`。

## 状态机

| 状态 | 含义 | `action` | `next_bot` |
| --- | --- | --- | --- |
| `CREATED` | 已创建，待启动设计 | `DISPATCH_BOT` | `designer` |
| `DESIGNING` | 设计中 | `DISPATCH_BOT` | `designer` |
| `WAIT_SPEC_APPROVAL` | **人工介入点 1**：等待审核 Spec | `WAIT_USER` | `null` |
| `CODING` | 开发与自测中 | `DISPATCH_BOT` | `coder` |
| `REVIEWING` | 独立审查中 | `DISPATCH_BOT` | `reviewer` |
| `WAIT_FINAL_APPROVAL` | **人工介入点 2**：Bot Review 通过，等待最终验收 | `WAIT_USER` | `null` |
| `BLOCKED` | 熔断挂起，等待人工排障或拍板 | `WAIT_USER` | `null` |
| `DONE` | 终态：交付完成 | `DONE` | `null` |
| `ABORTED` | 终态：任务中止 | `DONE` | `null` |

合法迁移（其余 `(state, event)` 组合一律拒绝）：

| # | 当前状态 + 事件 | 目标状态 | 守卫与副作用 |
| --- | --- | --- | --- |
| 1 | `CREATED` + `START_DESIGN` | `DESIGNING` | |
| 2 | `DESIGNING` + `SPEC_READY` | `WAIT_SPEC_APPROVAL` | |
| 3 | `DESIGNING` + `NEED_CLARIFICATION` | `BLOCKED` | `block_reason = summary` |
| 4 | `WAIT_SPEC_APPROVAL` + `SPEC_APPROVED` | `CODING` | |
| 5 | `WAIT_SPEC_APPROVAL` + `SPEC_REJECTED` | `DESIGNING` | |
| 6 | `CODING` + `CODE_SUBMITTED` | `REVIEWING` | 清空 `last_code_error` |
| 7 | `CODING` + `CODE_FAILED` | 见右 | `is_same_issue` 为真 → `BLOCKED`（`[CODE_STALLED]`）；`code_retries` 已达 `max_code_retries` → `BLOCKED`（`[CODE_RETRY_EXCEEDED]`）；否则留在 `CODING`，`code_retries += 1` 并更新 `last_code_error` |
| 8 | `CODING` + `SPEC_DEFECT` | `BLOCKED` | `block_reason = summary`（禁止开发直接打回设计） |
| 9 | `REVIEWING` + `REVIEW_APPROVED` | `WAIT_FINAL_APPROVAL` | 清空 `last_review_rejection` |
| 10 | `REVIEWING` + `REVIEW_REJECTED` | 见右 | `is_same_issue` 为真 → `BLOCKED`（`[REVIEW_STALLED_SAME_ISSUE]`）；`review_bounces` 已达 `max_review_bounces` → `BLOCKED`（`[REVIEW_BOUNCE_LIMIT]`）；否则回 `CODING`，`review_bounces += 1`、`code_retries = 0`、更新 `last_review_rejection` |
| 11 | `WAIT_FINAL_APPROVAL` + `FINAL_APPROVED` | `DONE` | |
| 12 | `WAIT_FINAL_APPROVAL` + `FINAL_REJECTED_TO_CODE` | `CODING` | 计数与两个错误锚点全部重置 |
| 13 | `WAIT_FINAL_APPROVAL` + `FINAL_REJECTED_TO_DESIGN` | `DESIGNING` | 计数与两个错误锚点全部重置 |
| 14 | `BLOCKED` + `HUMAN_RESUME` | `target_state` | 必须为 `DESIGNING` / `CODING` / `REVIEWING`；`code_retries = 0`，清空 `block_reason` / `last_code_error` / `last_review_rejection` |
| 15 | 任意非终态 + `PROTOCOL_ERROR` | `BLOCKED` | `block_reason = summary` |
| 16 | 任意非终态 + `ABORT_TASK` | `ABORTED` | |

`guards` 字段：`code_retries`、`max_code_retries`、`review_bounces`、`max_review_bounces`，以及三个可空锚点 `last_code_error`、`last_review_rejection`、`block_reason`。守卫由服务端强控，不能通过工具直接覆写。

两个阈值的边界语义一致：`max_* = N` 表示最多允许自动重试 / 打回 `N` 次。本次触发前若当前计数已 `>= N`，直接熔断进入 `BLOCKED`（熔断的那一次不计数）；否则计数 `+1` 并允许继续。`N = 0` 时第 1 次失败 / 打回即刻熔断。

- `max_code_retries = 3`：`CODE_FAILED` 放行 3 次，**第 4 次**失败熔断（`[CODE_RETRY_EXCEEDED]`），此时 `code_retries = 3`。
- `max_review_bounces = 3`：`REVIEW_REJECTED` 放行 3 次，**第 4 次**打回熔断（`[REVIEW_BOUNCE_LIMIT]`），此时 `review_bounces = 3`。

## 约定

- **轨迹**：每次成功迁移（包括原地自迁移，如 `CODE_FAILED` 后仍在 `CODING`）追加一行；创建任务不写轨迹，`seq` 从 1 开始。
- **Patch 语义**：`evidence_patch` / `metadata_patch` 做顶层合并——键覆盖，值为 `null` 表示删除该键，不做递归合并。合并后的单个字段序列化上限为 64 KiB，超过即拒绝（只应存放引用，不存放日志或大段内容）。
- **参数与事件不匹配直接拒绝**：非 `HUMAN_RESUME` 事件携带 `target_state`，或对 `CODE_FAILED` / `REVIEW_REJECTED` 以外的事件传 `is_same_issue=true`，都返回 `INVALID_ARGUMENT`。
- **错误码**：业务拒绝以工具错误（`isError: true`）返回，文本以 `[CODE]` 开头：`ILLEGAL_TRANSITION`（并附当前状态可用的事件）、`INVALID_ARGUMENT`、`TASK_NOT_FOUND`、`ACTIVE_TASK_EXISTS`（并指出占用中的任务）、`DB_BUSY`（数据库被其他进程长时间占用，可重试）、`INTERNAL`。
- **入参校验**：不满足 `inputSchema` 的请求（未知参数、类型不符、缺少必填项、取值不在 `enum` 内）在进入业务逻辑之前就被拒绝，同样以工具错误返回，但文本不带 `[CODE]` 前缀——它指出出错的字段、收到的值与全部合法取值。这类请求没有任何副作用。
- **时间戳**：ISO-8601 UTC，固定毫秒精度，如 `2026-12-07T10:00:00.001Z`。
- **并发**：迁移在 `BEGIN IMMEDIATE` 事务内完成「读快照 → 守卫计算 → 更新快照 → 追加轨迹」，写锁自事务开始即持有，不存在丢失更新。

以下两点是规范本身的语义，按规范实现，未做额外处理：

- `HUMAN_RESUME` 只重置 `code_retries`，不重置 `review_bounces`。因审查打回熔断的任务恢复后，再一次被打回就会重新熔断。
- `REVIEW_REJECTED` 回到 `CODING` 时不清空 `last_code_error`（要等到下一次 `CODE_SUBMITTED` 才清空）。

## 数据模型

单文件 SQLite，开启 WAL。两张表：

```sql
CREATE TABLE tasks (                       -- 当前任务快照
  task_id       TEXT PRIMARY KEY,
  project       TEXT NOT NULL,             -- 业务锚点层（创建后不可变）
  worktree      TEXT NOT NULL,
  worktree_path TEXT NOT NULL,
  state         TEXT NOT NULL,             -- FSM 核心层
  guards        TEXT NOT NULL,
  evidence      TEXT NOT NULL DEFAULT '{}', -- Agent 扩展层
  metadata      TEXT NOT NULL DEFAULT '{}',
  created_at    TEXT NOT NULL,
  updated_at    TEXT NOT NULL
);
CREATE UNIQUE INDEX idx_tasks_active        -- 每个 worktree 同时只有一个未完结任务
  ON tasks (project, worktree) WHERE state NOT IN ('DONE', 'ABORTED');

CREATE TABLE transitions (                  -- append-only 迁移轨迹
  id             INTEGER PRIMARY KEY AUTOINCREMENT,
  task_id        TEXT NOT NULL REFERENCES tasks (task_id),
  seq            INTEGER NOT NULL,          -- 任务内单调递增
  from_state     TEXT NOT NULL,
  event          TEXT NOT NULL,
  to_state       TEXT NOT NULL,
  actor          TEXT NOT NULL,
  summary        TEXT NOT NULL,
  evidence_delta TEXT,                      -- 本次提交的 evidence 增量；未提交为 NULL
  created_at     TEXT NOT NULL,
  UNIQUE (task_id, seq)
);
```

建表语句幂等，每次启动时执行。

## 开发

```
cmd/state-maestro/        程序入口：解析配置、打开数据库、按传输协议启动
examples/                 可运行的 MCP 客户端接入示例（HTTP、stdio）
internal/config/          启动参数与环境变量
internal/fsm/             领域核心：状态、事件、守卫规则的纯函数实现（无 IO）
internal/store/           持久层：SQLite 双表、单事务迁移、patch 合并、分页
internal/server/          接口层：5 个 MCP 工具、Streamable HTTP、Bearer 鉴权、stdio
```

依赖方向单向：`fsm ← store ← server ← cmd`。

```bash
go test ./... -race
```

测试分三层：

- `internal/fsm`：表驱动穷举全部 `(state, event)` 组合与守卫边界。
- `internal/store`：真实文件数据库上的迁移原子性、活跃任务唯一性（含库层约束）、并发迁移串行化、跨连接写等待、重开后的数据保留。
- `internal/server` 与 `cmd/state-maestro`：经 MCP 客户端（内存传输、HTTP）调用工具；进程级端到端用例会构建真实二进制，分别以 stdio 与 HTTP 模式拉起。`examples/` 下的客户端示例由 `go build ./...` 与 `go vet ./...` 保证可编译。
