# ADR-14: MCP Server 跨仓雷达与 CodeArts MR 一致性门禁架构

- **文档编号**：`14-mcp-server-and-codearts-mr-gate.md`
- **日期**：2026-12-20
- **状态**：已采纳 (`Accepted` — Wave 1~2 实施基线)
- **关联文档**：[`00-north-star-vision.md`](../01-features/00-north-star-vision.md)；[`02-docs-as-code-repo-spec.md`](../01-features/02-docs-as-code-repo-spec.md)；[`06-v2-git-first-evolution-blueprint.md`](../02-design/06-v2-git-first-evolution-blueprint.md)；[`ADR-12`](./12-git-backed-document-versioning-and-branching.md)；[`ADR-13`](./13-index-layer-and-lightweight-graph.md)

---

## 1. 背景与决策目标

在 [`ADR-13`](./13-index-layer-and-lightweight-graph.md) 建立 PostgreSQL 只读索引与轻量图谱之后，需要：
1. 以标准 **MCP（Model Context Protocol）** 向 OpenCode 等编程 Agent 与研发流程暴露极简只读跨仓查询能力；
2. 对接内网基于 GitLab v4 自研的 **CodeArts** 代码托管平台（API 兼容契约参考 `code-pipeline/services/clients/codehub/`），支撑 `archdoc-cli gate` MR 评论与后续 `Graduate to Git` 移交 PR。

---

## 2. 核心架构决策

### 2.1 只读 MCP Server（`pkg/mcp` + `cmd/archdoc-mcp`）

独立入口 `cmd/archdoc-mcp` 支持 `CGO_ENABLED=0` 静态编译，零前端/零沙箱/零写数据库权限负担，启动仅调用 `models.SetupIndexSchema(db)`，支持双传输模式：
- **stdio 模式**（`--transport stdio`）：逐行 JSON-RPC 2.0（单行上限 4MB），供 IDE / OpenCode 本地进程直连；
- **Streamable HTTP 模式**（`--transport http --addr :8101`）：提供 `POST /mcp`（JSON-RPC 2.0）与 `GET /healthz` 探活，供内网共享高可用部署。

兼容 MCP 协议版本 `2024-11-05` 与 `2025-03-26`，支持 `initialize`、`notifications/initialized`、`ping`、`tools/list`、`tools/call`，精确暴露 **3 个核心只读工具**：

| 工具名 | 输入参数（JSON Schema） | 核心职责 |
| :--- | :--- | :--- |
| `search_architecture` | `query`（必填）、`release`、`subsystem`、`layer`、`doc_kind`、`top_k`（默认 8，上限 30） | 混合检索（`pgvector` / Go 余弦 + 全文/词法 + 术语同义词扩展，RRF 融合）跨仓文档、ADR 与 `.proto` 契约切片 |
| `trace_impact` | `target_id`（必填，如 `contract://proto/...` 或 `doc://...`）、`release`、`direction`（`upstream`\|`downstream`\|`both`，默认 `both`）、`max_hops`（默认 3，上限 5） | 基于 PostgreSQL `Recursive CTE` 执行带环路防护的多跳上下游影响面追踪 |
| `read_doc` | `id`（必填，逻辑 ID）、`release`、`section_id` | 按逻辑 ID 与可选发版基线精确读取文档全文或指定章节切片 |

协议错误返回标准 JSON-RPC 错误码（`-32601` 未知方法 / `-32602` 非法参数 / `-32603` 内部错误）；工具执行业务错误返回 `result.isError = true`。

### 2.2 CodeArts（GitLab v4 自研版）客户端适配（`pkg/gitprovider`）

参考 `code-pipeline/services/clients/codehub/` 的生产实测兼容特征，设计纯 Go、零 DB/Gin 依赖的 `CodeArtsClient`：
1. **鉴权与路径规范**：自动补齐 `/api/v4` 前缀，使用 `PRIVATE-TOKEN` 头传递凭据（凭据支持 `CODEARTS_TOKEN` 环境变量，严禁出现在日志或错误字符串中）；
2. **双格式响应兼容**：同时兼容原生 GitLab JSON 与 CodeArts 包装响应 `{"status":"success","result":...}`；
3. **字段命名双兼容**：同时解析 `snake_case` 与 `camelCase`（如 `source_branch`/`sourceBranch`、`target_branch`/`targetBranch`、`web_url`/`webUrl`），兼容整数/字符串 `id`；
4. **CodeHub 业务错误码识别**：识别 `CH.00401008`（403 无写权限）、`CH.00401999`（400 参数校验失败）、`CH.00404001`（409 规则/对象已存在），暴露 `IsAuthDenied(err)`；
5. **防直推保护分支安全护栏**：`CommitFiles` 与 `CreateOrUpdateMergeRequest` 默认拒绝将 `main` / `master` 作为机器人写入/源分支（须显式使用独立分支或 `archdoc/*` 前缀），并支持幂等复用既有 `opened` MR 防刷屏；
6. **核心操作契约**：`EnsureBranch`、`CommitFiles`（`POST /projects/:id/repository/commits` 多文件原子提交）、`ListOpenMergeRequests`、`CreateOrUpdateMergeRequest`、`PostMergeRequestNote`、`ListMergeRequestChangedFiles`。

### 2.3 三步走 MR 一致性审查门禁（`archdoc-cli gate`）

按北极星「静默 → 告警 → 红线阻断」策略执行：
1. 接收变更文件列表（`--changed-files` CSV 或通过 `git diff --name-only <base> <head>` 自动获取）；
2. 扫描仓库规范文档头部 `code_paths` glob，精确反查本次 PR 触及的受影响活文档清单；
3. 对相关文档与 `AGENTS.md` 执行 `pkg/frontmatter` 确定性校验（Frontmatter 完整性、Mermaid 语法、凭据拦截）；
4. 输出结构化审查报告；若启用 `--post-mr`，通过 `CodeArtsClient.PostMergeRequestNote` 贴出评论；
5. 退出码控制：`silent`（静默观测，恒返 0）/ `warn`（输出告警，恒返 0）/ `block`（存在 `error` 级阻断项时返回非 0）。

### 2.4 目标感知渲染与 `Graduate to Git`（`pkg/publisher`）

扩展 `pkg/publisher.RenderInput` 增加 `Target`（`code_bench` | `central_git` | `business_repo`）、`GraduateToGit`、`DocRelDir` 与 `BusinessFrontmatter`：
- `code_bench`（默认）：保持现有站内 `/archdoc/docs/:id/evidence?...` 深链与平台 Frontmatter，100% 零回归；
- `business_repo`：源码证据链接转换为仓内相对路径 `#L_start-L_end`，输出 Frontmatter 1.0；
  - `GraduateToGit == false`（过渡期受管区）：写入 `<!-- DO NOT EDIT MANUALLY: managed by code-archdoc -->` 注释；
  - `GraduateToGit == true`（正式移交区）：**不写入锁定注释**，合入即移交业务仓 Git 成为 SSOT。
