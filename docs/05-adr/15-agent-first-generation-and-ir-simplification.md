# ADR-15: Agent-First 文档生成引擎重构与去重型 Code IR 瘦身架构

- **文档编号**：`15-agent-first-generation-and-ir-simplification.md`
- **日期**：2026-12-29
- **状态**：核心架构已拍板（`Core Decided` — 已选定**方案 A：按仓按需托管 `opencode serve` 池 + 100% Pure OpenCode**；待确认 `OQ-4` / `OQ-5` 默认参数后转 `Accepted` 进入实施）
- **关键前提**：**系统尚未上线生产**，不存在存量生产数据迁移与向后兼容历史包袱。本 ADR 采用 **Clean-Slate（一次性干净重构）** 视角设计终局架构，不受现有 `archdoc_*` 表结构、`DocType` Schema 或双引擎历史包袱约束。
- **关联文档**：
  - [`00-north-star-vision.md`](../01-features/00-north-star-vision.md)（北极星愿景宪章）
  - [`06-v2-git-first-evolution-blueprint.md`](../02-design/06-v2-git-first-evolution-blueprint.md)（v2 Git-first 演进蓝图）
  - [`02-extraction-and-generation-engine.md`](../02-design/02-extraction-and-generation-engine.md)（现行抽取与生成引擎设计）
  - [`02-code-ir-facets-subscription-guide.md`](../06-ops/02-code-ir-facets-subscription-guide.md)（现行 `ir_facets` 配置指南）
  - [`ADR-02`](./02-cpp-parser-and-code-ir-storage.md)（C/C++ `tree-sitter` 解析与 Code IR 压缩分片存储）
  - [`ADR-05`](./05-doctype-blueprint-dual-mode-editor.md)（DocType 蓝图双模融合编辑器）
  - [`ADR-08`](./08-dual-engine-doc-generation.md)（单文档拆单、Native 加固与 OpenCode 双引擎）
  - [`ADR-12`](./12-git-backed-document-versioning-and-branching.md)（文档 Git 化托管与 `Graduate to Git`）
  - [`ADR-13`](./13-index-layer-and-lightweight-graph.md)（索引层、轻量图谱与无状态 CI CLI）
  - [`ADR-14`](./14-mcp-server-and-codearts-mr-gate.md)（只读 MCP Server 与 CodeArts MR 门禁）

---

## 1. 背景与根本矛盾诊断

`code-archdoc` 最初的设计建立在**「直连 LLM API（Push 模式）」**假设之上：因为普通 LLM API 无法自行浏览代码库，系统不得不先在本地做重型 L1 静态代码分析，提炼出 9 大结构化 Code IR 分片，再让用户按章节订阅分片、控制 Token 预算、拼装 Prompt 投喂给模型。

随着 [`ADR-08`](./08-dual-engine-doc-generation.md) 引入 OpenCode Agent 引擎，以及 [`ADR-12`](./12-git-backed-document-versioning-and-branching.md) ~ [`ADR-14`](./14-mcp-server-and-codearts-mr-gate.md) 确立 Git-first / MCP / `CGO_ENABLED=0` CLI 的北极星路线，原有的重型静态分析与 Push 架构暴露出 **4 项根本矛盾**：

### 1.1 静态分析过度工程化与 CGO 构建拖累

基于当前代码库实测规模：

| 模块 | 当前规模（含测试） | 主要职责与历史成因 |
| :--- | :---: | :--- |
| `pkg/codeir/`（含 `treesitter/`） | **8,371 行**（非测试 ~7,154 行） | CGO `tree-sitter` C/C++/Java/Python 解析、并发原语/路由/数据模型启发式提取、9 大分片 Schema、[`slice.go`](../../pkg/codeir/slice.go)（997 行）、`FacetStore` 磁盘缓存 |
| `pkg/llm/` | **6,089 行**（非测试 ~4,387 行） | Push 模式分片序列化、三级 JSON 裁剪、预算估算、4~6 轮自研 `tool_loop.go` + 1,130 行 `source_tools.go`、流式 HTTP 客户端 |
| [`services/generation_service.go`](../../services/generation_service.go) | **3,568 行** | 槽位并发编排、预算熔断、Glossary 自动生成、单槽位独立重试、双引擎分流 |
| `pkg/opencode/` + `services/opencode_execution.go` | **3,765 行** | Agent 进程隔离、配置桥接、`--session` 续跑与多槽位 JSON 解析 |

- `runtime_primitives`（锁、调度、IPC）、各框架 `http_routes`、`data_models` 等启发式 AST 规则投入产出比持续走低：每新增一门语言或框架都要维护数百行提取代码，但理解深度仍远不如 Coding Agent 现场 `grep` + `read` 真实源码。
- [`ADR-13`](./13-index-layer-and-lightweight-graph.md) 与 [`ADR-14`](./14-mcp-server-and-codearts-mr-gate.md) 已经实现 `cmd/archdoc-cli` 与 `cmd/archdoc-mcp` 的 **`CGO_ENABLED=0` 纯 Go 静态编译**，`pkg/codeir/treesitter/` 成为全仓唯一的 CGO 拖累。

### 1.2 底层实现泄漏到用户心智模型

当前 DocType 模板编辑器将大量纯引擎内部参数暴露在一级界面：
- 用户必须理解 9 个内部 Code IR 分片（`tree` / `build` / `deps` / `config_keys` / `idl_contracts` / `http_routes` / `data_models` / `symbols` / `runtime_primitives`）及其「轻量 / 中等 / 较重」标注；
- 还需兼顾 `repo_ir_facets`（整仓裁剪白名单）、`token_budget`、`enable_source_tools`、`max_tool_rounds`、`min_chars` 等调参项，甚至专门编写了 180 行的 [Code IR 分片订阅指南](../06-ops/02-code-ir-facets-subscription-guide.md) 才能配好一份模板。
- **最具讽刺性的现状**：在 OpenCode 引擎中（[`pkg/opencode/prompt.go`](../../pkg/opencode/prompt.go)），`slot.IRFacets` **早已不再序列化投喂分片数据**，仅仅退化为一句文本提示 `- 关注事实域: tree, deps`。用户在 UI 上反复权衡勾选的分片，对 Agent 引擎已失去实质控制力。

### 1.3 Verifier 与重型 AST 耦合导致的“反向误杀”

[`pkg/verifier/aligner.go`](../../pkg/verifier/aligner.go) 当前依赖 `CodeIRBundle` 构建符号倒排索引来校验文档引用的真伪。当 Agent 直接阅读源码并正确引用了某个 C++ 宏展开、模板特化、Go/Rust/TS 符号，而 `tree-sitter` 提取器恰好漏提或不支持该语言时，**重型 IR 反而会把 Agent 的正确结论误杀为“未验证引用”**。

### 1.4 双引擎平行演进的长期维护税

[`ADR-08`](./08-dual-engine-doc-generation.md) 将 Native 与 OpenCode 定位为平级双引擎。此后每项新能力（Monorepo 跨模块引用、架构参考文档注入、长期审阅指导、槽位重试）都必须同时实现并验证 Native + OpenCode 两条管线，认知与测试成本成倍增加。

---

## 2. 顶层架构范式跃迁（Before vs After）

本 ADR 提议完成一次彻底的范式反转：

> **核心原则**：**把「读懂代码并撰写文档」彻底交给专业 Coding Agent；把 Go 工程精力收口到「轻量仓库地图 + Agent 运行护栏 + 物理真实层确定性校验 + 文档生命周期治理」。**

| 维度 | 现行架构（Push / 双引擎） | 目标架构（Agent-First Clean-Slate） |
| :--- | :--- | :--- |
| **文档生成主引擎** | Native Push 直连 API 与 OpenCode 平级并存 | **100% Pure OpenCode**：按仓托管 `opencode serve` 池（`pkg/agent/` 防腐层），废除 Native Push 整篇生成管线 |
| **代码分析层** | 9 大 Code IR 分片 + CGO `tree-sitter` + `FacetStore` 磁盘压缩缓存 | **纯 Go 轻量 `pkg/repomap/`**（目录树、入口探测、Monorepo 模块、纯 Go `.proto` AST） |
| **模板心智模型** | `ir_facets` / `repo_ir_facets` / `token_budget` / `enable_source_tools` / `max_tool_rounds` | **纯业务意图与验收清单**：`title`、`ownership`、`required`、`instruction`、`acceptance_criteria`、可选 `focus_globs` |
| **Verifier 依据** | 依赖 `CodeIRBundle` 倒排索引（受限于 AST 覆盖率） | **下沉至物理真实层**：沙箱文件存在性 + 行号范围 + 字面量符号匹配 + 归一化 `snippet_hash`（任意语言通吃） |
| **Code Drift 判定** | `git diff` + CGO `tree-sitter` 单文件重解析 | **`git diff -U0` hunk 区间 + 物理锚点窗口与 `snippet_hash`**（零 AST 依赖） |
| **共享术语表** | 每次 Snapshot 调 LLM 生成并缓存 `glossary_json` | 取消独立生成缓存，复用上位 `RefDocs`、[`ADR-13`](./13-index-layer-and-lightweight-graph.md) `archdoc_glossary_terms` 与仓内 `AGENTS.md`/`README.md` |
| **实时 Chat 交互** | 直连流式 LLM + 分片注入 + 自研 `tool_loop` | **统一收归同仓 `opencode serve` 池**：复用生成阶段 `agent_session_id`（黄金窗口内 0 冷启动 + 完整代码记忆 + SSE 实时流） |
| **编译交付形态** | `archdoc-server` 依赖 CGO（`tree-sitter`） | **全仓 3 入口 100% `CGO_ENABLED=0` 纯 Go 静态编译** |

```mermaid
flowchart TB
    subgraph Input["输入与规范层 (面向人类意图)"]
        DocType["DocType 蓝图 v2<br/>(title / instruction / acceptance_criteria / focus_globs)"]
        RefDocs["上位参考文档 / 术语库<br/>(RefDocs & archdoc_glossary_terms)"]
        ReviewNotes["历史 hybrid 章节与审阅指导"]
    end

    subgraph Prep["纯 Go 轻量准备层 (pkg/repomap, CGO_ENABLED=0)"]
        RepoMap["RepoMap 仓库地图<br/>(目录树 / LOC / 语言占比 / 入口探测 / 模块边界 / .proto 契约)"]
    end

    subgraph Pool["按仓按需托管 OpenCode Serve 池 (pkg/agent 防腐层)"]
        PoolMgr["OpenCodePoolRunner<br/>(max_active_workers=4 / idle_ttl=30m / LRU 回收 / Basic Auth)"]
        WorkerA["Worker A (cwd = repo_A 只读 worktree)<br/>127.0.0.1:ephemeral_port"]
        WorkerB["Worker B (cwd = repo_B 只读 worktree)<br/>127.0.0.1:ephemeral_port"]
        PoolMgr --> WorkerA
        PoolMgr --> WorkerB
    end

    subgraph ChatUI["Canvas Studio 实时 Chat 精修"]
        Studio["复用同仓存活 Worker 与 agent_session_id<br/>(0 冷启动 / 完整代码记忆 / SSE 实时流)"]
    end

    subgraph Sandbox["OS 级物理隔离只读沙箱"]
        RepoFS["独立只读 git worktree<br/>(read / grep / glob / list; external_directory 硬拦截)"]
    end

    subgraph Gate["物理真实层确定性治理 (零 AST 依赖)"]
        Verifier["四重 Verifier 门禁<br/>(物理文件与字面量 / 槽位完备 / Mermaid / 凭据硬阻断)"]
        Drift["无 AST Code Drift / Spec Drift<br/>(git diff -U0 hunk + snippet_hash)"]
    end

    DocType --> PoolMgr
    RefDocs --> PoolMgr
    ReviewNotes --> PoolMgr
    RepoMap --> PoolMgr
    Studio -->|"POST /api/session/{id}/prompt + GET /api/event SSE"| PoolMgr
    WorkerA -->|"自主探索 (物理隔离)"| RepoFS
    WorkerA -->|"结构化槽位输出"| Verifier
    Verifier -->|"写入物理锚点 / snippet_hash / agent_session_id"| Store["PG 临时审校态 / Graduate to Git MR"]
    Store --> Drift
```

---

## 3. 候选演进方案对比

| 候选方案 | 核心做法 | 优势 | 局限与风险 | 结论 |
| :--- | :--- | :--- | :--- | :---: |
| **方案 A：彻底 Agent-First Clean-Slate 重构** | 废除重型 CGO IR 分片与 Native Push 整篇生成；收口为 `pkg/repomap/` + `pkg/agent/` SPI + 物理真实层 Verifier + 无 AST Drift + 极简 DocType v2 | 一次卸下约 1 万+ 行高维护成本代码；彻底消除 `ir_facets` 认知负担、AST 误杀与 CGO 拖累；与 Git-first / MCP 北极星完全同构；未上线零迁移成本 | 需要一次性重构 `generation_service`、Verifier Gate 1、Drift 阶段 2 与 `DocTypeEditorDrawer` | **推荐（供本次研讨拍板）** |
| **方案 B：仅 UI 隐藏 `ir_facets` + AI 自动推导补丁** | 保留 9 大 Code IR 分片、CGO `tree-sitter` 与双引擎架构，仅在前端折叠技术参数并后台自动补齐 `ir_facets` | 短期改动面较小 | 底层仍背负 1 万+ 行重型解析与 CGO 包袱；双引擎维护税不减；Verifier AST 漏提误杀根因未解 | 不推荐 |
| **方案 C：放弃外部 Agent，在 Go 内自研完整 Coding Agent** | 移除 OpenCode，继续扩写 `pkg/llm/tool_loop.go` 支持上下文压缩、多轮探索与会话续跑 | 无外部 CLI 进程依赖，单一二进制自包含 | 重复造轮子（上下文压缩、提示工程、工具生态持续演进）；效果与迭代速度难以匹敌专业 Coding Agent | 不推荐 |

---

## 4. 六大核心架构决策提案（`D-1` ~ `D-6`）

### D-1：废除 9 大 Code IR 分片与 CGO `tree-sitter`，收敛为纯 Go `pkg/repomap/`

#### 明确移除清单
- `pkg/codeir/treesitter/` 整个目录（`c_extractor.go`、`cpp_extractor.go`、`java_extractor.go`、`python_extractor.go`、`primitives.go`、`fingerprint.go` 及全部 CGO 依赖）；
- `pkg/codeir/slice.go`（997 行）、`extractor_build.go`、`extractor_build_jvm_py.go`、`extractor_config.go`、`aggregator.go`、`store.go`（`FacetStore` 压缩落盘与 LRU 回收逻辑）；
- 9 大分片规范 Schema（`tree`/`build`/`deps`/`config_keys`/`idl_contracts`/`http_routes`/`data_models`/`symbols`/`runtime_primitives`）。

#### 提纯保留清单（新建 `pkg/repomap/`，预估 800~1,200 行纯 Go，`CGO_ENABLED=0`）
1. **目录与入口地图（`Tree`）**：基于 `pkg/sandbox` 遍历有效文件树，输出目录层级汇总、LOC、语言分布占比、已跳过的噪音统计，以及关键入口与规范文件清单（`README.md`、`AGENTS.md`、`Makefile`、`CMakeLists.txt`、`go.mod`、`pom.xml`、`package.json`、`pyproject.toml`、`*.proto` 等）；
2. **一层 Monorepo 模块发现（`Modules`）**：保留现有纯路径与构建标记探测规则（零 AST 依赖），支撑模块级生成、批量拆单与整仓上卷；
3. **纯 Go `.proto` 契约解析（`ProtoContracts`）**：保留现有 `extractor_proto.go`（418 行纯 Go AST，100% 精确率、零 CGO），直接复用服务于 [`ADR-13`](./13-index-layer-and-lightweight-graph.md) 的跨仓契约图谱抽取与 `RepoMap` 契约摘要。

#### 关键工程红利
- 全仓 `archdoc-server`、`archdoc-cli`、`archdoc-mcp` 三个二进制实现 **100% `CGO_ENABLED=0` 纯 Go 静态编译**，彻底简化交叉编译、CI 构建与容器镜像；
- 代码仓预备扫描耗时从「大仓解析数十秒」降至「目录遍历毫秒级」；
- 消除 `ir_cache/` 磁盘缓存目录、LRU 清理任务与版本指纹失效重建逻辑。

---

### D-2：按仓按需托管 `opencode serve` 池架构（已拍板方案 A）

基于 2026-12-29 本机 `opencode v2.4.1 serve` 实测（详见附录 A），确立**「100% Pure OpenCode + 按仓按需托管 `opencode serve` 池 + 空闲 TTL 自动回收」**为统一执行底座，同时保留轻量 `pkg/agent/` `AgentRunner` 防腐接口层以隔离 OpenCode 协议版本演进。

#### D-2.1 选型依据（基于 `opencode v2.4.1` 实测对比）

| 运行形态 | 核心优势 | 实测短板与风险 | 结论 |
| :--- | :--- | :--- | :---: |
| **方案 A：按仓按需托管 `opencode serve` 池** | 完美绕开 v2.4.1 `POST /api/session` 绑定 `cwd` 限制；**OS 级跨仓物理隔离**（`external_directory: deny` 彻底阻断越界读取）；生成后 `idle_ttl` 内 Chat 精修 **0 冷启动 + 完整代码记忆**；空闲回收可控内存 | 存在多进程内存开销，需 `max_active_workers` 与 LRU 回收治理（单进程空载 ~279MB、3 会话后 ~467MB） | **已采纳** |
| **方案 B：全局单实例 `opencode serve`（`cwd = data/repos`）** | 全局仅 1 个进程，内存占用最低 | 实测 `POST /api/session` 忽略 `X-OpenCode-Directory` 绑定启动 `cwd`，同根多仓导致 `external_directory: deny` **无法阻断跨仓读取**；长期单进程内存持续上涨 | 放弃 |
| **方案 C：每次请求拉起 `opencode run` CLI 子进程** | 每次完全独立进程隔离，无需池管理 | 每次 Chat 精修均承受冷启动开销；黑盒执行难以提供低延迟实时打字机流与交互式步骤进度 | 放弃 |

#### D-2.2 Worker 池生命周期、隔离与容量治理

1. **Worker 归属键与只读 `git worktree`**：
   - 每个 Worker 按 `(repo_id, subdirectory, ref_name, commit_sha)` 唯一标识，启动 `cwd` 严格指向独立的只读 `git worktree`（彻底隔离 `gitsync` 分支切换与并发写入抖动）。
2. **池容量与内存护栏**：
   - `max_active_workers`（推荐默认 **`4`**，按 ~350–500 MB/进程将总常驻内存封顶在 ~2 GB 内），超出容量时优先通过 LRU 策略回收最久空闲 Worker；
   - `idle_ttl`（推荐默认 **`30m`**）：当 Worker 无活跃生成任务且无活跃 Chat 会话且空闲超期后，发送 `SIGTERM` 优雅退出（超时 `5s` 则 `SIGKILL` 进程组）。
3. **安全红线**：
   - 强制监听 `127.0.0.1:<ephemeral_port>`，每个 Worker 注入独立随机 `OPENCODE_SERVER_PASSWORD`（HTTP Basic Auth，未认证实测返回 `401`）；
   - **严禁将 `opencode serve` 端口暴露给前端或外部网络**（实测 `/api/config` 会直接明文返回配置中的 `apiKey`），所有请求必须经 `code-archdoc-server` 后端代理并严格校验平台 RBAC。
4. **配置热更新**：
   - 当管理员在 `AdminLLMConfigPage` 新增/修改模型或轮换 API Key 时，池管理器将既有空闲 Worker 标记为 `stale` 并立即回收；运行中 Worker 在当前任务结束后滚动替换，新拉起 Worker 自动写入最新 `0600` 权限隔离 `opencode.json`。

#### D-2.3 `opencode v2.4.1` 实测 HTTP/SSE 协议契约与防腐层 (`pkg/agent/`)

保留极简 `pkg/agent/` `AgentRunner` 接口（首期唯一实现 `OpenCodePoolRunner`），将协议细节严格隔离于 `pkg/agent/opencode/` 内：

```go
// AgentRunner 隔离 OpenCode 版本协议差异，统一承载文档生成、续跑与实时 Chat 精修。
type AgentRunner interface {
    Name() string
    HealthCheck(ctx context.Context) HealthStatus
    RunDocument(ctx context.Context, req DocGenRequest, onEvent EventHandler) (*DocGenResult, error)
    ContinueSession(ctx context.Context, req ContinueRequest, onEvent EventHandler) (*DocGenResult, error)
    SendChatTurn(ctx context.Context, req ChatTurnRequest, onEvent EventHandler) (*ChatTurnResult, error)
    Interrupt(ctx context.Context, workerKey WorkerKey, sessionID string) error
}
```

- **实测确认的 v2.4.1 API 端点（全部位于 `/api/...` 前缀下，非根路径）**：
  - 探活与元信息：`GET /api/info`、`GET /api/agent`、`GET /api/event`（SSE 事件流）；
  - 会话管理：`POST /api/session`、`GET /api/session/{id}/message`、`PATCH /api/session/{id}`、`DELETE /api/session/{id}`；
  - 交互与控制：`POST /api/session/{id}/prompt`（入参 `{"text": "..."}`）、`POST /api/session/{id}/model`（**独立模型切换端点**，入参含 `"model"` 键；实测 `/prompt` 内传 `model` 会被忽略）、`POST /api/session/{id}/interrupt`（实测立即返回 `{"interrupted": true}` 并当场断开上游 LLM HTTP 流）。
- **只读沙箱配置**：`default_agent: "archdoc-readonly-docgen"`，权限策略按 v2 后匹配优先原则配置——首条 `*:deny`，仅放行 `read` / `grep` / `glob` / `list`，显式 `deny` `edit`、`shell`、`webfetch`、`websearch`、`subagent`、`skill`、`browser`、`question`、`external_directory` 以及 `*.env` / `*.env.*` 敏感文件（注：v2 `read` 工具参数名为 `path`）。
- **细粒度事件观测**：订阅 `/api/event` 推送的关键生命周期事件（`session.step.started`、`session.step.first-token`、`session.tool.called`、`session.text.delta`、`session.usage.updated`、`session.execution.succeeded` / `failed` / `interrupted`），实时桥接至前端任务中心进度面板与 Canvas Studio Chat 打字机输出。
- **Agent 标准输入包**（无重型 JSON 分片倾倒）：`RepoMap` 首屏轻量地图、`DocType v2` 写作指令与 `acceptance_criteria`、历史 `hybrid` 内容与长期审阅指导、上位 `RefDocs` / `ModuleDigests` / 术语词表，以及可选本平台只读 MCP 跨仓雷达连接（对齐 [`ADR-14`](./14-mcp-server-and-codearts-mr-gate.md)）。
- **继续保留 [`ADR-08`](./08-dual-engine-doc-generation.md) 核心不变量**：`1 GenTask = 1 Scope × 1 DocType` 单文档任务粒度、单文档单只读会话、`locked` 槽位豁免与字节级保护。

#### D-2.4 “文档生成 → Canvas Studio Chat 精修”同 Session 无缝接力与保鲜策略

文档生成完成后，将 `agent_session_id`、`base_commit_sha` 与 `worker_key` 关联落库；在 `idle_ttl` 黄金窗口内进入 Canvas Studio 发起 Chat 精修，直接续用原 Session（实测 Turn 2 ack 仅 `18~33ms`，完整保留前序工具输出与代码理解记忆，直接命中上游 Prompt Cache）。

为防止记忆过期失真，强制执行 **3 条保鲜铁律**：
1. **手工直编感知**：若用户在 Web 工作台手工修改过文档正文，下一轮 Chat 精修首段自动注入最新章节正文 / Diff，显式要求模型以最新人工内容为基线；
2. **基线变更与回收无感重建**：若仓库切换了分支/Commit，或原 Worker 已过 `idle_ttl` 被回收，系统自动拉起新 Worker 并创建新 Session，注入当前文档正文与 `RepoMap` 无感续接；
3. **长会话滚动换新**：当单 Session 轮次或上下文 Token 逼近阈值时，自动滚动新建干净 Session 并携带精简文档现状，防止上下文膨胀退化。

---

### D-3：DocType 蓝图 Schema v2 彻底“去 IR 化”

模板配置回归**「面向人类架构师表达写作意图与验收标准」**，将引擎内部概念彻底清出用户心智模型。

#### 字段对比（`SlotSpec` v1 → v2）

| v1 字段 | v2 处置 | 说明 |
| :--- | :---: | :--- |
| `ir_facets` | **删除** | Agent 自主探索源码，不再订阅内部静态分片 |
| `repo_ir_facets` | **删除** | 整仓汇总裁剪由 `RepoMap` + `ModuleDigests` 自动约束 |
| `token_budget` | **删除** | 不再做静态分片字节截断，改由任务级护栏控制（见第 5 节） |
| `enable_source_tools` | **删除** | Agent 天然具备只读源码探索能力，无需逐槽位开关 |
| `max_tool_rounds` | **删除** | 改由任务/Runner 级 `max_steps` 统一治理 |
| `context_inputs` | **删除** | 存在 `ModuleDigests` / `RefDocs` 时由编排层自动挂载 |
| `slot_id` / `title` / `ownership` / `required` | **保留** | 核心章节标识、标题、所有权（`auto`/`hybrid`/`locked`）与必填约束 |
| `instruction_hint` | **升级为 `instruction`** | 章节核心写作规范（多行 Markdown） |
| — | **新增 `acceptance_criteria`** | 章节验收清单（Rubric），明确必含图表、必覆盖边界条件与证据要求 |
| — | **新增 `focus_globs`（可选折叠）** | 面向人的目录/文件关注引导（如 `["proto/**", "cmd/**"]`），帮助 Agent 缩小首轮探查范围 |
| `min_chars` | **保留（高级折叠）** | 防止生成空洞占位内容的下限门禁 |

#### Blueprint DSL v2 示例

````markdown
## 1. 对外暴露面与鉴权入口

```slot attack_surface
ownership: auto
required: true
focus_globs: ["handlers/**", "proto/**", "pkg/security/**"]
instruction: |
  梳理全部外部 HTTP/RPC 入口、鉴权中间件链路及默认安全配置。
  每条关键接口必须附带真实文件路径与函数名。
acceptance_criteria:
  - 包含一张描述请求进入网关至业务 Handler 的 Mermaid sequenceDiagram
  - 区分免密路由与受保护路由，标明 RBAC 角色校验点
  - 列出所有未设限或易误配的安全开关
```
````

- **前端 `DocTypeEditorDrawer` 极简化**：单槽位编辑卡片一级区域仅保留 **标题、所有权、是否必填、写作指令、验收清单**；`focus_globs`、`slot_id` 与 `min_chars` 收纳进折叠高级区；
- 同步**退役** [`02-code-ir-facets-subscription-guide.md`](../06-ops/02-code-ir-facets-subscription-guide.md)，不再要求模板作者学习内部 IR 字典。

---

### D-4：Verifier 下沉至“物理真实层（Filesystem-backed）”，零语言适配成本

保留现有四重确定性 Verifier 框架，重点将 **Gate 1（证据对齐与符号/路径门禁）** 从 `CodeIRBundle` 解耦，改为基于只读沙箱文件系统的 `SandboxReader`：

1. **路径真实性校验**：通过 `sandbox.SafeJoin` + `EvalSymlinks` 校验 `cited_anchors[].file_path` 在目标作用域（`module` 或 `repo`）内真实存在，阻断幻觉路径与目录穿越；
2. **行号与字面量符号校验**：
   - 若提供 `line_start..line_end`，校验行号区间不越界；
   - 若提供 `fq_symbol`（按 `::` / `.` 截取末级标识符），优先在锚点行窗口（`±15` 行）内做词边界字面量匹配；未命中时回退整文件检索，定位真实行号并修正；
   - 若文件存在但字面量未命中，标记为 `unverified_symbol`（可按 `verify_policy` 配置 warning/error）；
3. **自动计算稳定内容指纹（`snippet_hash`）**：提取锚点所在行窗口（去除首尾空白与纯空行）的 SHA-256 哈希写入 `SectionEvidence`，供无 AST Code Drift 精确比对；
4. **其余三重门禁 100% 保留**：
   - **Gate 2**：必填槽位与 `min_chars` 完备度检查；
   - **Gate 3**：Mermaid 语法白名单与节点/边复杂度上限校验；
   - **Gate 4**：明文凭据与高熵密钥硬阻断（`block_on_secret_leak`）；
   - 同时保留 `ref_doc`（参考文档引用）与 `module_doc`（子模块汇总引用）的独立对齐通道。

**收益**：Verifier 天然覆盖 C/C++/Go/Java/Python/Rust/TypeScript/YAML/Shell 等**任意语言与配置文件**，彻底消除“AST 漏提导致误杀 Agent 正确结论”。

---

### D-5：Code Drift 与 Spec Drift 同步无 AST 化

1. **Code Drift（[`pkg/drift/code_drift.go`](../../pkg/drift/code_drift.go)）**：
   - **阶段 1（零开销初筛）**：保持 `git diff --name-status` 快速比对 `PublishedCommitSHA` 与 `RemoteHeadSHA`，跳过未触及任何证据锚点的变更文件；
   - **阶段 2（去 AST 精准定位）**：移除 `SingleFileSymbolExtractor`（原 `tree-sitter` 单文件解析），改为：
     - 文件删除/重命名 → `file_removed_or_renamed`；
     - 基于 `git diff -U0` 提取该文件变更 hunk 行号区间，仅当变更行落入锚点窗口，或通过 `snippet_hash` + 符号字面量在目标提交中重新核验发现内容变化/消失时，才判定为 `anchor_modified` / `anchor_deleted`；
     - **纯行号平移**（例如文件顶部增删注释或无关函数，导致行号移动但 `snippet_hash` 一致）仍精确判定为**零漂移**。
2. **Spec Drift（[`pkg/drift/spec_drift.go`](../../pkg/drift/spec_drift.go)）**：
   - 移除 `ir_facets`、`enable_source_tools`、`max_tool_rounds` 变更检测；
   - 精简为监控真正影响文档语义的字段：槽位增删、`ownership`、`required`、`instruction`、`acceptance_criteria`、`focus_globs`。

---

### D-6：数据模型 Clean-Slate 瘦身与代码删减估算

由于系统尚未上线，可一次性完成 Schema 瘦身（对比 [`models/db.go`](../../models/db.go) 现行 24 张自有表 + [`ADR-13`](./13-index-layer-and-lightweight-graph.md) 7 张只读索引表）：

| 处置类别 | 表名 | 变更要点 |
| :--- | :--- | :--- |
| **直接删除（1 张）** | `archdoc_code_ir_facets` | 彻底废弃分片索引、`ir_cache/` 磁盘压缩文件及 LRU 淘汰逻辑 |
| **结构精简（5 张）** | `archdoc_repo_snapshots` | 瘦身为轻量 `RepoMap` 快照：移除 `ir_schema_version`、`glossary_path`、`glossary_model`，保留范围/分支/SHA/文件数/LOC/`stats_json`（可存精简 `repomap_json`） |
| | `archdoc_doc_types` | 移除 `ir_facets_json` 列 |
| | `archdoc_gen_tasks` | `engine` 泛化为 `agent_runner`（默认 `opencode`），移除 `estimated_tokens` / `budget_advice_json`（静态分片预估字段），增补 `agent_session_id` 与 `steps_used` 运行态指标 |
| | `archdoc_section_evidences` | `evidences_json` 锚点结构改为物理路径 + 行窗口（`line_start`/`line_end`）+ `fq_symbol` + `snippet_hash` |
| | `archdoc_chat_sessions` | 增补 `agent_session_id` 与 `base_commit_sha`，支撑“文档生成 → Canvas Studio Chat 精修”同 Session 无缝接力与保鲜判定 |
| **保持不变（18 张业务表 + 7 张索引表）** | `archdoc_doc_type_revisions`、`archdoc_repo_modules`、`archdoc_repo_module_policies`、`archdoc_gen_slot_tasks`、`archdoc_documents`、`archdoc_document_revisions`、`archdoc_review_comments`、`archdoc_chat_messages`、`archdoc_chat_proposal_items`、`archdoc_repo_remote_heads`、`archdoc_document_drifts`、`archdoc_llm_configs`、`archdoc_llm_usage_logs`、`archdoc_quality_metrics`、`archdoc_reference_docs*`、`archdoc_scope_doc_repo_bindings`、`archdoc_repo_git_auths` 及 ADR-13 全部 7 张 `archdoc_index_*` / `archdoc_graph_*` / `archdoc_release_*` / `archdoc_glossary_terms` | 领域文档、审校批注、参考文档、Git 凭据、模型配置、度量审计与北极星索引层均完全复用 |

#### 预计代码瘦身幅度

| 拟删除 / 大幅精简模块 | 预计削减行数 |
| :--- | :---: |
| `pkg/codeir/`（剔除 `treesitter/`、`slice.go`、构建/配置提取器、`store.go` 等，仅保留精简版 `pkg/repomap/` + `extractor_proto.go`） | **~6,500–7,200 行** |
| `pkg/llm/`（因生成与 Chat 精修全部收归 `OpenCodePoolRunner`，可退役 `budget.go`、`prompt.go`、`glossary.go`、`source_tools.go`、`tool_loop.go`、`chat_refine.go`、`review_plan.go`、`stream_splitter.go` 及对应测试） | **~4,500–5,500 行** |
| `services/generation_service.go`（移除 Native Push 槽位并发/Glossary/重试旁路，仅保留统一 `OpenCodePoolRunner` 编排） | **~1,200–1,800 行** |
| **合计可净删减高维护成本代码** | **约 12,000–14,500 行** |

---

## 5. 成本、耗时与安全护栏（替代静态预算预检）

取消 `ir_facets` 与 `budget.go` 的静态预估后，系统转向更贴近 Agent 真实行为的 **四层确定性护栏**：

1. **首屏地图收敛探查轮次**：通过 `RepoMap` 注入目录层级、关键入口与可选 `focus_globs`，避免 Agent 在未知大仓中消耗大量盲目 `list` / `glob` 轮次；
2. **运行时步骤与时间硬熔断**：支持为 `AgentRunner` 配置单文档 `max_steps`（工具调用上限）、Wall-Clock 总超时与 Idle 无输出看门狗；超限时保留已产出槽位并触发受控收尾或 `--session` 续跑；
3. **Token 与费用实时会计**：从 Agent JSONL / 事件流归一化解析输入、输出、缓存命中 Token，实时写入 `archdoc_llm_usage_logs`，支持按单任务阈值告警或硬熔断，并继续支撑质量看板的成本度量；
4. **纵深只读安全边界**：只读工作树 + 禁写/禁 Shell 沙箱配置 + 源码内容不可信数据声明 + 临时 `0600` 凭据隔离 + 独立于 Agent 的 Verifier Gate 4 明文凭据/高熵硬阻断。

---

## 6. 开放议题决议追踪（Decision Log）

| 编号 | 决策议题 | 状态 | 决议 / 待定默认建议 |
| :---: | :--- | :---: | :--- |
| **OQ-1** | **引擎彻底度：是否 100% 砍掉 Native Push 整篇生成？** | **已拍板（Decided）** | **100% 砍掉** Native Push 整篇生成与自研 Tool Loop，全系统收归 **Pure OpenCode**（防腐层保留 `pkg/agent/` `AgentRunner` 接口） |
| **OQ-2** | **Canvas Studio Chat 局部精修走哪条路径？** | **已拍板（Decided）** | **统一走同仓 `opencode serve` 池**，复用生成阶段 `agent_session_id`（黄金窗口内 0 冷启动、完整代码记忆、SSE 实时流）；配合 `D-2.4` 三条保鲜铁律 |
| **OQ-3** | **Agent 运行形态选型** | **已拍板（Decided）** | 选定 **方案 A：按仓按需托管 `opencode serve` 池 + 空闲 TTL 自动回收**（基于本机 `opencode v2.4.1` 实测数据，详见附录 A） |
| **OQ-4** | **大仓与 Worker 池护栏默认值** | **待确认** | 推荐初始值：`max_active_workers=4`（~2GB 内存封顶）、`idle_ttl=30m`、`max_steps=40`、单文档超时 `10m`、`idle_stream_timeout=90s`；超大仓（>10万 LOC）提示按 Monorepo 模块拆单 |
| **OQ-5** | **与 Git-first（`ADR-12/13/14`）的合拢粒度** | **待确认** | 倾向借本次 Clean-Slate 重构直接对齐 Frontmatter 1.0，并将“提 MR 移交 Git（`Graduate to Git`）”作为一等导出出口 |

---

## 7. 若全部议题冻结后的实施路线图预览

待 `OQ-4` / `OQ-5` 确认并将本 ADR 转为 `Accepted` 后，按 3 个独立可验证波次推进：

- **Wave A — 核心底座与规范冻结**：
  - 冻结 `DocType` Schema v2 与 Blueprint DSL v2，同步更新内置 5 大模板；
  - 新建纯 Go `pkg/repomap/`（含 `Tree` / `Modules` / 纯 Go `.proto` AST）；
  - 重构 `pkg/verifier/` Gate 1 为物理真实层 `SandboxReader` + `snippet_hash`；
  - 重构 `pkg/drift/` 为 `git diff -U0` hunk + `snippet_hash` 无 AST 判定。
- **Wave B — OpenCode Serve 池与数据模型 Clean-Slate 收敛**：
  - 实现 `pkg/agent/` 防腐层与 `OpenCodePoolRunner`（按仓 `worktree` 绑定、`max_active_workers` / `idle_ttl` LRU 回收、Basic Auth、`/api/event` SSE 桥接、`/api/session/{id}/model` 切换与 `/interrupt` 取消）；
  - 改造文档生成与 Canvas Studio Chat 精修统一走 `OpenCodePoolRunner` 与同 Session 保鲜接力；
  - 瘦身 `services/generation_service.go`、`models/`（移除 `archdoc_code_ir_facets` 表、CGO `treesitter/`、`pkg/codeir/slice.go` 及废弃的 `pkg/llm/` 模块）；
  - 验证全仓 3 入口实现 **`CGO_ENABLED=0 make build`** 纯 Go 静态构建。
- **Wave C — 极简前端与端到端回归**：
  - 重构 `DocTypeEditorDrawer` / `BlueprintVisualEditor` / `BlueprintSourceEditor`（移除 `ir_facets` / `token_budget` / 工具开关，新增 `acceptance_criteria` 与折叠 `focus_globs`）；
  - 更新 `GenerateTaskModal`、`TaskCenterPage`、`Canvas Studio Chat`（接入实时步骤与 SSE 流）与 `AdminLLMConfigPage`；
  - 退役 `02-code-ir-facets-subscription-guide.md`，完成全量 `make test` / `make lint` / `make lint-arch` 与代表仓库实测验收。

---

## 附录 A：`opencode v2.4.1 serve` 本机实测基线归档（2026-12-29）

为支撑 `D-2` 方案 A 拍板，在本机使用已安装的 `opencode v2.4.1` 配合**本地 Mock OpenAI 兼容 SSE 端点**与隔离沙箱目录完成了端到端实测（注：本机宿主智谱 Key 返回 HTTP `401`，故真实上游延迟与 Prompt Cache 命中率待接入有效内网模型后复测；协议、权限、并发、会话与中断行为均已对真实二进制验证）：

| 验证维度 | 实测结果 | 对架构设计的直接约束 |
| :--- | :--- | :--- |
| **冷启动与内存** | 冷启动 **`0.95s ~ 1.4s`**；空载 RSS **`279 MB`**；执行 3 会话 / 9 轮请求后升至 **`467 MB`** | 必须设置 `max_active_workers`（默认 `4`）与 `idle_ttl`（默认 `30m`）自动回收 |
| **API 前缀与鉴权** | 全部 API 位于 **`/api/...`**（根路径仅返 SPA HTML）；未带 `OPENCODE_SERVER_PASSWORD` Basic Auth 返回 **`401`** | 不可沿用旧版 v1 文档的根路径与 `/prompt_async` / `/abort` / `?directory=` |
| **多目录 `cwd` 绑定** | `GET /api/agent` 识别 `X-OpenCode-Directory`，但 **`POST /api/session` 始终将 Session 绑定至服务端启动 `cwd`**；相对 `cwd` 的 `repo_alpha/alpha_service.go` 可正常读取 | 直接促成选择**方案 A（按仓独立 `cwd` 启动 Worker）**，避免多仓共用根目录破坏隔离 |
| **只读与越界安全** | 配置 `default_agent: "archdoc-readonly-docgen"` 后工具列表收窄为 `["glob", "grep", "read", "skill"]`（`edit`/`shell` 不暴露）；读取 `../outside/secret_outside.txt`（相对与绝对路径）均返回 **`Permission denied: external_directory`** | 配置中须额外显式禁用 `skill` 与 `*.env` / `*.env.*` 读取权限 |
| **动态模型切换** | `POST /api/session/{id}/prompt` 内传 `model` 被忽略；存在独立端点 **`POST /api/session/{id}/model`**（缺 `"model"` 键返回 `400 Missing key at ["model"]`） | 切换模型必须调用独立 `/api/session/{id}/model` 或按模型启动配置 |
| **同 Session 连续精修** | Turn 2~6 ack 仅 **`18 ~ 33ms`**，端到端 **`126 ~ 280ms`**（Mock LLM）；历史消息按 `2 → 4 → 6 → 8 → 10 → 12` 完整保留工具输出 | 验证生成 → Chat 精修同 Session 接力可行性与极佳交互延迟 |
| **SSE 事件与中断** | `/api/event` 推送 `session.step.started` / `first-token` / `tool.called` / `text.delta` / `usage.updated` / `session.execution.succeeded` / `failed` / `interrupted`；`POST /api/session/{id}/interrupt` 立即返回 `{"interrupted": true}` 并断开上游 LLM HTTP 流 | 可直接支撑前端步骤进度展示、实时打字机与可靠取消 |
| **敏感配置安全警示** | `GET /api/config` 会直接**明文返回**配置中的 `apiKey` | **严禁**将 `opencode serve` 端口暴露给前端或外部网络，仅限 `127.0.0.1` + Basic Auth 由后端代理 |
