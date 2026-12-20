# AI 时代架构文档体系北极星愿景与工程宪章 (North Star Vision)

- **文档编号**：`00-north-star-vision.md`
- **文档版本**：v1.0.0
- **编制日期**：2026-12-20
- **所属模块**：`archdoc`（服务名 `Code-Archdoc` / `code-archdoc-server`）
- **文档状态**：北极星宗旨（长期战略基线，指导 v2 演进；**不替代已冻结的 v1 SDD 契约与 `M1~M17` 验收标准**）
- **关联文档**：
  - [`01-feature-matrix.md`](./01-feature-matrix.md)（v1 特性清单矩阵与工程基座）
  - [`02-docs-as-code-repo-spec.md`](./02-docs-as-code-repo-spec.md)（联邦代码仓拓扑与 Docs-as-Code 规范基线 v1.0 草案）
  - [`06-v2-git-first-evolution-blueprint.md`](../02-design/06-v2-git-first-evolution-blueprint.md)（v2 Git-first 架构演进评估与改造蓝图）
  - [`ADR-12`](../05-adr/12-git-backed-document-versioning-and-branching.md)（文档 Git 化托管、多分支基线与 `Graduate to Git` 演进提案）
  - [`03-ai-era-vision-presentation.md`](../06-ops/03-ai-era-vision-presentation.md)（管理层与架构委员会宣讲底稿归档）

---

## 1. 核心宗旨与范式跃迁

面向 **800 人研发规模、100+ 独立服务仓、整机 / 子系统 / 模块三级工控架构** 的现实约束，`code-archdoc` 的长期北极星宗旨是将架构文档从「给人看的静态资产 / 单仓反推工具」演进为 **「驱动大规模研发的动态 AI 护栏」**。

| 演进维度 | v1 阶段（现状基座 `M1~M17`） | v2 北极星目标 |
| :--- | :--- | :--- |
| **核心定位** | 单仓代码设计文档反推与人机协同审校工作台 | 覆盖整机—子系统—模块三级的动态 AI 架构护栏 |
| **服务对象** | 研发与架构师阅读、评审与本地维护 | 人类工程师 + 编程 Agent（如 OpenCode）+ CI/CD MR 门禁 |
| **资产形态** | PG 编排与审校态 + 本地 `publish_dir` / `ref_docs` | 联邦式三层 Docs-as-Code（SSOT）+ 自动化轻量图谱与混合检索 |
| **跨仓视野** | 单仓 / Monorepo 模块级与四级架构树参考文档 | 跨百仓多跳影响面雷达（MCP Server）+ Release Manifest 版本锁定 |
| **维护闭环** | 代码反哺文档（反推 + 审校 + 漂移感知） | 「设计起草 → 规格编码 → 提交反哺 → CI 门禁」4 步双向自愈闭环 |

四大核心关键词：**Docs-as-Code（SSOT）**、**轻量图谱 + 混合检索**、**MCP 跨仓雷达**、**双向自愈闭环**。

---

## 2. 破局原则：单一方案在超大规模工控场景下均会失效

技术路线不是「纯 Docs-as-Code」与「向量库 / 知识图谱」的二选一，而是 **数据底座与消费引擎的上下游协同关系**。

| 单一方案 | 核心价值 | 在百仓工控场景下的致命短板 |
| :--- | :--- | :--- |
| **纯 Everything as Code（树状入库）** | 解决单仓版本同步与编码上下文 | 存在**跨仓视野盲区**，受限于上下文窗口，无法回答跨层影响面（如底层总线周期变更影响哪些上层子系统安全联锁） |
| **纯向量化（RAG）** | 解决自然语言语义相似度检索 | 缺乏精确拓扑推理，面对工控系统的**调用链、状态机流转、安全联锁与硬件映射**极易产生幻觉或漏检 |
| **纯人工知识图谱** | 理论上具备精确关系表达 | 800 人高频提交下维护成本不可承受，数月内必然沦为过时且误导 AI 的「僵尸库」 |

**北极星破局结论**：以 **Docs-as-Code 作为唯一的单一事实源（SSOT）**，在其上通过 **CI/CD 自动化构建「轻量级图谱 + 混合检索」索引层**，并通过 MCP 与门禁供给 AI 与研发流程消费。

---

## 3. 顶层三层演进架构（源头—索引—消费）

```mermaid
flowchart TB
    subgraph Source["第一层：源头层（解决“真”与“新”）"]
        direction LR
        ArchSys["整机级顶层架构仓<br/>arch-system/<br/>(catalog.yaml / 全局术语 / 全局 ADR)"]
        ArchSub["子系统级架构仓 / 元仓<br/>arch-subsys-*/<br/>(跨服务时序 / 状态机 / 实时性约束)"]
        SvcRepo["服务 / 模块代码仓<br/>svc-*/docs/<br/>(模块设计 / 状态机 / Runbook / AGENTS.md)"]
    end

    subgraph Index["第二层：索引层（解决“连”与“查”）"]
        direction LR
        CIExtract["CI 轻量抽取 CLI<br/>(解析 Frontmatter / .proto / 依赖边)"]
        PGStore["PostgreSQL 单库统一存储<br/>pgvector + BM25 (RRF 混合检索)<br/>nodes/edges 表 + Recursive CTE (3-5 跳)"]
        Baseline["Release Manifest 基线锁定<br/>(整机发版 Commit 强绑定，杜绝串版)"]
        CIExtract --> PGStore
        Baseline -.-> PGStore
    end

    subgraph Consume["第三层：消费层（解决“用”）"]
        direction LR
        MCP["MCP Server（3 个核心工具）<br/>search_architecture / trace_impact / read_doc"]
        IDE["IDE 编程 Agent (OpenCode)<br/>跨仓外脑"]
        Gate["CI/CD MR 一致性审查门禁<br/>(静默 -> 告警 -> 红线阻断)"]
        Ops["跨团队排障与新人冷启动<br/>(一键串联上下游 Runbook)"]
        MCP --> IDE
        MCP --> Gate
        MCP --> Ops
    end

    Source -->|"Git 事件触发 / PR 评审合入"| CIExtract
    PGStore --> MCP
```

### 3.1 源头层设计：联邦式三层分治与 AI 友好结构化

物理存放严格对齐**评审权与变更频率**，避免全塞单仓导致天天冲突，也避免全散落服务仓丢失整机视角：

1. **物理三层拓扑**：
   - **整机 / 全局级** → 顶层架构仓 `arch-system/`（含 `catalog.yaml` 总索引、全局术语表、全局 ADR），由总架构师强管控；
   - **子系统级** → 子系统架构仓或元仓 `arch-subsys-<name>/`（含跨服务时序图、状态机、实时性约束），归属子系统架构师与服务 TL；
   - **服务 / 模块级** → 对应服务代码仓 `svc-<name>/docs/`（与 `src/` 平级，同分支、同 PR 评审），承载高频变更的模块设计、状态机与 Runbook。
2. **三大逻辑统一机制**：
   - **逻辑 ID 替代相对路径**：通过 YAML Frontmatter 声明全局唯一 `id` 与 `depends_on`，消除跨仓死链；
   - **CI 自动聚合统一门户**：工程师分仓维护，统一门户自动聚合展示为完整目录树；
   - **Release Manifest 锁定基线**：将顶层/子系统架构仓与各服务仓的 Commit 纳入整机发版清单，确保查到的文档与现场固件/软件版本严格一致，杜绝跨版本串版。
3. **四项 AI 友好结构化改造**：
   - **文本化图表（Diagram as Code）**：淘汰 Visio / PPT 截图，统一采用 Mermaid / PlantUML / C4 DSL，兼顾可读渲染、Git Diff 评审与 AI 上下文消费；
   - **强制元数据（YAML Frontmatter）**：核心文档头部声明 `id`、`layer`、`subsystem`、`owner`、`depends_on`、SIL 等级等字段，由 CI Linter 硬卡点，作为自动建图燃料；
   - **沉淀架构决策记录（ADR）**：补齐代码无法表达的「意图盲区」，记录为什么这样设计、实时性约束、内存禁忌与不可触碰的红线；
   - **仓级 AI 导航文件（`AGENTS.md`）**：百仓标配，控制在百行以内，极简声明本仓职责边界、构建命令与绝对禁忌，减少 Agent 盲目扫仓造成的 Token 浪费与幻觉。

### 3.2 索引层设计：“局部靠 `grep`，全局靠 MCP”的极简技术栈

- **明确边界**：在单仓内部，本地 `grep` 往往比 RAG 更精确；但跨百仓时纯 `grep` 受限于物理边界（本地通常仅拉取 1–2 个仓）、多跳拓扑追踪（2–3 跳易漏检）、术语语义鸿沟（如「急停 / E-Stop / STO」）与多版本隔离成本。定位清晰为：**仓内靠 `grep`，仓外调 MCP**。
- **拒绝重型工程**：上百个服务、数千篇核心文档规模下，不引入 Neo4j 等独立图数据库或独立向量库组件，直接复用 **PostgreSQL 单库**：
  - **混合检索**：`pgvector` 向量检索 + BM25 全文检索（RRF 融合排序）；
  - **轻量图谱**：同库维护 `nodes` / `edges` 点边表，基于原生 SQL `Recursive CTE` 实现毫秒级 3–5 跳影响面追踪；
  - **自动构建**：Git 合并事件触发 CI 轻量抽取 CLI 解析 Frontmatter、`.proto` 契约与依赖边，零人工维护图谱。

### 3.3 消费层设计：嵌入研发主干而非孤立问答机器人

建设目标绝不是做一个网页版聊天机器人，而是通过 **MCP 协议** 暴露 3 个极简核心工具，直接嵌入研发关键路径：

| MCP 工具名 | 核心职责 | 典型消费场景 |
| :--- | :--- | :--- |
| `search_architecture` | 按关键词 + 语义 + 版本基线混合检索跨仓架构文档、契约与 ADR | Agent 编写方案时查找既有组件、术语与红线 |
| `trace_impact` | 基于轻量图谱执行 3–5 跳上下游影响面与依赖链追踪 | 修改底层接口 / 总线周期 / `.proto` 前评估受影响子系统 |
| `read_doc` | 按逻辑 ID 与基线版本精确读取指定完整文档或章节 | 读取上游设计文档、ADR 原文及跨子系统排障 Runbook |

三大高 ROI 场景：**编程 Agent 跨仓外脑**、**CI/CD MR AI 架构审查员**、**跨团队排障与新人冷启动**。

---

## 4. 研发流 4 步闭环与 SSOT 分层治理边界

### 4.1 AI 辅助研发中的文档 4 步闭环

由人类把控 20% 架构意图与拍板决策，AI 承担 80% 扩写与同步负担：

```mermaid
flowchart LR
    S1["Step 1 设计起草<br/>(Spec-First)<br/>人写 5-10 行意图与约束<br/>AI 调 MCP 扩写设计稿与图"]
    S2["Step 2 规格编码<br/>(Doc-to-Code)<br/>锁定设计稿 + AGENTS.md<br/>驱动 Agent 生成骨架与单测"]
    S3["Step 3 提交反哺<br/>(Code-to-Doc)<br/>联调后执行 /sync-doc<br/>读 git diff 同步细节与错误码"]
    S4["Step 4 CI 门禁<br/>(Consistency Gate)<br/>MR 自动校验代码/设计/ADR<br/>贴出补丁建议或阻断破坏变更"]

    S1 --> S2 --> S3 --> S4
    S4 -.->|"漂移巡检 / 反馈闭环"| S1
```

### 4.2 SSOT 分层治理边界与三条工程铁律

「文档生成代码」与「代码生成文档」并行不悖的关键是按 **事实源（SSOT）分层治理**：

| 治理方向 | 事实源（SSOT） | 覆盖资产范围 | 在 `code-archdoc` 中的承载角色 |
| :--- | :---: | :--- | :--- |
| **文档驱动代码（正向）** | **文档 / 契约** | 业务意图、`.proto` / 总线契约、顶层状态机、全局 ADR 红线 | 联邦上位架构仓作为上游权威源，同步入平台供引用与门禁校验 |
| **代码反哺文档（逆向）** | **代码实现** | 内部类/函数结构、实际错误码、配置默认值、排障 Runbook | `code-archdoc` 现有 L1 Code IR 抽取与 L2 反推引擎的主战场 |

**三条工程铁律**：
1. **能引用绝不抄写**：强 Schema 字段由 CI / 引擎自动渲染，严禁手工复制粘贴导致漂移；
2. **同 PR 原子提交**：杜绝「先合代码、下周补文档」的滞后模式；
3. **定期漂移巡检（Drift Audit）**：由离线 Agent / 巡检任务定期比对核心服务代码与文档，自动发现过期内容并触发更新或提清理 MR。

---

## 5. `code-archdoc` 现状基座与北极星能力映射

下表建立北极星蓝图与当前已落地工程（`M1~M17`、`F-01~F-38`）的显式映射，明确哪些已具备、哪些属于后续 v2 演进缺口：

| 层次 | 北极星能力项 | 当前 `code-archdoc` 现状基座（`M1~M17`） | 缺口与目标承载 ADR |
| :--- | :--- | :--- | :--- |
| **源头层** | 联邦三层文档拓扑与 Git 版本托管 | 已具备 PG 编排态 + 本地 `publish_dir`（`ADR-03`）、`ReferenceDoc` 本地 `v1..vN.md`（`ADR-10/11`）、单仓分支切换（`ADR-07`） | 缺少统一文档 Git 仓、多分支并存（`F-20`）、业务仓 MR 回推（`F-17`）与联邦架构仓接入 → **[`ADR-12`](../05-adr/12-git-backed-document-versioning-and-branching.md)** |
| **源头层** | Release Manifest 整机发版基线 | 表结构已预留 `ref_name`，尚未支持整机级发版清单聚合锁定 | 需纳入 `Release Manifest` 模型与跨仓基线绑定 → **`ADR-12`** |
| **源头层** | 结构化改造（Mermaid / Frontmatter / ADR / `AGENTS.md`） | 已内置 `DocType` 四文件注册表、`agents-context` 类型、Mermaid 门禁（`F-07`）与发布 Frontmatter 写入（`D-02`） | 需统一跨仓 `id`/`depends_on`/`layer`/`SIL` Frontmatter 1.0 规范与 CI Linter → **`ADR-12`** |
| **索引层** | 自动化依赖抽取与轻量图谱（`nodes/edges`） | 已具备单仓/模块级 L1 Code IR 与 `module_context` 依赖边（`ADR-04`） | 缺少跨百仓统一抽取 CLI 与 PG `nodes/edges` + `Recursive CTE` 多跳图谱 → **`ADR-13`（规划）** |
| **索引层** | PG 混合检索（`pgvector` + BM25 RRF） | 已共用平台 PostgreSQL 实例，暂无文档向量化与跨仓混合检索 | 需在共享 PG（或隔离 Schema/前缀表）构建切片向量与全文混合检索 → **`ADR-13`（规划）** |
| **消费层** | MCP Server 跨仓雷达（3 核心工具） | 已可选接入只读 OpenCode CLI 执行单仓深度反推（`ADR-08`），尚无对外 MCP 服务 | 需新建只读 MCP Server 暴露 `search_architecture` / `trace_impact` / `read_doc` → **`ADR-14`（规划）** |
| **消费层** | `/sync-doc` 反哺闭环与 CI MR 一致性门禁 | 已具备双维漂移雷达（`F-12`）、增量刷新、审阅批注篮与无状态参考文档精修（`ADR-06/11`） | 需补齐标准 `/sync-doc` 研发指令、MR AI 审查门禁与三步走策略 → **`ADR-14`（规划）** |
| **治理层** | 质量度量和组织防反弹 | 已具备 Golden Sample 评测与修改率/采纳率/Token 成本度量看板（`F-26`、`F-27`） | 需对齐北极星 4 项工程硬指标（同步率、审查采纳率、MCP 调用率、契约缺陷占比） |

---

## 6. 组织推广策略、12 个月演进路线图与工程硬指标

### 6.1 务实推广与防反弹策略
1. **存量推行「童子军原则」**：严禁下达运动式全量补文档指令（避免制造应付差事的低质量文本污染索引）。新服务增量强制规范；存量服务改到哪块代码顺手借助 AI 逆向梳理并补齐哪块，优先覆盖变更最频繁的 **Top 20% 核心服务**。
2. **门禁推行「三步走」**：
   - **静默观测**（2–4 周）：后台运行并调优误报率；
   - **建议告警**（1–2 个月）：在 MR 中贴出非阻断建议并收集一线反馈；
   - **红线阻断**：仅对高确定性、高危害规则（如跨子系统 `.proto` 破坏性变更、明文凭据泄漏）开启硬阻断。
3. **重塑架构师角色**：从「画 PPT + 人肉参加所有评审」转向维护顶层 `AGENTS.md`、核心 ADR 红线与 AI 审查规则库，借助 AI 将架构经验规模化复用到每一次代码提交。

### 6.2 12 个月三阶段演进路线图

```mermaid
flowchart LR
    P1["第一阶段（0–3 个月）<br/>Docs-as-Code 落地与试点<br/>选 1 核心子系统（10–15 服务）<br/>定稿规范 1.0 + 同 PR 评审"]
    P2["第二阶段（3–6 个月）<br/>自动化索引与跨仓雷达<br/>扩至 3–5 子系统<br/>CI 抽取 + PG 混合检索/图谱 + MCP + 多基线"]
    P3["第三阶段（6–12 个月）<br/>全面推广与双向闭环<br/>800 人全面铺开 + 分发 /sync-doc<br/>三步走 MR 门禁 + 漂移巡检自愈"]

    P1 --> P2 --> P3
```

### 6.3 度量体系：4 项工程硬指标（拒绝虚荣指标）

坚决不考核「文档总数」「写了多少字」等虚荣指标，核心盯紧以下 4 项硬指标：

| 指标名称 | 衡量维度 | 治理阈值 / 动作 |
| :--- | :--- | :--- |
| **代码—文档同步率** | 文档鲜活度 | 持续追踪核心服务变更与受关联文档同周期更新比例 |
| **AI 架构审查采纳率** | 门禁信噪比 | **低于 50% 立即暂停扩展并调优规则**，防止噪音导致团队无视 |
| **MCP 跨仓有效调用率** | 跨仓赋能度 | 度量 Agent 与开发者在跨服务设计/排障中实际依赖 MCP 证据的频次 |
| **跨服务契约类集成缺陷占比** | 最终业务结果 | 验证动态护栏是否真正降低跨子系统联调与接口变更事故 |

### 6.4 后续启动拍板事项
1. 选定第一阶段试点的 **1 个核心子系统**及牵头负责人；
2. 由架构委员会基于 [`02-docs-as-code-repo-spec.md`](./02-docs-as-code-repo-spec.md) 草案定稿 **仓库拓扑、Frontmatter 1.0、ADR 与 `AGENTS.md` 规范**；
3. 按 [`06-v2-git-first-evolution-blueprint.md`](../02-design/06-v2-git-first-evolution-blueprint.md) 确定的 **Git-first 终局原则（代码仓为主 + PG 只读索引/临时审校/运营治理）**，依 [`ADR-12`](../05-adr/12-git-backed-document-versioning-and-branching.md) → `ADR-13` → `ADR-14` 顺序推进原型立项与 SDD 契约冻结。
