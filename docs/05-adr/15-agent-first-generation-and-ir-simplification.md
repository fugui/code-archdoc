# ADR-15: Agent-First 文档生成引擎重构与去重型 Code IR 瘦身架构

- **文档编号**：`15-agent-first-generation-and-ir-simplification.md`
- **日期**：2026-12-29
- **状态**：提案讨论稿（`Proposed / RFC` — 尚未冻结，供架构深入研讨与拍板）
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
| **文档生成主引擎** | Native Push 直连 API 与 OpenCode 平级并存 | **统一 `AgentRunner` SPI（单一主路径）**，废除 Native Push 整篇生成管线 |
| **代码分析层** | 9 大 Code IR 分片 + CGO `tree-sitter` + `FacetStore` 磁盘压缩缓存 | **纯 Go 轻量 `pkg/repomap/`**（目录树、入口探测、Monorepo 模块、纯 Go `.proto` AST） |
| **模板心智模型** | `ir_facets` / `repo_ir_facets` / `token_budget` / `enable_source_tools` / `max_tool_rounds` | **纯业务意图与验收清单**：`title`、`ownership`、`required`、`instruction`、`acceptance_criteria`、可选 `focus_globs` |
| **Verifier 依据** | 依赖 `CodeIRBundle` 倒排索引（受限于 AST 覆盖率） | **下沉至物理真实层**：沙箱文件存在性 + 行号范围 + 字面量符号匹配 + 归一化 `snippet_hash`（任意语言通吃） |
| **Code Drift 判定** | `git diff` + CGO `tree-sitter` 单文件重解析 | **`git diff -U0` hunk 区间 + 物理锚点窗口与 `snippet_hash`**（零 AST 依赖） |
| **共享术语表** | 每次 Snapshot 调 LLM 生成并缓存 `glossary_json` | 取消独立生成缓存，复用上位 `RefDocs`、[`ADR-13`](./13-index-layer-and-lightweight-graph.md) `archdoc_glossary_terms` 与仓内 `AGENTS.md`/`README.md` |
| **实时 Chat 交互** | 直连流式 LLM + 分片注入 + 自研 `tool_loop` | 保留极简直连流式 HTTP 客户端（低延迟问答/文字润色），复杂跨文件精修按需委派 Agent（见 `OQ-2`） |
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

    subgraph Engine["统一 Agent 执行层 (pkg/agent SPI)"]
        SPI["AgentRunner SPI<br/>(单文档单只读会话 / 进程与超时看门狗 / Usage 归一)"]
        OC["OpenCodeRunner<br/>(默认首期实现)"]
        Ext["未来可插拔<br/>(ClaudeCode / Codex / HTTP Server)"]
        SPI --> OC
        SPI -.-> Ext
    end

    subgraph Sandbox["只读代码沙箱 (pkg/sandbox)"]
        RepoFS["Git 工作树只读视图<br/>(read / grep / glob / list)"]
    end

    subgraph Gate["物理真实层确定性治理 (零 AST 依赖)"]
        Verifier["四重 Verifier 门禁<br/>(物理文件与字面量 / 槽位完备 / Mermaid / 凭据硬阻断)"]
        Drift["无 AST Code Drift / Spec Drift<br/>(git diff -U0 hunk + snippet_hash)"]
    end

    subgraph FastPath["低延迟辅助通道"]
        ChatLLM["极简直连流式 LLM 客户端<br/>(Canvas Studio 秒级问答与文字润色)"]
    end

    DocType --> SPI
    RefDocs --> SPI
    ReviewNotes --> SPI
    RepoMap --> SPI
    OC -->|"自主探索"| RepoFS
    OC -->|"结构化槽位输出"| Verifier
    Verifier -->|"写入物理锚点与 snippet_hash"| Store["PG 临时审校态 / Graduate to Git MR"]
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

### D-2：抽象可插拔 `AgentRunner` SPI（`pkg/agent/`），取代硬编码双引擎

将现有 `pkg/opencode/` 的通用契约上浮为可插拔的 **`pkg/agent/` SPI**，彻底告别业务代码里写死 `if engine == "opencode" else native`：

```go
// AgentRunner 统一抽象只读代码分析与结构化文档生成的智能体运行时。
type AgentRunner interface {
    Name() string
    Capabilities() RunnerCapabilities // 支持续跑、流式步骤事件、MCP 挂载等
    HealthCheck(ctx context.Context) HealthStatus
    RunDocument(ctx context.Context, req DocGenRequest, onEvent EventHandler) (*DocGenResult, error)
    ContinueSession(ctx context.Context, req ContinueRequest, onEvent EventHandler) (*DocGenResult, error)
}
```

- **首期默认实现**：`OpenCodeRunner`（整合现有 `pkg/opencode/` 的只读沙箱隔离、`0600` 临时 `OPENCODE_CONFIG` 桥接、`Setpgid` 进程组强杀、8MB JSONL 缓冲、Idle 看门狗与 `--session` 断点续跑）；
- **预留扩展点**：未来无需改动 `services/` 即可接入 `ClaudeCodeRunner`、`CodexRunner`、OpenCode HTTP Server 长驻模式，或在受限隔离网内提供极简兜底 Runner；
- **Agent 标准输入包**（全部以只读数据注入，无重型 JSON 分片倾倒）：
  1. `RepoMap` 首屏轻量地图（目录树、入口文件、模块边界、`.proto` 服务摘要）；
  2. `DocType v2` 写作指令、模板骨架与章节验收清单（`acceptance_criteria`）；
  3. 历史 `hybrid` 人工补充内容与长期审阅指导（`persist_for_regen`）；
  4. 上位架构参考文档（`RefDocs`）、子模块汇总（`ModuleDigests`）与术语词表；
  5. 可选：本平台只读 MCP 跨仓雷达连接信息（对齐 [`ADR-14`](./14-mcp-server-and-codearts-mr-gate.md)）。
- **继续保留 [`ADR-08`](./08-dual-engine-doc-generation.md) 已验证的核心不变量**：`1 GenTask = 1 Scope × 1 DocType` 单文档任务粒度、单文档单只读会话、`locked` 槽位豁免与字节级保护、严格只读权限（禁写文件 / 禁 Shell）。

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
| **结构精简（4 张）** | `archdoc_repo_snapshots` | 瘦身为轻量 `RepoMap` 快照：移除 `ir_schema_version`、`glossary_path`、`glossary_model`，保留范围/分支/SHA/文件数/LOC/`stats_json`（可存精简 `repomap_json`） |
| | `archdoc_doc_types` | 移除 `ir_facets_json` 列 |
| | `archdoc_gen_tasks` | `engine` 泛化为 `agent_runner`（默认 `opencode`），移除 `estimated_tokens` / `budget_advice_json`（静态分片预估字段），可选增补 `agent_session_id` 与 `steps_used` 运行态指标 |
| | `archdoc_section_evidences` | `evidences_json` 锚点结构改为物理路径 + 行窗口（`line_start`/`line_end`）+ `fq_symbol` + `snippet_hash` |
| **保持不变（19 张业务表 + 7 张索引表）** | `archdoc_doc_type_revisions`、`archdoc_repo_modules`、`archdoc_repo_module_policies`、`archdoc_gen_slot_tasks`、`archdoc_documents`、`archdoc_document_revisions`、`archdoc_review_comments`、`archdoc_chat_*`、`archdoc_repo_remote_heads`、`archdoc_document_drifts`、`archdoc_llm_configs`、`archdoc_llm_usage_logs`、`archdoc_quality_metrics`、`archdoc_reference_docs*`、`archdoc_scope_doc_repo_bindings`、`archdoc_repo_git_auths` 及 ADR-13 全部 7 张 `archdoc_index_*` / `archdoc_graph_*` / `archdoc_release_*` / `archdoc_glossary_terms` | 领域文档、审校批注、参考文档、Git 凭据、模型配置、度量审计与北极星索引层均完全复用 |

#### 预计代码瘦身幅度

| 拟删除 / 大幅精简模块 | 预计削减行数 |
| :--- | :---: |
| `pkg/codeir/`（剔除 `treesitter/`、`slice.go`、构建/配置提取器、`store.go` 等，仅保留精简版 `pkg/repomap/` + `extractor_proto.go`） | **~6,500–7,200 行** |
| `pkg/llm/`（剔除 `budget.go`、`prompt.go` 分片序列化、`glossary.go`、`source_tools.go`、`tool_loop.go` 及对应测试） | **~3,500–4,200 行** |
| `services/generation_service.go`（移除 Native Push 槽位并发/Glossary/重试旁路，仅保留统一 `AgentRunner` 编排） | **~1,200–1,800 行** |
| **合计可净删减高维护成本代码** | **约 11,000–13,000 行** |

---

## 5. 成本、耗时与安全护栏（替代静态预算预检）

取消 `ir_facets` 与 `budget.go` 的静态预估后，系统转向更贴近 Agent 真实行为的 **四层确定性护栏**：

1. **首屏地图收敛探查轮次**：通过 `RepoMap` 注入目录层级、关键入口与可选 `focus_globs`，避免 Agent 在未知大仓中消耗大量盲目 `list` / `glob` 轮次；
2. **运行时步骤与时间硬熔断**：支持为 `AgentRunner` 配置单文档 `max_steps`（工具调用上限）、Wall-Clock 总超时与 Idle 无输出看门狗；超限时保留已产出槽位并触发受控收尾或 `--session` 续跑；
3. **Token 与费用实时会计**：从 Agent JSONL / 事件流归一化解析输入、输出、缓存命中 Token，实时写入 `archdoc_llm_usage_logs`，支持按单任务阈值告警或硬熔断，并继续支撑质量看板的成本度量；
4. **纵深只读安全边界**：只读工作树 + 禁写/禁 Shell 沙箱配置 + 源码内容不可信数据声明 + 临时 `0600` 凭据隔离 + 独立于 Agent 的 Verifier Gate 4 明文凭据/高熵硬阻断。

---

## 6. 待深入研讨与拍板的 5 个开放议题（Open Questions）

本 ADR 当前为 `Proposed` 提案，进入实施前建议重点围绕以下 5 个决策点对齐拍板：

| 编号 | 决策议题 | 备选方案 | 当前倾向 |
| :---: | :--- | :--- | :--- |
| **OQ-1** | **引擎彻底度：是否 100% 砍掉 Native Push 整篇生成？** | **A.** 100% 砍掉，整篇生成强制要求至少一种 `AgentRunner` 可用；<br>**B.** 保留一个极简内置 Go Agent（只含 `read`/`grep`/`list` 3 个工具，零 IR 分片）用于无外部 CLI 的离线兜底 | 倾向 **A**（内网部署环境可控，彻底避免维护两套 Agent 逻辑；若确有纯二进制零外部依赖诉求再议 B） |
| **OQ-2** | **Canvas Studio Chat 局部精修走哪条路径？** | **A.** 混合模式：日常问答/单段润色走极简直连流式 LLM API（秒级首字延迟），用户勾选“深入核实源码/跨槽位精修”时委派 `AgentRunner`；<br>**B.** 统一接入长驻 Agent Server（如 OpenCode HTTP Server） | 倾向 **A**（兼顾交互秒级响应与深度精修能力，实现成本低） |
| **OQ-3** | **Agent 运行形态与多适配器优先级** | **A.** 首期沿用 OpenCode CLI 子进程模式，SPI 预留多实现；<br>**B.** 同步评估 OpenCode HTTP/Server 常驻模式（消除冷启动、更丝滑的实时步骤流式进度）；<br>**C.** 同步规划 Claude Code / Codex CLI 适配器 | 倾向 **A 起步，验证 B**（常驻模式对进度可观测性和并发控制收益明显，但需核实多会话只读隔离能力） |
| **OQ-4** | **大仓与单文档运行护栏默认值** | 需确定单文档 `max_steps`、Wall-Clock 超时、单任务 Token 软告警/硬熔断阈值、`opencodeSem` 默认并发数，以及超大仓（如 >10 万 LOC）是否提示强制按 Monorepo 模块拆单 | 建议实测 3 类代表仓（小 Go 仓 / 中 C++ 仓 / 大 Monorepo）后冻结默认值 |
| **OQ-5** | **与 Git-first（`ADR-12/13/14`）的合拢粒度** | 既然未上线，是否借本次 Clean-Slate 重构直接将生成文档的元信息对齐 Frontmatter 1.0，并将“提 MR 移交 Git（`Graduate to Git`）”作为一等导出出口？ | 倾向**是**（可一次性消灭 `slot_id` 注释模板与外部 Git 文档的双轨映射） |

---

## 7. 若决议通过后的实施路线图预览

待第 6 节关键议题拍板并正式将本 ADR 状态转为 `Accepted` 后，建议按 3 个独立可验证波次推进：

- **Wave A — 核心底座与规范冻结**：
  - 冻结 `DocType` Schema v2 与 Blueprint DSL v2，同步更新内置 5 大模板；
  - 新建纯 Go `pkg/repomap/`（含 `Tree` / `Modules` / 纯 Go `.proto` AST）；
  - 重构 `pkg/verifier/` Gate 1 为物理真实层 `SandboxReader` + `snippet_hash`；
  - 重构 `pkg/drift/` 为 `git diff -U0` hunk + `snippet_hash` 无 AST 判定。
- **Wave B — 执行引擎与数据模型 Clean-Slate 收敛**：
  - 抽象 `pkg/agent/` SPI 并迁入 `OpenCodeRunner`；
  - 瘦身 `services/generation_service.go` 与 `models/`（移除 `archdoc_code_ir_facets` 表、CGO `treesitter/`、`pkg/codeir/slice.go` 及废弃的 Push 模块）；
  - 验证全仓 3 入口实现 **`CGO_ENABLED=0 make build`** 纯 Go 静态构建。
- **Wave C — 极简前端与端到端回归**：
  - 重构 `DocTypeEditorDrawer` / `BlueprintVisualEditor` / `BlueprintSourceEditor`（移除 `ir_facets` / `token_budget` / 工具开关，新增 `acceptance_criteria` 与折叠 `focus_globs`）；
  - 更新 `GenerateTaskModal`、`TaskCenterPage` 与 `AdminLLMConfigPage`；
  - 退役 `02-code-ir-facets-subscription-guide.md`，完成全量 `make test` / `make lint` / `make lint-arch` 与代表仓库实测验收。
