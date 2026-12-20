# v2 Git-first 架构演进评估与改造蓝图

- **文档编号**：`06-v2-git-first-evolution-blueprint.md`
- **文档版本**：v1.0.0-draft
- **编制日期**：2026-12-20
- **所属模块**：`archdoc`（服务名 `Code-Archdoc` / `code-archdoc-server`）
- **文档状态**：v2 架构演进基线草案（指导 `ADR-12` ~ `ADR-14` 设计与立项，**不替代已冻结的 v1 [`01-system-architecture.md`](./01-system-architecture.md) ~ [`05-database-schema.md`](./05-database-schema.md) 专篇**）
- **关联文档**：
  - [`00-north-star-vision.md`](../01-features/00-north-star-vision.md)（AI 时代架构文档北极星愿景与工程宪章）
  - [`02-docs-as-code-repo-spec.md`](../01-features/02-docs-as-code-repo-spec.md)（联邦代码仓拓扑与 Docs-as-Code 规范基线 v1.0 草案）
  - [`01-system-architecture.md`](./01-system-architecture.md)（v1 系统总体架构与包分层治理）
  - [`ADR-12`](../05-adr/12-git-backed-document-versioning-and-branching.md)（文档 Git 化托管、多分支基线与 `Graduate to Git` 演进提案）

---

## 1. 核心架构研判：不需要重写，也不做休克式大重构

对照新版北极星愿景 [`00-north-star-vision.md`](../01-features/00-north-star-vision.md) 与当前工程基线，明确给出如下架构判断：

> **演进总策略：「核心引擎零重写复用 + 局部结构性重构（约 15%–20% 存量）+ 同仓多入口增量新建 + 主动冻结 Web 重编辑扩张」。**

该项目发生的变化是**架构重心转移**（而非代码质量失效）：从 v1 的 **「以 Web 工作台和 PG 为中心的单仓文档生产工具（DB-centric）」**，升维为 v2 的 **「以联邦 Git 为长期唯一事实源、以 PG 轻量图谱/混合检索为只读索引与临时审校面、以 MCP + CI 门禁为主消费面的跨百仓 AI 护栏（Git-first）」**。

如果选择推翻重写，将直接损失约 2 万行经过测试与架构防腐验证的纯 Go 解析/校验/漂移引擎及完整多语言安全底座，且耗时数月重新造轮子风险极高。

---

## 2. 存量工程资产盘点（量化依据）

截至 2026-12-20，代码库已沉淀约 **10.8 万行**高纪律工程代码：

| 代码域 | 估算规模 | 复用与演进定位 |
| :--- | :---: | :--- |
| **后端业务与引擎 Go 代码（非测试）** | ~5.2 万行 | 其中 `pkg/*` 纯引擎占 ~2.0 万行，`services/` 占 ~2.1 万行，`models/` + `handlers/` + `config/` 占 ~1.1 万行 |
| **后端测试代码（`*_test.go`）** | ~2.4 万行 | 覆盖核心引擎单测、隔离库测试与端到端场景回归 |
| **前端微前端工程（`frontend/src` TS/TSX）** | ~3.25 万行 | 支撑现有 Canvas Studio、RefDoc Studio、架构树、漂移雷达与质量看板 |

### 三大高价值可复用资产

1. **受益于 `Makefile` `lint-arch` 红线的纯领域引擎（~2 万行，零 DB / Gin 耦合）**：
   - `pkg/codeir/`（~7,154 行）：含 100% 精确率的纯 Go `.proto` AST 提取器（`extractor_proto.go`）、严格隔离在 `treesitter/` 的 C/C++/Java/Python CGO 解析器与跨模块依赖推导——正是北极星「CI 轻量抽取 CLI」最难构建的底层核心；
   - `pkg/verifier/`（~1,583 行）+ `pkg/security/`（~344 行）：符号存在性校验、Mermaid 语法门禁、明文凭据/高熵拦截——可直接作为 CI MR 门禁中首批开启红线阻断的确定性规则引擎；
   - `pkg/refdoc/`（~1,565 行）：纯 Go Markdown 标题/虚拟分块切片器与统一 Token 估算器——可直接复用于索引层文档 Chunking 管线；
   - `pkg/drift/`（~1,357 行）：基于 `DiffNameStatus` 与符号指纹的两阶段精准漂移算法——直接支撑「定期漂移巡检（Drift Audit）」；
   - `pkg/llm/`（~4,387 行）+ `pkg/opencode/`（~2,120 行）+ `pkg/sandbox/`（~751 行）：成熟的 LLM 客户端、防提示词注入数据栅栏、只读 OpenCode 桥接与安全路径访问器。
2. **天然承接北极星「冷启动」与「逆向 SSOT」战场**：存量 100+ 服务遵循「童子军原则」逆向梳理，现有 L1+L2 反推与审校链路正是补齐初始文档的主力工具。
3. **关键扩展钩子已提前预埋**：`pkg/publisher` 已抽象 `PublishSink` 接口；`archdoc_documents`、`archdoc_repo_snapshots`、`archdoc_repo_remote_heads` 等联合唯一索引已预留 `ref_name` 分支维度。

---

## 3. Git-first 终局架构与 PostgreSQL 三类职责收敛

确立终局原则：**联邦 Git 仓库是长期唯一事实源（SSOT）；PostgreSQL 逐步收敛为「可重建的只读投影/MCP 源 + 短暂的临时编辑/审校工作态 + 平台运营治理态」，不再承担永久文档主库职责。**

```mermaid
flowchart TB
    subgraph GitSSOT["联邦 Git 仓库 (长期唯一事实源 SSOT)"]
        direction LR
        ArchSys["arch-system/<br/>(catalog / glossary / manifest)"]
        ArchSub["arch-subsys-*/<br/>(跨服务时序 / 状态机 / ADR)"]
        SvcRepo["svc-*/docs/ & AGENTS.md<br/>(活文档 / ADR / proposals)"]
    end

    subgraph Pipeline["无状态 CLI 与编排管道 (cmd/archdoc-cli)"]
        Indexer["CI 抽取器 / Linter<br/>(复用 pkg/codeir + refdoc + verifier)"]
        Gate["CI/CD MR 一致性门禁<br/>(静默 -> 告警 -> 红线阻断)"]
    end

    subgraph PG["PostgreSQL (非永久文档主库，三类正交职责)"]
        direction LR
        RO["1. 只读投影与索引源<br/>(pgvector + BM25 + nodes/edges)<br/>可随时从 Git 全量重建"]
        Tmp["2. 临时编辑与审校工作态<br/>(冷启动草稿 / 批注 / Code IR 缓存)<br/>PR 合入即归档清理"]
        Ops["3. 平台运营与治理元数据<br/>(LLM 配置 / Token / 4 项硬指标 / 审计)"]
    end

    subgraph Consume["主消费面与冷启动入口"]
        direction LR
        MCP["MCP Server (cmd/archdoc-mcp)<br/>search / trace_impact / read_doc"]
        IDE["IDE Agent (OpenCode)<br/>/sync-doc 同 PR 演进"]
        Web["Web 控制台 (cmd/archdoc-server)<br/>冷启动反推 / 治理 / 漂移与指标看板"]
    end

    GitSSOT -->|"PR / Merge 事件"| Indexer
    GitSSOT -->|"PR 检查"| Gate
    Indexer -->|"增量索引 (repo, commit_sha)"| RO
    RO --> MCP
    MCP --> IDE
    MCP --> Gate
    IDE -->|"同 PR 原子提交"| GitSSOT
    Web --> Tmp
    Web --> Ops
    Tmp -->|"Verifier 门禁 + Graduate to Git MR"| GitSSOT
    Web -.->|"只读消费"| RO
```

### 3.1 Git 与 PostgreSQL 职责切分矩阵

| 层次 / 角色 | 存储载体 | 生命周期与可重建性 | 承载核心数据 | 服务对象 |
| :--- | :--- | :--- | :--- | :--- |
| **长期唯一事实源（SSOT）** | **联邦 Git 仓库** | **永久、强版本化**（随分支 / Tag / `Release Manifest` 冻结） | 定稿架构文档、ADR、`.proto` 契约、状态机、Runbook、`AGENTS.md` | 人类工程师、IDE Agent、Git PR 评审 |
| **1. 只读投影与检索源** | PostgreSQL | **派生、可随时从 Git 全量重建** | `pgvector` + BM25 文档切片、轻量图谱 `nodes/edges`、`Release Manifest` 映射、`git_synced` 只读参考文档镜像 | **MCP Server**、CI MR 门禁、门户只读浏览 |
| **2. 临时编辑与审校工作态** | PostgreSQL | **短暂态**（PR 合入移交后即归档/清理） | 冷启动反推草稿、Canvas Studio 审校修订与批注篮、Chat 精修会话、异步生成任务队列、`Code IR` 缓存索引 | 存量冷启动、离线漂移修复、未脱敏草稿隔离 |
| **3. 平台运营与治理元数据** | PostgreSQL | **长期运营态**（不适合入 Git） | LLM 配置与加密 APIKey、Token 成本日志、4 项北极星硬指标、巡检/Outbox 调度状态、`commonAudit` 审计日志 | 管理员、架构委员会、效能度量看板 |

### 3.2 文档生命周期反转对照

- **v1（DB-centric 旧模式）**：`PG 草稿 → PG 审批定稿（长期驻留 PG）→ 同步落盘本地 publish_dir`
- **v2（Git-first 新模式）**：`PG 临时草稿/审校（或 IDE 直接起草）→ Verifier 硬门禁 → 提 PR 合入 Git（正式 SSOT）→ Git Merge 触发 CI Indexer 写入 PG 只读索引 → 供给 MCP 与 MR 门禁消费`（PG 临时会话标记已移交 Git 并归档）。

---

## 4. 三大深层架构张力与结构性解法

| 张力维度 | 矛盾本质 | 结构性解法 |
| :--- | :--- | :--- |
| **张力 1：SSOT 路线裂缝** | [`00-north-star-vision.md`](../01-features/00-north-star-vision.md) 要求工程师在 IDE 用 `/sync-doc` 改文档并与代码**同 PR 原子提交**（Git SSOT）；而早期 `ADR-12` 草案延续 v1 惯性，主张 PG 长期持有 SSOT、业务仓写死 `DO NOT EDIT MANUALLY` | **全面对齐 Git-first + `Graduate to Git` 移交机制**：显式划清「原生/已移交 Git 活文档（Git SSOT，允许 IDE 同 PR 修改）」与「过渡期受管反推草稿（PG 临时工作态）」，绝不强迫工程师回 Web 改已入仓活文档 |
| **张力 2：重 Web 工作台惯性** | 当前 `services/`（21.4k）+ `frontend/`（32.5k）占全仓一半以上体量，集中在 Web 重度编辑交互；而北极星高频消费发生在 **IDE（OpenCode + MCP）** 与 **Git PR（CI 门禁）** | **战略做减法**：立刻冻结 Canvas Studio / RefDoc Studio 的复杂编辑功能扩张（绝不开发 Web ↔ Git 双向同步编辑器）；Web 前端明确转型为「架构治理控制台 + 存量冷启动反推台 + 漂移/图谱/4 项硬指标看板」 |
| **张力 3：单重型二进制部署形态** | 当前 `main.go` 将 `frontend/dist`、Gin 服务、任务调度与 LLM 生成打成单个重进程，不适合塞进业务仓 CI Runner，也易与 800 人高并发只读 MCP 抢占资源 | **同仓多入口编译（不拆仓重写）**：复用同一 Go Module 与 `pkg/*`，逐步拆分 3 个入口：`cmd/archdoc-server`（控制面与冷启动反推）、`cmd/archdoc-cli`（无状态 CI Linter/抽取/门禁）、`cmd/archdoc-mcp`（极简高可用只读 MCP Server） |

---

## 5. 全项目模块改造分级矩阵

| 处理策略 | 涉及模块 / 文件路径 | 具体改造动作 |
| :--- | :--- | :--- |
| **直接复用（零重构）** | `pkg/codeir/`、`pkg/verifier/`、`pkg/security/`、`pkg/refdoc/`、`pkg/llm/`、`pkg/opencode/`、`pkg/sandbox/` | 严格坚守 `lint-arch` 零 DB / Gin 耦合红线，直接作为 `archdoc-cli` 与 `archdoc-server` 共享内核 |
| **局部结构性重构（中等改动）** | `models/module.go`、`services/branch_service.go`<br>`pkg/publisher/fs_sink.go`、`pkg/publisher/renderer.go`<br>`pkg/drift/code_drift.go`、`services/drift_service.go`<br>`models/reference_doc.go`、`services/ref_doc_service.go`<br>`main.go` | 1. 放开单仓单分支限制（`archdoc_repo_modules` 补 `ref_name`，新增受管多分支与 `Release Manifest` 表）；<br>2. 发布渲染改造为目标感知（`code_bench` / `central_git` / `business_repo` 相对源码行号链接）+ 异步 Outbox；<br>3. 漂移引擎补充受管文档路径过滤与双 SHA 隔离，防自触发漂移死循环；<br>4. `ReferenceDoc` 扩展 `origin=git_synced` 只读镜像；<br>5. 演进为 `cmd/` 多入口构建结构 |
| **增量新建（北极星核心增值）** | 新包：`pkg/frontmatter/`、`pkg/graph/`、`pkg/retrieval/`、`pkg/gitprovider/`<br>新表（沿用 `archdoc_` 前缀）：`archdoc_index_chunks`（`pgvector` + BM25）、`archdoc_graph_nodes`、`archdoc_graph_edges`、`archdoc_release_manifests`<br>新入口：`cmd/archdoc-cli`、`cmd/archdoc-mcp`<br>研发流：`/sync-doc` 指令 & MR 门禁模板 | 对应规划中的 `ADR-13`（索引层）与 `ADR-14`（消费层）；与现有 22 张表及 Studio 业务低耦合，可并行立项与试点验证 |
| **功能冻结 / 逐步收缩** | Canvas Studio / RefDoc Studio 复杂重编辑扩展、非必要的 Web 端交互堆砌 | 保持稳定可用以支撑冷启动与审校，不再追加主力研发做重编辑；前端增量聚焦治理配置、影响面图谱与 4 项硬指标看板 |

---

## 6. 三阶段平滑演进与 3 个关键工程避坑

### 6.1 共存 → 移交 → 终局三阶段过渡

1. **共存期（0–3 个月）**：试点子系统（10–15 仓）直接走 **Git SSOT → CI 抽取 → PG 只读索引 → MCP**；存量未迁移仓继续使用现有 `code-archdoc`，其定稿产物同步投影至同一套 PG 只读索引，对外由 **MCP 统一暴露**。
2. **移交期（3–6 个月）**：为反推工作台补齐 **「冷启动生成 → 审校定稿 → 提 MR 移交 Git（`Graduate to Git`）」** 能力。老服务文档合入业务仓 `docs/` 后，自动从「PG 托管态」切换为「Git 只读索引态」。
3. **终局期（6–12 个月）**：主力服务全部以 Git 为 SSOT，PG 稳定收敛在「只读索引/图谱（MCP 源）+ 临时反推/巡检草稿态 + 平台运营治理态」。

### 6.2 必须提前避开的 3 个工程坑

1. **未脱敏草稿绝不跳过 PG 临时态与 `Verifier` 直接入 Git**：保留 PG 临时工作态的价值在于保障草稿权限隔离（`SC-12`），并确保明文凭据 / 高熵拦截（`SC-04`）在提 PR 写入 Git 前 100% 阻断，防止敏感信息永久污染 Git 历史。
2. **`slot_id` / 证据锚点 / 批注篮逐步「去重表化」**：文档移交 Git 后允许工程师自由编辑，永久元数据改由 YAML Frontmatter 1.0 承载，源码证据改写为仓内相对路径 + 行号/符号引用并由 CI 动态校验；PG 的槽位锁定与批注篮仅服务于临时冷启动/审校会话，合入 Git 后即完成使命，无需强行回写同步。
3. **共享 PostgreSQL 能力与负载前置核实**：立项 `ADR-13` 前须先核实当前与 `code-bench` 共用的 PG 实例是否允许安装 `pgvector` 及中文全文检索扩展（如 `zhparser` / `pg_trgm` / BM25 插件），以及是否能承受 800 人规模的高频 MCP 读流量。

---

## 7. 独立拆仓触发边界与 ADR 演进衔接

### 什么情况下才需要另起炉灶 / 独立拆分？

- **决定彻底废弃现有 Web 反推审校平台**，仅保留手工/Agent 写 Docs-as-Code + CI 抽取 + MCP + 门禁（即便如此仍应抽离复用 `pkg/codeir`、`pkg/verifier`、`pkg/security`）；
- **共享 PostgreSQL 基础设施受限**（禁止安装向量/全文扩展，或运维禁止高频 MCP 读流量落入业务共享库）：此时应拆分**独立只读索引数据库实例**，仍无需重写业务代码。

### 后续 ADR 衔接规划

1. **[`ADR-12`](../05-adr/12-git-backed-document-versioning-and-branching.md)**（源头层与移交机制）：对齐 Git-first 与 `Graduate to Git`、多分支基线（`F-20`）、联邦上位架构仓只读镜像与 `Release Manifest`；
2. **`ADR-13`（规划中 — 索引层）**：基于 PG 实现 `cmd/archdoc-cli` 自动化抽取、`pgvector` + BM25（RRF）混合检索及 `nodes/edges` + `Recursive CTE` 3–5 跳轻量图谱；
3. **`ADR-14`（规划中 — 消费层）**：建设独立入口 `cmd/archdoc-mcp`（`search_architecture` / `trace_impact` / `read_doc`）、分发 `/sync-doc` 标准指令与三步走 CI MR 一致性门禁。
