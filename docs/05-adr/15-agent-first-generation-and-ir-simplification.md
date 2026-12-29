---
id: "doc://archdoc/code-archdoc/adr/15"
title: "Agent-First 文档生成与 Code IR 精简"
layer: service
subsystem: archdoc
service: code-archdoc
doc_kind: adr
status: active
owner: "code-archdoc 模块负责人"
---

# ADR-15　Agent-First 文档生成与 Code IR 精简

- **日期**　2026-12-29（定稿版，基线 `ed52963`）
- **状态**　已采纳（`Accepted`）—— 遵循**简单有效、一次性 Clean-Slate 重构**原则，直接切换目标架构，不保留双引擎并跑。
- **范围**　反推文档生成、增量刷新、Canvas Studio 精修及其证据与漂移治理。[ADR-11](./11-ref-doc-refine-studio.md) 的参考文档精修因不依赖业务仓，继续保留极简直连流式客户端。
- **前提与 4 条总纲原则**：
  1. **单一主引擎，一次性重构**：系统尚未上线，文档生成、增量刷新与 Canvas Studio 精修全部统一使用 **OpenCode**，一次性退役 Native Push 生成与重型 CGO Code IR，不保留两套引擎并跑。
  2. **内网模型读码极简**：代码仓、文档与推理模型均位于受控内网，允许 OpenCode 原生只读工具直接读取源码原文，**不做进模前自研 MCP 读取适配器与复杂脱敏封装**；凭据阻断聚焦于输出端的独立 Verifier Gate 4 与基本 `.env*` 禁读。
  3. **单台服务器极简部署**：不做跨仓 OS 沙箱 / 挂载隔离与复杂多进程池，采用**单托管常驻 `opencode serve` 实例**，通过 `POST /api/session` 请求体的 `location.directory` 动态指向目标仓或子模块目录。
  4. **零业务配额 + 2 小时总时长兜底**：取消一切 Token / 费用 / 步数 / 文件数配额熔断（用量仅供观测），保留**兜底总时长硬上限（默认 `2 小时 / 7200s`，可配）**与无进展卡死探测，防止任务无限挂死。

## 1. 要解决的问题

[北极星愿景](../01-features/00-north-star-vision.md)要求仓内能核查实现、跨仓能追溯契约，文档维护权随交付阶段明确转移。现行架构存在三项过度复杂问题：

1. **模板作者承担了引擎调参工作。** Native 按槽位打包静态分片；而 OpenCode 早已不再投喂分片，只将 `slot.IRFacets` 写成关注提示（见 [提示词构造](../../pkg/opencode/prompt.go#L65-L95)）。需要彻底移出界面与蓝图中的分片订阅、预算与工具开关。
2. **双引擎与 CGO 解析带来高额维护税。** Native 与 OpenCode 分别实现生成、续跑与上下文组装；服务端依赖四种语言的 `tree-sitter` CGO 绑定，而 CLI 与 MCP 已可关闭 CGO 静态编译。
3. **证据覆盖受 AST 支持度限制。** 重型 AST 漏提会使有效引用失去锚点。五个内置模板均设 `strict_symbol_check=false`，普通未命中默认告警，严格模式才阻断；未授权跨模块引用始终阻断（见 [Gate 1](../../pkg/verifier/symbol_gate.go#L59-L101) 与附录 A.3）。

### 现状规模与精简口径

| 代码范围 | 跟踪的 Go 文件行数（含测试） | 本次调整职责 |
| --- | ---: | --- |
| [pkg/codeir](../../pkg/codeir) | 8,371 | 剔除 CGO `tree-sitter` 与 9 大分片存储，提纯轻量 `pkg/repomap/` 与纯 Go Proto 解析器 |
| [pkg/llm](../../pkg/llm) | 6,089 | 退役生成专用的分片预算、工具循环与 Canvas 精修管线，仅保留 `ADR-11` 与模型探活所需精简直连客户端 |
| [generation_service.go](../../services/generation_service.go) | 3,568 | 移除双引擎分流、预算预检与 Glossary 生成，统一收敛为 OpenCode 编排 |
| [pkg/opencode](../../pkg/opencode) 与 [opencode_execution.go](../../services/opencode_execution.go) | 3,765 | 演进为 `pkg/agent/` 防腐层与单常驻 `opencode serve` 适配器 |

以上约 1.2 万～1.45 万行属于候选删改范围（含测试），净变化同步计入新增的 `pkg/repomap/`、托管常驻客户端与分级证据校验。

## 2. 目标架构与职责

**OpenCode 负责探索源码与撰写/精修文档，平台负责授权、固定提交、轻量地图、独立验证、审校和发布。**

```mermaid
flowchart TB
    User["生成、增量刷新、Canvas Studio 精修"] --> Service["服务层授权、拆单与任务编排"]
    Service --> Snapshot["SnapshotService 固定提交、只读快照与租约"]
    Snapshot --> Map["RepoMap 与纯 Go Proto 契约"]
    Input["DocType v2 蓝图、参考文档、模块摘要、审阅指导"] --> Client
    Map --> Client["pkg/agent (OpenCodeServeClient)"]
    Service --> Client
    Client -->|"POST /api/session (location.directory) + /prompt + SSE"| Server["单托管常驻 opencode serve<br/>(127.0.0.1 + Basic Auth)"]
    Server -->|"原生只读工具 read/grep/glob/list"| Repos["受管仓库只读快照目录"]
    Server -->|"GET /api/event SSE"| Events["事件分流、用量观测与 2h 超时/无进展探测"]
    Events --> Studio["任务进度与精修实时流"]
    Server --> Verify["独立四重 Verifier (含 Gate 4 凭据硬阻断)"]
    Repos --> Verify
    Verify --> Draft["PG 审校修订、分级证据与提案"]
    Draft --> Approval["人工审批与原子发布 / 移交 Git"]
    Approval --> Drift["无 AST 代码、规范与模块摘要漂移"]
```

- 每个生成子任务对应一个 `(Scope, DocType)`，批次父任务负责拆单、汇总与级联取消；多选时先校验权限并原子预留队列容量，再事务创单。
- 服务层通过仓储接口读写数据库；`pkg/` 只接收值对象与受限接口，不依赖 GORM、Gin 或业务模型；工作区同步、锁与租约由 `SnapshotService` 统一持有。
- 文档修订、提案和审批记录以 PostgreSQL 为审校依据；`opencode serve` 进程与会话均为可丢弃运行态，丢失后可从目标修订与快照无缝重建。
- [ADR-11](./11-ref-doc-refine-studio.md) 的参考文档问答与精修无须依赖业务仓，继续使用精简直连流式客户端与版本预检。

## 3. 核心选型拍板

| 维度 | 拍板决策 | 理由 |
| :--- | :--- | :--- |
| **执行引擎** | **Pure OpenCode（一次切换，不并跑双引擎）** | 系统尚未上线，直接 Clean-Slate 收敛为单一路径，彻底免除双引擎维护税与过渡期兼容性包袱 |
| **部署形态** | **单常驻 `opencode serve`（按 `location.directory` 共享多目录）** | 实测 `opencode v2.4.1` `POST /api/session` 原生支持在请求体传入 `location.directory` 与 `model`（见附录 A.1）；单台内网服务器下无跨仓 OS 隔离诉求，单实例内存最低、零频繁冷启动、运维最简单 |
| **安全策略** | **内网原生只读读码 + 输出端 Verifier 硬阻断** | 内网自有模型允许直接读源码原文，不做进模前自研 MCP 读取适配器与复杂脱敏代理；通过工具只读策略、基础 `.env*` 禁读与出口 Gate 4 保障简单有效 |
| **超时与用量** | **零业务配额 + `2 小时`总超时兜底** | 取消 Token / 费用 / 步数配额熔断；保留可配置的总时长上限（默认 `7200s`）与无进展看门狗，避免死循环永久挂死 |

## 4. 六项定稿设计决策

### D-1　轻量仓库地图与纯 Go 模块边界（`CGO_ENABLED=0`）

1. **轻量地图（`pkg/repomap/`）**：接收服务层提供的已过滤文件清单与受限读接口，输出目录层级汇总、LOC、语言分布、跳过统计以及入口/构建标记文件。沿用 [模块发现规则](../../pkg/codeir/modules.go#L39-L45) 结合架构元素、目录与构建标记发现一层 Monorepo 模块（保持纯函数，负责人仍以 `architecture_elements` 为准）。
2. **契约保留与指纹补强**：保留 [纯 Go Proto 解析器](../../pkg/codeir/extractor_proto.go)（零 CGO、100% 精确率），供 `RepoMap`、精确 RPC 核查与 [ADR-13 索引抽取](../../pkg/indexer/extractor.go#L76-L103) 共用。**Wave A 须补强契约指纹精度**：Service 指纹须纳入全部有序 RPC 指纹（不再仅拼 `len(rpcs)`，防止 RPC 改名漏检），Message 指纹须纳入 `Repeated` / `Optional` / `Oneof` 属性（防止单值改 `repeated` 漏检），并补齐回归单测。解析失败记录诊断，不得报告为已验证。
3. **替代 [slice.go](../../pkg/codeir/slice.go) 的轻量跨模块边界**：彻底移除对 CGO `tree-sitter` `FileImports` 的依赖，改用纯 Go 解析构建清单（CMake/go.mod/pom.xml 等）+ `.proto` `import` + 简单路径边界推导候选跨模块依赖，并与仓库授权范围取交集生成 `scope=repo` 白名单；`module` 路径相对子模块，`repo` 路径相对仓根。
4. **快照、子模块只读视图隔离与整仓汇总**：`SnapshotService` 通过 `code-common/backend/gitsync` 固定仓库、分支、提交 SHA 与只读快照视图，防止分支切换影响运行中的 OpenCode 会话。**针对 `P0-1`（同 Git 仓兄弟子模块串读与路径漂移）**：整仓模式直接复用主工作树快照；**Monorepo 子模块模式**（或需排除敏感目录时），由 `SnapshotService` 通过 `git archive <sha> -- <subdir>` / 轻量只读导出生成**不含顶层 `.git` 的纯只读子目录**作为 `location.directory`，利用无 `.git` 自然收敛 OpenCode 原生文件访问边界，保留单实例与原生工具（无需重新引入 MCP 或进程池）。取消独立的 LLM Glossary 自动生成缓存，术语统一复用 `archdoc_glossary_terms` 与上位 `RefDocs`；保留 `ModuleDigests`（优先同分支已审批版本，其次授权草稿或入口/契约简述）与整仓汇总能力。

### D-2　单常驻 `opencode serve` 托管、会话接力与故障恢复

#### D-2.1　接口防腐与托管生命周期

在 `pkg/agent/` 定义极简 `AgentRunner` 接口，在 `pkg/agent/opencode/` 封装 `opencode v2.4.1` 协议细节：

```go
type AgentRunner interface {
    Name() string
    HealthCheck(ctx context.Context) HealthStatus
    RunDocument(ctx context.Context, req DocGenRequest, onEvent EventHandler) (*DocGenResult, error)
    ContinueSession(ctx context.Context, req ContinueRequest, onEvent EventHandler) (*DocGenResult, error)
    SendChatTurn(ctx context.Context, req ChatTurnRequest, onEvent EventHandler) (*ChatTurnResult, error)
    Interrupt(ctx context.Context, sessionID string) error
}
```

- **单实例托管**：`code-archdoc-server` 启动时拉起单一 `opencode serve --hostname 127.0.0.1 --port <internal_port>` 子进程，注入独立随机 `OPENCODE_SERVER_PASSWORD`（HTTP Basic Auth）、隔离的 `XDG_*` 目录与 `0600` 权限配置文件，记录递增的实例代次 `instance_gen`。
- **健康检查与变更生效**：定期探测 `GET /api/info`，异常退出时自动拉起新实例并刷新 `instance_gen`；管理员在后台修改模型配置或轮换 API Key 时，写入最新配置并在当前活跃任务完成后优雅重启（`SIGTERM`，超时 `5s` 强杀进程组）；服务退出时同步清理子进程与临时目录。
- **并发控制**：使用统一的任务调度器控制最大并发生成任务数与队列容量（队列满沿用 `429 QUEUE_FULL`），**同一会话内严格串行**。

#### D-2.2　`opencode v2.4.1` 协议契约

| 环节 | 协议与平台动作 |
| :--- | :--- |
| 就绪探测 | 锁定验证过的离线版本，启动后探测 `GET /api/info` 与 `GET /api/agent`；不可用时明确返回引擎不可用，不影响文档浏览、手工编辑与已审批发布 |
| 创建会话 | `POST /api/session` 在请求体传入 `location.directory`（目标只读快照绝对路径）、只读 Agent 名与 `model`（见附录 A.1）；比对返回位置与目标路径 |
| 模型切换 | 复用既有会话且模型变化时调用 **`POST /api/session/{id}/model`**（不依赖 `/prompt` 内传参） |
| 发起与流式 | 先确保已订阅 `GET /api/event`，再调用 `POST /api/session/{id}/prompt`（入参 `{"text": "..."}`）；**立即记录返回的用户消息 ID（`prompt_msg_id`）**并绑定 `(run_attempt_id, prompt_msg_id, base_revision_no)`。ACK 仅表示已接收 |
| 终态核对 | 识别 `session.execution.succeeded`、`failed`、`interrupted`，并通过 `GET /api/session/{id}/message` **严格按当前 `prompt_msg_id` 对账**最终助手回答，严禁盲取会话最后一条成功消息 |
| 取消与清理 | 调用 `POST /api/session/{id}/interrupt` 立即中断上游流；不再需要或超期的会话调用 `DELETE /api/session/{id}` 释放内存 |

#### D-2.3　生成 → Canvas Studio Chat 同 Session 接力

生成完成后将 `agent_session_id`、`instance_gen` 与 `base_commit_sha` 关联记录；用户在 Canvas Studio 发起 Chat 精修时：

1. **优先复用**：当 `instance_gen` 匹配、会话仍存在，且操作者、主体权限、文档基线提交（`base_commit_sha`）、模板修订与**参考文档绑定及版本哈希（`ref_docs_digest`）**均未变化时，直接续用原 Session（低延迟、保留已读代码记忆、享受上游 Prompt Cache）。
2. **手工编辑基线对齐**：以 `base_revision_no` 校验当前文档；若此前做过手工直编、拒绝提案或部分采纳，在当轮提示中注入最新章节正文或差异，强制模型以最新人工内容为准。
3. **无感重建**：当 `opencode serve` 重启、会话被清理、切换分支/提交、**参考文档解绑/变更、权限变化**或上下文冲突时，自动创建新 Session 并注入当前修订正文、`RepoMap` 与获准引用恢复对话，对用户透明。

继续保留 [ADR-06](./06-document-review-and-refine-studio.md) 的问答、选区、批注篮、多槽位提案、部分采纳与乐观锁；重新生成保留 `hybrid` 人工内容与长期审阅指导，`locked` 槽位由服务端按字节原样保留。

#### D-2.4　SSE 事件分流、消息 ID 对账与分批部分结果协议

- **精确对账（解决 `P0-2`）**：`/api/event` 为实例级共享事件流，成功事件本身仅携带 `sessionID`。后端按 `instance_gen` + `sessionID` + **`prompt_msg_id`**（绑定 `run_attempt_id` 与 `base_revision_no`）归属事件与终态；断线重连或取消后通过 `GET /api/session/{id}/message` 对账时，**只接受触发源自当前 `prompt_msg_id`（或晚于该 ID）的助手消息**，严禁直接读取会话最后一条历史成功回答，杜绝第二轮取消后误用第一轮结果。
- **同会话逐槽位/小批生成协议（解决 `P0-3`）**：**废除“单次全篇大 JSON 输出”**，改为**「同一 `sessionID` 内先探查、再按单槽位（或 1~2 槽位一小批）依次 `/prompt` 生成」**：
  - 同一会话复用全部代码理解上下文与上游 Prompt Cache，零冷启动；
  - 每批返回后立即独立解析，采用**严格键重复检测**（使用流式 `json.Decoder` 等逐键解析，**拒绝重复 `slot_id`**，严禁 `map` 静默覆盖）；
  - 校验通过的槽位立即落盘 `GenSlotTask` 并更新精确章节进度（如 `1/5`、`2/5`…）；超时、截断或中断时保留先前已落盘槽位，续跑直接从缺失槽位继续，取消优先于续跑，终态仅提交一次。
  - 未知槽位与 `locked` 槽位一律禁止覆盖既有正文。

### D-3　DocType 蓝图 v2（彻底去 IR 化）

目录 `doc_types/<slug>/` 为唯一事实源，沿用 [ADR-05](./05-doctype-blueprint-dual-mode-editor.md) 的双模编辑器双向同步、四文件聚合哈希、slug 写锁与原子落盘。

| 层级 | v2 字段约定 |
| :--- | :--- |
| 顶层 `Meta` | 声明 `schema_version: 2`；**移除** `ir_facets`、`repo_ir_facets`、`context_inputs`；保留 `scope_profile`、`module_digest_source`、模型偏好与 `verify_policy` |
| 章节 `SlotSpec` | 保留 `slot_id`、`title`、`ownership`、`required`、`min_chars`；将 `instruction_hint` 升级为 `instruction`；**移除** `ir_facets`、`token_budget`、`enable_source_tools`、`max_tool_rounds` |
| 新增字段 | `acceptance_criteria`（面向人工审阅人的验收清单）；`focus_globs`（可选相对路径提示，引导 Agent 首轮关注范围，拒绝绝对路径与 `..`） |

````markdown
## 1. 对外接口与鉴权入口

```slot attack_surface
ownership: auto
required: true
focus_globs: ["handlers/**", "proto/**", "pkg/security/**"]
instruction: |
  梳理对外 HTTP 和 RPC 入口，说明授权检查发生在哪里。
  每条关键接口都要引用真实文件和函数。
acceptance_criteria:
  - 用 Mermaid 时序图展示从网关到业务处理函数的请求过程
  - 区分免密路由和受保护路由，标出角色检查点
  - 说明影响默认访问权限的配置项
```
````

编辑器一级区域仅展示**标题、所有权、是否必填、写作指令、审阅清单**；`slot_id`、`focus_globs`、`min_chars` 收纳进折叠高级区。同步退役 [Code IR 分片订阅指南](../06-ops/02-code-ir-facets-subscription-guide.md)。

**内置模板 v1 → v2 升级策略**：由于现有 [seed.go](../../pkg/doctype/seed.go#L27-L46) 遇到已存在目录会直接跳过，Wave A 须同步提供显式升级机制——检测到内置模板目录仍为 v1（缺少 `schema_version: 2`）时，先备份原目录再原子替换为 v2 内置资产（或提供显式升级命令），防止已有开发/试点环境静默停留在旧模板。

### D-4　分级证据验证（物理真实层 + 精确 Proto 契约）

在 [ADR-03](./03-evidence-anchor-and-publish-mount.md) 的稳定标识与快照坐标上建立四级证据模型，平台验证物理事实存在性，逻辑一致性由审阅人把关：

| 证据等级 | 可确认事实 | 处理规则 |
| :--- | :--- | :--- |
| **精确契约** | 纯 Go AST 在指定提交与文件内确认完整 Proto 类型、服务或 RPC | 保留全名、定义范围与契约指纹；解析有诊断时不给出精确结论 |
| **文本命中** | 指定文件与行范围内存在引用文本 | 优先匹配全名，唯一短名命中仅作候选；注释、调用点、同名方法不单独证明定义存在 |
| **文件存在** | 路径指向授权范围内的真实文件 | 支撑文件级陈述，按文件级规则参与漂移检测 |
| **待核实** | 缺失证据、多处候选歧义、不可读或无法重定位 | 明确原因，禁止自动改成首个命中；若模板强制要求则阻断审批 |

1. **Gate 1 证据与作用域**：保留正文内联路径/符号扫描，候选锚点支持 `scope`、`file_path`、`symbol_kind`、`fq_symbol` 与可选 `line_start..line_end`（1-based 闭区间）。服务端经 `SafeJoin` + `EvalSymlinks` 核验范围；越权引用一律阻断，普通未验证引用沿用 `strict_symbol_check` 策略，已声明外部术语单独标注。
2. **Gate 2 章节完整性**：检查必填槽位、有效正文、`min_chars` 与占位内容；自由文本 `acceptance_criteria` 随提案展示给审阅人，不伪造自动通过。
3. **Gate 3 图表**：校验 Mermaid 语法、类型白名单与节点/边复杂度上限。
4. **Gate 4 凭据防泄漏（强制不可关闭，全通道覆盖）**：**移除或强制忽略模板中的 `block_on_secret_leak: false` 开关**，凭据/高熵硬拦截在任何模板配置下均不可关闭，且必须覆盖 **文档生成、人工直编、Chat 问答、SSE 实时流式片段（跨片段缓冲检测）、未采纳提案、参考文档保存与发布落盘** 全通道。

服务端从固定 SHA 读取证据原文并计算归一化 `snippet_hash`（记录算法版本）；`ref_doc` 按文档/版本/章节核查，`module_doc` 按模块/摘要来源/指纹核查。

### D-5　无 AST 代码与规范漂移

1. **代码漂移**：以已发布提交和目标提交为比较基线，保留文件初筛与章节级增量刷新：
   - 用 `git diff --name-status` 识别增删改与重命名（同时跟踪旧/新路径）；只有文件级证据时按文件级提示复核；
   - 对受影响文本锚点，用 `git diff -U0` 累计旧/新侧行偏移，命中变更窗口时先查映射位置，再在邻域和全文件查找唯一对应内容；
   - `snippet_hash` 仅覆盖实际引用范围（统一 CRLF/LF，保留缩进与空行）；唯一重定位且原文一致时，纯行号移动判为**零漂移**；内容变更、确定删除或无法确定均显式标记，缺提交或读取失败时保守提示待复核；
   - Proto 契约保留结构化比对；保留 [ADR-04](./04-module-scope-discovery-and-hierarchical-docs.md) 的外部契约、模块摘要与模块增删漂移。
2. **规范漂移**：移除 `ir_facets`、`enable_source_tools`、`max_tool_rounds` 监控，收敛为：
   - 槽位增删、标题、`ownership`、`required`、`instruction`、`acceptance_criteria` 与 `focus_globs` 变更；
   - **保留全局指令与骨架监控**：`generation_prompt.md` / `refine_prompt.md` 与 `template.md` 静态骨架变更影响相关非锁定槽位；
   - **`min_chars` 变更**：先触发重验，不盲目触发整章重写；锁定章节仅提示复核。

### D-6　Clean-Slate 存储与代码瘦身

仅调整 `archdoc_` 自有表（对比现行 [24 张业务表](../../models/db.go#L18-L46) 与 [7 张索引表](../../models/index_models.go)）：

| 对象 | 目标变更 |
| :--- | :--- |
| **`archdoc_code_ir_facets`** | **直接删除**，同步移除 `ir_cache/` 磁盘缓存与 LRU 回收逻辑 |
| `archdoc_repo_snapshots` | 瘦身为轻量 `RepoMap` 快照，移除 `ir_schema_version`、`glossary_path`、`glossary_model`，保留范围/分支/SHA/文件数/LOC/精简摘要 |
| `archdoc_doc_types`、`archdoc_doc_type_revisions` | 移除 `ir_facets_json`，新修订保存 v2 规范 |
| `archdoc_gen_tasks`、`archdoc_gen_slot_tasks` | 统一 `agent_runner`，记录 `run_attempt_id`、`agent_session_id`、当前轮 `prompt_msg_id` 与 `base_revision_no`；移除 `estimated_tokens`、`budget_advice_json` 等预算字段 |
| `archdoc_chat_sessions` | 增补 `instance_gen`、`agent_session_id`、`base_commit_sha`、`ref_docs_digest` 与每轮 `prompt_msg_id`，支撑同 Session 精确对账、接力与权限/参考文档变更重建（严禁保存 Worker 密码） |
| `archdoc_section_evidences` | 补充 D-4 的行区间、证据等级、`snippet_hash` 与算法版本 |
| `archdoc_llm_configs`、`archdoc_llm_usage_logs` | 移除配额配置；用量流水按运行与步骤去重记录，仅作观测 |
| 参考文档、文档仓与 ADR-13 索引表 | 全部保持不变 |

系统尚未上线，重构时同步清理废弃的 Native 生成路径、CGO `pkg/codeir/treesitter/`、`pkg/codeir/slice.go` 及废弃的 `pkg/llm/` 生成/精修代码，全量切换至 v2 模板种子（见 [seed.go](../../pkg/doctype/seed.go#L27-L46)）。

## 5. 内网运行边界、超时兜底与内容处理

### 5.1 内网模型按需使用 + 2 小时兜底总时长

**不设用户、任务、批次或周期的 Token / 费用 / 步数 / 文件数业务配额。**

| 维度 | 目标规则 |
| :--- | :--- |
| 取消业务配额熔断 | 移除 [单任务预估](../../services/generation_service.go)、[整批预估](../../services/batch_generation.go) 与 [参考文档全文精修预算拒单](../../services/ref_doc_refine_service.go#L275-L281)；删除 `max_tokens_per_task`、`scheduler.max_tokens_per_batch`、`max_files_per_task` 及 `TOKEN_BUDGET_EXCEEDED` / `BATCH_TOKEN_BUDGET_EXCEEDED` / `FILE_BUDGET_EXCEEDED` 错误码；超出单次上下文窗口时按章节分块处理 |
| **保留兜底总时长硬上限** | 单任务默认总超时 **`2 小时`（`7200s`，配置可调）**；同时保留单轮**无进展看门狗**（默认 **`20 分钟`（`1200s`，配置可调）**内该会话无任何有效事件/进展即触发 `interrupt` 判定卡死，适配内网慢速模型推理），防止死循环永久占死槽位。超时停止时尽可能保存已完成并通过检查的槽位 |
| 用量仅供观测（防双计） | `session.step.*`、`session.tool.*` 与 `session.usage.updated` 分开展示；累计读数仅覆盖会话当前值，单次运行按去重后的已完成步骤统计（缺步时用起止差值核对，严禁累加两种来源）；统计写入失败不影响任务结果 |

### 5.2 极简内网读码与凭据边界

基于“代码仓、文档与推理模型同处受控内网”的前提，不做进模前复杂代理与脱敏，保持三层简单有效的边界：

1. **输入端极简**：OpenCode 通过原生只读工具（`read` / `grep` / `glob` / `list`）直接读取受管仓库快照原文，**不自研 MCP 受控读码适配器，不对普通技术信息（服务名、主机名、IP、端口、路径、提交 SHA、工程标识）做脱敏改写**。
2. **基础权限收口**：在 `opencode.json` 中设定只读 `default_agent`（`archdoc-readonly-docgen`），显式禁用 `edit`、`shell`、`webfetch`、`websearch`、`subagent`、`skill`、`browser`、`question`、`external_directory` 以及 `*.env` / `*.env.*` 敏感文件。
3. **出口硬阻断与接口隔离**：
   - `opencode serve` 仅绑定 `127.0.0.1` + 随机 Basic Auth，**严禁向前端或外网暴露端口**，严禁代理透传 `/api/config`（实测会明文返回配置中的 `apiKey`）；管理端响应、服务日志与审计中的模型 API Key 统一脱敏为 `sk-****`；
   - **独立 Verifier Gate 4** 强制不可关闭（忽略/移除 `block_on_secret_leak: false`），在 **文档生成、人工直编、Chat 问答、SSE 实时流式片段（跨片段缓冲检查）、未采纳提案、参考文档保存**（延续 [ADR-10](./10-arch-reference-docs-and-context-injection.md) 分级处理）与**发布落盘**全通道执行凭据/高熵拦截；仅 `Approved` 修订可经 `.staging/` 原子写入 `publish_dir/`（复用 [ADR-14 目标渲染](../../pkg/publisher/renderer.go#L184-L201) 的站内深链、业务仓相对路径与 Frontmatter 1.0）。

## 6. 已拍板决议汇总

| 编号 | 决议项 | 状态 | 最终结论 |
| :---: | :--- | :---: | :--- |
| **OQ-1** | 执行引擎 | **Accepted** | **Pure OpenCode** 统一反推生成、增量刷新与 Canvas Studio 精修；一次切换，不并跑双引擎（`ADR-11` 无仓精修保留极简直连客户端） |
| **OQ-2** | 会话接力 | **Accepted** | 同实例、同提交、同操作者条件下优先复用 `agent_session_id`；重启/变更/冲突时自动无感重建 |
| **OQ-3** | 部署形态 | **Accepted** | **单托管常驻 `opencode serve`**（`127.0.0.1` + Basic Auth），通过 `POST /api/session` 的 `location.directory` 服务全部受管仓库；不做多仓进程池与 OS 挂载隔离 |
| **OQ-4** | 用量与超时 | **Accepted** | 取消全部 Token / 费用 / 步数业务配额；默认 **`2 小时`（`7200s`）总时长硬上限** + **`20 分钟`（`1200s`）无进展看门狗**（均配置可调） |
| **OQ-5** | 安全边界 | **Accepted** | 内网模型原生只读直读源码原文，不做进模前 MCP 读码适配与复杂脱敏；靠只读权限、禁 `.env*`、禁暴露 `/api/config` 与出口 **Verifier Gate 4** 硬阻断守住底线 |
| **OQ-6** | Git-first 衔接 | **Accepted** | 复用 Frontmatter 1.0 与目标渲染；业务仓 MR 移交继续按 [ADR-12 Phase 2](./12-git-backed-document-versioning-and-branching.md) 独立推进 |

## 7. 一次性实施波次与契约替代

### 7.1 实施波次与验收标准

按 **Wave A → Wave B → Wave C** 一次性完成 Clean-Slate 重构，不保留过渡期双引擎：

- **Wave A（底座与规范）**：冻结 `DocType` v2、5 个内置模板及 v1→v2 备份升级机制；落地纯 Go `pkg/repomap/`、`extractor_proto.go` 指纹补强（Service 含全部有序 RPC 指纹、Message 含 `Repeated`/`Optional`/`Oneof`）与轻量跨模块边界、子模块无 `.git` 只读视图导出；落地四级证据 `pkg/verifier/`（Gate 1~4 含不可关闭全通道凭据阻断）与无 AST `pkg/drift/`（补齐全局 Prompt/静态骨架/`min_chars`）。
- **Wave B（单常驻 OpenCode 与瘦身）**：实现 `pkg/agent/` 与单常驻 `OpenCodeServeClient`（`location.directory`、`/model`、`/event` SSE 分流、`prompt_msg_id` 精确对账、同会话逐槽位/小批严格去重协议、`/interrupt`、`2h` 超时与 `20m` 无进展探测、用量去重）；切换生成与 Canvas Studio 精修统一走 OpenCode（参考文档解绑/权限变化自动重建会话）；移除业务配额熔断；一次性删除 `archdoc_code_ir_facets`、CGO `treesitter/`、`slice.go` 及废弃的 `pkg/llm/` 生成/精修代码。
- **Wave C（极简前端、构建与全量验证）**：重构 `DocTypeEditorDrawer`、`GenerateTaskModal`（移除引擎选择器与预算预检提示）、`TaskCenterPage` 与 `Canvas Studio Chat`；退役 [分片订阅指南](../06-ops/02-code-ir-facets-subscription-guide.md)；更新 [Makefile](../../Makefile) 取消服务端强制 CGO 要求。

**核心验收标准**：
1. 三个 Go 入口全部通过 **`CGO_ENABLED=0 make build-all`** 静态构建；`make test`、`make lint`、`make lint-arch` 全绿；
2. 5 种内置模板在代表仓库（含至少 1 个 C++ 仓与 1 个多模块仓）完成端到端生成、同 Session Canvas 精修、手工编辑后基线对齐与审批发布；
3. 超越旧配额阈值可正常执行；模拟 `interrupt`、服务重启重建、总超时兜底、无进展卡死与统计写入失败均行为正确且保留已完成槽位；
4. Gate 4 凭据阻断、分级证据重定位、`git diff -U0` 纯行号平移零漂移与规范漂移回归单测全绿；
5. 缺少 `opencode` 运行时时，文档浏览、手工编辑、已审批发布与无仓参考文档精修仍正常工作。

### 7.2 同步更新的设计与契约文档

本 ADR 实施时同步更新[特性矩阵](../01-features/01-feature-matrix.md)、[引擎设计](../02-design/02-extraction-and-generation-engine.md)、[漂移发布设计](../02-design/03-doctype-drift-and-publishing.md)、[HTTP 契约](../03-api/01-http-api-contract.md)、[数据与 DTO](../03-api/02-data-model-and-dto-contract.md) 与相关任务卡，历史 ADR 保留原始记录。

| 原契约 | 替代与保留说明 |
| :--- | :--- |
| KA-03、F-04/05/14/27/29/35、SC-09/15/22 | 移除双引擎选择、CGO 解析与生成前用量拒单断言；保留范围过滤、队列容量、拆单、取消与重试 |
| [ADR-02](./02-cpp-parser-and-code-ir-storage.md)、ADR-03/04、SC-11/16/17/18 | 用轻量地图、纯 Go Proto 契约与四级证据替代 9 分片 IR；保留一次同步、快照隔离、摘要漂移与原子发布 |
| ADR-05/06、[ADR-08](./08-dual-engine-doc-generation.md)、SC-19/22 | 用 v2 蓝图与单常驻 `opencode serve` 替代分片配置与 CLI 续跑；保留双模编辑器往返、独立验证与提案审阅状态机 |
| ADR-10/11/12/13/14 | 保留参考文档归属、独立引用、无状态精修、Git 移交边界、索引与 MCP；全文精修移除预算拒绝阈值 |

## 附录 A　OpenCode v2.4.1 协议实测归档

2026-12-29 以[官方 v2.4.1 Linux x64 发行包](https://github.com/anomalyco/opencode/releases/tag/v2.4.1)、临时 HOME 与独立 XDG 目录、随机 Basic Auth、本机模拟 OpenAI 兼容 SSE 端点完成两轮独立实测，结论一致。

### A.1 多目录会话、模型切换、用量与事件复测

在 `projects` 启动单一 `opencode serve`，在 `alpha` 与 `beta` 分别创建含不同标记的同名 `example.txt`。对照测试 `X-OpenCode-Directory` 请求头与 `POST /api/session` 请求体：

```json
{
  "location": {"directory": "/absolute/path/to/projects/alpha"},
  "model": {"providerID": "fixture", "id": "test-a"}
}
```

并对 `beta` 会话调用 `POST /api/session/{id}/model` 提交 `{"model":{"providerID":"fixture","id":"test-b"}}`：

| 验证项 | 实测结果 | 工程结论 |
| :--- | :--- | :--- |
| 仅传 `X-OpenCode-Directory` 头 | 会话仍绑定启动目录 `projects` | 不可依赖请求头指定会话工作目录 |
| 正文传 `location.directory` | `alpha`/`beta` 两个会话分别读回各自目录标记 | **支持单常驻 `opencode serve` 共享服务多仓/多模块** |
| 同 Git 仓不同子模块边界 | 上游 [`file-access.ts`](https://github.com/anomalyco/opencode/blob/v2.4.1/packages/core/src/file-access.ts#L165-L183) 将同一 Git 仓工作树内兄弟模块视为内部路径 | **子模块模式须由 `SnapshotService` 导出不含顶层 `.git` 的纯只读子目录**作为 `location.directory` |
| 动态模型切换 | 创建时指定与 `POST /api/session/{id}/model`（HTTP 204）均生效；`/prompt` 内传 `model` 被忽略 | 切模统一走创建参数或 `/model` 端点 |
| 取消后消息列表与成功事件 | 第二轮取消后消息列表仍保留第一轮成功正文，且成功事件仅携带 `sessionID` | 须记录每轮 `/prompt` 返回的 `prompt_msg_id` 并按消息 ID 精确对账，严禁盲取末条成功消息 |
| 步骤与用量语义 | 两步分别调用 2 次、0 次工具；单步输入 `80/80`，累计输入 `80/160` | 步数与工具次数分开，禁止对累计读数求和 |
| 事件与工具授权 | `/api/event` 共享推送多会话事件；拒绝 `skill` 后工具名仍出现在模型请求中 | 须按 `sessionID` 严格分流；工具列表不等于授权结果 |

上游源码参考：[创建会话处理逻辑](https://github.com/anomalyco/opencode/blob/v2.4.1/packages/server/src/handlers/session.ts#L102-L116)、[请求结构](https://github.com/anomalyco/opencode/blob/v2.4.1/packages/protocol/src/groups/session.ts#L167-L190)、[grep 权限检查](https://github.com/anomalyco/opencode/blob/v2.4.1/packages/core/src/tool/plugin/grep.ts)。协议升级时须复测上述用例。

### A.2 性能、安全与控制样本

- 冷启动 **`0.95s ~ 1.4s`**；空载 RSS **`279 MB`**，3 会话共 9 轮后 **`467 MB`**；
- Mock 端点下 Turn 2~6 ACK **`18 ~ 33ms`**、端到端 **`126 ~ 280ms`**；
- 无认证访问 `/api/*` 返回 **`401`**；相对/绝对越界读取返回 **`Permission denied: external_directory`**；
- `POST /api/session/{id}/interrupt` 立即返回 `{"interrupted": true}` 并断开上游 LLM HTTP SSE 流；
- `GET /api/config` 会直接明文返回配置中的 `apiKey`——**严禁向前端或外部暴露 `opencode serve` 端口**；
- 真实内网模型的生成质量、首字延迟与缓存命中率在接入有效内网端点后于 Wave B 联调观测记录。

### A.3 现行 Verifier 策略对照

对不存在的 `DoesNotExist` 构造单个候选引用，其余门禁默认：`strict_symbol_check=false` 时，普通模块候选产生 1 条告警并允许审批，未授权 `scope=repo` 候选产生 1 条错误并阻断；开启严格模式后两者均阻断。
