---
id: "doc://archdoc/code-archdoc/adr/16"
title: "文档生成前置交互对齐与引导式设计起草架构"
layer: service
subsystem: archdoc
service: code-archdoc
doc_kind: adr
status: active
owner: "code-archdoc 模块负责人"
---

# ADR-16　文档生成前置交互对齐与引导式设计起草架构

- **日期**：2027-01-02（定稿版，基线 `e951419`）
- **状态**：已采纳（`Accepted`）—— `OQ-1` ~ `OQ-5` 已拍板定稿，并通过第二轮代码级架构自审加固，可进入 SDD 契约冻结与 `M20` 实施
- **范围**：在既有 `code-archdoc` 反推生成能力上补齐**前置意图对齐**与**引导式预分析问答**，新增第 6 个内置模板 `feature-design`，同时兼容「现状反推」与「新特性 / 变更设计」两类写作场景
- **关联文档**：
  - [`00-north-star-vision.md`](../01-features/00-north-star-vision.md)（Step 1 `Spec-First` 设计起草与双向 SSOT 分层治理）
  - [`ADR-05`](./05-doctype-blueprint-dual-mode-editor.md)（`DocType` 蓝图化槽位契约与双模编辑器）
  - [`ADR-06`](./06-document-review-and-refine-studio.md)（Canvas Studio 审校、批注篮与精修工作台）
  - [`ADR-07`](./07-single-repo-branch-switch.md)（单仓目标分支切换）
  - [`ADR-10`](./10-arch-reference-docs-and-context-injection.md)（四层架构树参考文档与上下文注入）
  - [`ADR-15`](./15-agent-first-generation-and-ir-simplification.md)（单常驻 OpenCode、只读视图导出、逐槽位生成与不可关闭 Gate 4）

---

## 1. 背景与问题陈述

### 1.1 现状基座盘点

`ADR-15` 已完成 Agent-First 重构，系统当前具备以下可直接复用的高质量底座：

| 层次 | 现有能力 | 代码锚点 |
| :--- | :--- | :--- |
| **生成入口 UI** | 弹窗配置范围、分支、策略、模型、参考文档范围与 `1~N` 个 `DocType`，直接提交异步任务（`destroyOnClose` 销毁态） | [`GenerateTaskModal.tsx`](../../frontend/src/components/GenerateTaskModal.tsx) |
| **任务入参** | `GenerateTaskRequest` 仅含范围、分支、`DocType`、`Mode`、`Model`、`ExcludeRefDocIDs`，零用户意图输入 | [`generation_service.go`](../../services/generation_service.go) |
| **编排与并发** | `GenerationOrchestrator` 通过 `acquireOpenCodeSlot` 控制并发，复用 `ActiveLeaseManager` 保护沙箱与快照租约 | [`agent_generation.go`](../../services/agent_generation.go)、[`lease_manager.go`](../../services/lease_manager.go) |
| **只读视图导出** | `ExportReadOnlySubmoduleView`（无 `.git`、`git archive`）与 `ExportReadOnlyRefView`（内容寻址 `ref_views/v1_<digest>/`） | [`snapshot_views.go`](../../services/snapshot_views.go)、[`ref_doc_views.go`](../../services/ref_doc_views.go) |
| **运行时会话** | 单常驻 `opencode serve` 提供 `RunDocument`/`ContinueSession`/`SendChatTurn`/`Interrupt`；`ServeClient` 已有 `CreateSession`、`SwitchModel`、`DeleteSession` 与 `/api/event` SSE | [`client.go`](../../pkg/agent/opencode/client.go)、[`manager.go`](../../pkg/agent/opencode/manager.go)、[`types.go`](../../pkg/agent/types.go) |
| **模板与数据门禁** | 5 类内置 v2 模板（`seed.go` 幂等落盘）；23 张自有 `archdoc_*` 表；`archdoc_documents` 以 `(repo_id, subdirectory, ref_name, doc_type_slug)` 四元组唯一；Verifier 四级证据（含候选锚点与正文内联路径两阶段扫描）+ 不可关闭 Gate 4 | [`seed.go`](../../pkg/doctype/seed.go)、[`schema.go`](../../pkg/doctype/schema.go)、[`db.go`](../../models/db.go)、[`document.go`](../../models/document.go)、[`evidence_v2.go`](../../pkg/verifier/evidence_v2.go)、[`secret_gate.go`](../../pkg/verifier/secret_gate.go) |

### 1.2 核心痛点 (`P-1` ~ `P-4`)

| 编号 | 痛点现象 | 影响与根因 |
| :---: | :--- | :--- |
| **P-1** | **零意图盲写** | 触发弹窗无任何补充意图入口，所有背景与聚焦诉求只能等整篇文档生成完毕后，再进 `CanvasStudioPage` 逐段返工精修。 |
| **P-2** | **代码事实与人的意图未先对齐** | 尤其是新特性 / 变更设计场景，代码仓只存在「旧现状」，不存在「新设计意图」；若不先读码再针对性发问，AI 只能猜测边界与方案取舍，产生空泛或偏离预期的内容。 |
| **P-3** | **交互模式缺乏显式分层** | 现有界面标题与流程完全围绕「反推」设计，既未区分「低摩擦速出」与「深度共创」，也没有清晰的步骤心智模型（填想法 -> 看预分析与问答 -> 定蓝图 -> 正式生成）。 |
| **P-4** | **新特性设计的门禁、漂移与唯一键边界缺失** | Verifier Gate 1 默认对「候选锚点 + 正文反引号路径」两阶段均执行存在性校验，新特性方案必然包含尚未编码的新接口/新表/新文件；同时需明确 Drift 豁免、基线覆盖率分母排除及 `archdoc_documents` 唯一键演进路线。 |

### 1.3 本期边界与显式 Non-Goals

1. **不替代现有批量与常规反推低摩擦路径**：批量模式与常规一键反推继续保持零强制问答，仅增加可选的简洁补充说明（`user_brief`）。
2. **不做生成前开放式无限闲聊窗口**：交互采用受控的结构化「预分析 -> 问答卡片（上限 2 轮）-> 可编辑蓝图确认」流程，收敛明确、成本可控、决策可沉淀。
3. **Phase 1 不破坏 `archdoc_documents` 四元组唯一键**：一期通过 `ADR-07` 的分支切换能力承载特性分支设计文档；同分支多实例 RFC（引入 `doc_key` 五元组唯一键）作为 Phase 2 扩展点显式预留。
4. **不引入 CGO 或第二套 LLM 引擎**：全链路继续复用 `ADR-15` 单常驻 `opencode serve` 与纯 Go 零 CGO 工具链。

---

## 2. 候选方案评估与决策总览

### 2.1 候选方案对比

| 方案 | 核心做法 | 优点 | 缺点与风险 | 结论 |
| :--- | :--- | :--- | :--- | :---: |
| **方案 A：显式双模式 + 三步结构化向导 + 单表 + 三段式单 Session 接力** | 在现有触发弹窗顶层提供显式「直接反推 / 引导共创」双模式切换卡；引导共创采用 Step 1 -> Step 2 -> Step 3 向导；后端新增 1 张 `archdoc_pregen_sessions` 表，复用同一托管 OpenCode 会话串联预分析、正式生成与 Studio Chat | 与现有能力和界面自然融合；交互心智极度清晰；避免无边界闲聊；预分析成果无缝延续进正式生成与审校 | 需新增 1 张表、8 个轻量 API 与三步向导 UI 组件 | **已采纳** |
| **方案 B：仅在现有弹窗加一个隐藏折叠文本框** | 仅扩展可选 `user_brief` 字段，不做代码预分析与提问 | 改动极小 | 无法解决新特性设计时「人没想到关键边界、AI 没先对齐现状」的核心痛点（`P-2`），且界面感知弱（`P-3`） | 作为 Wave 1 附属能力吸收 |
| **方案 C：生成前内嵌自由多轮 Chat 对话框** | 直接把 `CanvasStudioPage` 的聊天输入框搬到生成弹窗里自由对话 | 实现直观 | 对话易发散、缺少代码证据锚定、决策难以结构化冻结与回溯，用户不知道什么时候该点「开始生成」 | **放弃** |
| **方案 D：另起独立 RFC 设计子系统** | 新建独立页面、独立数据模型与独立生成引擎 | 领域彻底隔离 | 与现有 `DocType`、`SnapshotService`、`GenTask`、`CanvasStudioPage` 大量重复，交付周期长且割裂研发体验 | **放弃** |

### 2.2 端到端流程总览

```mermaid
flowchart TB
    Entry["点击生成 / 设计起草"] --> Mode{"显式模式切换"}
    Mode -->|"直接反推 (快捷轨)"| Direct["配置范围 + 参考文档 + 1~N DocType + 可选补充说明"]
    Direct --> Task["创建异步 GenTask (逐槽位生成)"]

    Mode -->|"引导共创 (深度轨 / 单篇)"| S1["Step 1: 填写定位与初始想法"]
    S1 -->|"跳过问答直接生成"| Task
    S1 -->|"开始预分析与提问"| S2["Step 2: 只读探索源码/参考文档 + 结构化澄清问答 (上限 2 轮)"]
    S2 --> S3["Step 3: 编辑并冻结《写作蓝图与设计契约》"]
    S3 -->|"确认蓝图"| Task

    Task -->|"三段式复用同一 agent_session_id"| Studio["Canvas Studio 审校与 Chat 精修 (含立项决策回溯抽屉)"]
```

---

## 3. 界面与交互显式化设计（UX 核心规范）

为彻底消除「隐藏入口没人用、模式混淆不知道该点什么」的问题，界面与交互严格遵循 **「模式显式分层、步骤可见可控、随时可逃生回退」** 三项原则。全部 UI 组件复用 `@code/common` 的 `<Modal>`、`<Drawer>`、`StatusTag` 及 `theme.css` 的 `--color-*` 与 `--z-index-*` Token，遵守 `check-overlay-guard.mjs` 静态门禁。

### 3.1 显式双模式切换卡片

弹窗标题由「触发代码设计文档反推」演进为 **「代码文档生成与设计起草」**（`batchMode` 下保持「批量生成多模块 + 整仓分层文档」并锁定「直接反推」模式）。顶部并排展示两张等宽语义模式卡：

```text
+--------------------------------------+  +--------------------------------------+
| [闪电] 直接反推                       |  | [指南针] 引导共创                    |
| 现状速出 · 支持多选与批量             |  | 先析后问、定蓝图后生成 · 单篇深度    |
| 适合常规同步、刷新与定时补档          |  | 适合核心模块深挖、新特性与变更设计   |
+--------------------------------------+  +--------------------------------------+
```

交互联动规则：
- 默认保持「直接反推」，确保既有用户零学习成本；若选中带有 `default_interaction_mode: "guided"` 的模板（如新增 `feature-design`），自动引导切换至「引导共创」。
- 切换至「引导共创」时：
  - `DocType` 选择器自动切换为**单选**（聚焦单篇深度对齐）；
  - 弹窗宽度按需由 `width="lg"` 切换为 `width="xl"`，为 Step 2 问答卡片与 Step 3 蓝图预览提供充足空间；
  - 底部主按钮文案实时变为 **「开始代码预分析与提问 →」**。
- **未完成草稿自动恢复提示（已采纳 `OQ-4`）**：弹窗打开且非 `batchMode` 时自动查询 `GET /api/pregen-sessions/active?repo_id=&subdirectory=&ref_name=`；若检测到本人存在未确认草稿（`draft` / `awaiting_answers` / `blueprint_ready` / `failed`），在模式卡下方渲染显式恢复横幅「检测到未完成的引导共创草稿（Step X），继续或丢弃」，避免因 `destroyOnClose` 误关丢失进展。
- 「直接反推」模式下在模式与 `DocType` 之间新增轻量折叠项 **「补充关注点 / 写作说明（可选）」**（映射到 `user_brief.goal`），满足低摩擦补充诉求。

### 3.2 三步向导线框与状态流转

进入「引导共创」后，弹窗顶部固定显示三步进度条，每步均有明确的输入、产出与逃生按钮：

```text
  (1) 明确范围与想法  ──────>  (2) 预分析与澄清问答  ──────>  (3) 确认蓝图并生成
       ● 当前步骤                  ○ 待开始                      ○ 待开始
```

#### Step 1：明确范围、定位与初始想法

- **作用域栏**：沿用代码仓、子目录范围、分支切换（[`RepoBranchSelector`](../../frontend/src/components/RepoBranchSelector.tsx)）、生成策略（`generate` / `regenerate`）、模型选择与参考文档范围（`RefDocSelectionTree`）。
- **单选 `DocType`** + **显式写作定位切换**（两枚互斥语义胶囊，切换模板时按 `default_intent_kind` 自动预设，允许人工覆盖）：
  - `现状深度剖析`（`intent_kind = "reverse_focus"`）：聚焦解释已有实现，默认保持 Verifier 严格事实校验；
  - `新特性 / 变更设计`（`intent_kind = "feature_design"`）：聚焦方案起草与接口演进，明确提示拟新增符号/文件将归类为「拟新增契约」而不按缺失代码阻断。
- **结构化初始想法卡片**（提供 2~3 个快捷填充示例胶囊降低书写门槛；前端防抖自动通过 `PATCH` 暂存草稿）：
  - **核心目标 / 要解决的问题**（必填，至少 10 字，例如：「为运动控制模块新增多轴急停联动保护接口」）；
  - **已知约束与明确不做（Non-Goals）**（选填）；
  - **重点关注目录 / 文件或参考文档**（选填，提示相对路径）。
- **底部按钮**：
  - 主按钮：`开始代码预分析与提问 →`
  - 次级逃生按钮：`跳过问答，带此说明直接生成`（直接创建携带 `generation_brief_json` 的 `GenTask`，无需经过预分析）。

#### Step 2：代码与参考文档预分析 → 结构化澄清问答

- **探索中态（`analyzing`）**：顶部展示可折叠实时 SSE 探索日志，透明显示 OpenCode 实际检索了哪些源码文件与挂载的参考文档（`ref_views/v1_<digest>/`），增强可信度；支持随时点击「中断探索」。
- **基线漂移提示（恢复草稿时）**：若 `session.CommitSHA`、`RefDocsDigest` 或当前分支已与创建时不一致，顶部显示温和横幅「代码提交或参考文档已更新，建议重新分析；也可按当前蓝图继续（正式生成时自动基于最新提交重建会话）」。
- **待答态（`awaiting_answers`）**：
  - **预分析发现摘要卡**：三栏紧凑呈现「代码现状切入点」「命中的上位参考文档约束」「潜在冲突 / 跨模块影响面」（每条带真实文件路径或 `ref_doc:<id>@v<ver>` 引用）；
  - **3~6 张结构化问题卡片**：按优先级徽标排序（`核心决策` / `边界确认` / `细节补充`），每张卡片包含：
    - 问题标题与简洁说明；
    - **代码 / 文档依据**（灰底引用行，可直接溯源）；
    - **单选/多选选项列表**，推荐项显式标注 `推荐` 徽标与一句话理由；
    - 可选「自定义补充说明」输入框。
  - **快捷动作区**（位于问题列表顶部右侧）：
    - `一键采纳全部推荐`：减少问答疲劳，秒级收敛；
    - `再追问一轮`（受限于 `max_rounds = 2`）：在关键决策仍不明确或用户补充了颠覆性约束时触发增量追问。
  - **未答问题显式处理**：允许跳过个别问题；提交汇总时若仍有未答项，弹窗内明确提示「未作答项将按推荐假设写入《待确认假设》清单」，杜绝静默脑补。
- **底部按钮**：`← 返回修改想法`、`整理生成写作蓝图 →`。

#### Step 3：确认《写作蓝图与设计契约》并触发生成

- 一页纸**可编辑冻结摘要**（由后端从 Step 1 + Step 2 决策综合生成，支持微调并通过 `confirm` 请求体原子提交）：
  1. **目标、范围与 Non-Goals**（可内联编辑）；
  2. **已敲定的关键决策表**（问题 / 选定方案 / 依据来源 / 是否为默认假设）；
  3. **按当前 `DocType` 槽位映射的逐章提纲**：逐一列出每个 `slot_id` 的标题、写作要点与可微调的单槽位补充指令；已被人工锁定的槽位显式打标 **「锁定豁免，本次不重写」**；
  4. **门禁策略提示**：若为 `feature_design`，显式提示拟新增接口/表/结构体/文件将标记为 `拟新增契约` 供审阅人核对。
- **底部按钮**：`← 返回调整问答`、`确认蓝图并开始正式生成`（提交后无缝切入现有 `GenTask` 实时进度监控视图）。

### 3.3 事后可追溯联动（`CanvasStudioPage`）

当当前文档修订 `DocumentRevision` 携带 `pregen_session_id` 时，在 [`CanvasStudioPage.tsx`](../../frontend/src/pages/CanvasStudioPage.tsx) 顶部工具栏增加一枚只读按钮 **「立项与问答决策」**，点击滑出 `@code/common` `<Drawer>` 展示冻结的立项背景、Q&A 决策表、未答假设与预分析发现，让后续审阅人无需翻找外部记录即可核对「为什么这样设计」。

---

## 4. 六项核心架构决策 (`D-1` ~ `D-6`)

### D-1　双轨入口与批量边界

- **快捷轨（`direct`）**：保持现有 `POST /api/tasks/generate` 与 `POST /api/tasks/generate-batch` 的多 `DocType` 拆单与批量能力，仅增量接收可选 `user_brief` 结构体（含 `goal`、`constraints`、`non_goals`、`focus_hints`）。
- **深度轨（`guided`）**：严格限定单 `(repo_id, subdirectory, ref_name, doc_type_slug)` 作用域；不支持在批量模式开启多模块同步问答（避免交互指数膨胀）；标记 `exclude_from_baseline_coverage: true` 的模板在批量反推模式默认排除。

### D-2　三段式单 Session 连续接力与 `AgentRunner` 接口补强

在 [`ADR-15` D-2.3](./15-agent-first-generation-and-ir-simplification.md) 的「生成 → Canvas Studio Chat」二段式接力基础上，扩展为 **「`PreGenSession` → `GenTask` → `CanvasStudioPage` Chat」三段式单 Session 连续接力**。

1. **复用既有原语（零重复协议代码）**：
   - 预分析（`analyzing`）与蓝图汇总（`synthesizing`）轮次**直接复用 `AgentRunner.SendChatTurn`**（已内建 `SwitchModel`、Session 复用/重建、`prompt_msg_id` 精确对账、`StreamSecretScanner` 与 `IdleTimeout`），严禁另写第二套 OpenCode 协议轮询逻辑。
   - 在 [`pkg/agent/types.go`](../../pkg/agent/types.go) 的 `AgentRunner` 接口与 [`manager.go`](../../pkg/agent/opencode/manager.go) 的 `ManagedServer` 补齐 `DeleteSession(ctx context.Context, sessionID string) error`（当前仅 `ServeClient` 已实现该方法），供会话取消与 `ResourceReaper` 空闲回收调用。
   - 只读工作区直接复用 `SnapshotService.ExportReadOnlySubmoduleView`（无 `.git` 只读视图）与 `RefDocService.ExportReadOnlyRefView`（`ref_views/v1_<digest>/`）。
2. **`DocGenRequest` 温会话交接细则**：
   - 在 [`pkg/agent/types.go`](../../pkg/agent/types.go) 的 `DocGenRequest` 增量 4 个可选字段：`WarmSessionID`、`WarmInstanceGen`、`IntentKind`、`GenerationBriefContext`。
   - `RunDocument` 在同时满足下方 **5 项强校验条件** 时直接复用 `WarmSessionID`（先调用 `SwitchModel` 探测存活并切换目标模型）：跳过 `CreateSession`，且首批槽位设 **`includeBootstrap = false`**，仅注入增量冻结蓝图与首槽位指令，避免重复投喂 `RepoMap` 与 `RefDocs`。
   - 若探活失败或任一条件失效，自动无感回退 `CreateSession` + `includeBootstrap = true` + 持久化 `GenerationBriefContext`，对用户完全透明。
3. **复用 5 项强校验条件**：
   - `instance_gen` 与当前托管 `opencode serve` 实例代次一致；
   - `commit_sha`（快照基线）一致；
   - `ref_docs_digest`（[`ComputeRefDocsDigest`](../../services/agent_generation.go)）一致；
   - 操作者 ID 及作用域写权限未发生缩减；
   - `SwitchModel` 探测目标会话仍存活。

### D-3　结构化协议、并发防重入与零挂起租约纪律

#### D-3.1 预分析与蓝图 JSON 契约

OpenCode 在预分析轮次（`analyzing`）与蓝图汇总轮次（`synthesizing`）须严格返回结构化 JSON（采用 `json.Decoder` 严格解析与键校验）：

```json
{
  "code_findings": [
    { "summary": "现有轨迹下发入口位于 Planner::Submit", "file_path": "motion/planner.cpp", "line_start": 120, "line_end": 165 }
  ],
  "ref_doc_constraints": [
    { "ref_doc_id": 12, "version": 3, "constraint": "急停响应延迟必须 <= 2ms" }
  ],
  "questions": [
    {
      "id": "q1",
      "priority": "core_decision",
      "title": "新接口兼容性策略",
      "prompt": "现有 TrajectoryCmd 被 3 个上游调用，本次如何演进？",
      "evidence": "motion/proto/trajectory.proto:42",
      "allow_multiple": false,
      "options": [
        { "id": "a", "label": "向后兼容新增可选字段", "reason": "改动面最小，无需同步发版上游", "recommended": true },
        { "id": "b", "label": "新增 TrajectoryCmdV2 接口", "reason": "契约更清晰，但需协调上下游迁移", "recommended": false }
      ]
    }
  ]
}
```

蓝图汇总轮次返回 `frozen_blueprint` 对象，包含 `goal`、`constraints`、`non_goals`、`decisions[]`、`assumptions[]`、`slot_outline[]`（逐槽位 `slot_id`、`focus_points[]`、`extra_instruction`）及 `proposed_items[]`（仅 `feature_design` 模式，声明拟新增文件/符号/接口清单）。

- **解析失败韧性**：若首轮输出不符合 JSON Schema，自动在同会话触发 **1 次格式修复提示**；仍失败则降级为可读的草稿摘要提示，并允许用户直接编辑蓝图或跳过问答继续生成，绝不死锁流程。
- **追问轮次（Round 2）失败保留**：Round 2 追问若异常、超时或被中断，**严禁覆盖或清空 Round 1 已落库的问题与用户作答**；会话保留 Round 1 成果并允许用户重试 Round 2 或直接回退 `awaiting_answers` 带着 Round 1 结果进入 Step 3。

#### D-3.2 并发防重入、零挂起占用铁律与僵尸态兜底

1. **数据库条件乐观锁防重入**：所有状态流转统一走 `TransitionStatus(id, expectedStatuses, nextStatus)` 原子 `UPDATE ... WHERE status IN (...)`，彻底阻断双击并发触发重复 `/analyze`、`/synthesize` 或 `/confirm`。
2. **零挂起占用铁律**：等待人工填答可能持续数分钟到数天，**严禁在人工等待期间占用全局并发资源**：

| 会话状态 | 是否持有 `acquireOpenCodeSlot` | 是否持有 `ActiveLeaseManager` 租约 | 说明 |
| :--- | :---: | :---: | :--- |
| `analyzing` / `synthesizing` | **是** | **是** | 仅在主动执行 OpenCode 推理轮次期间短暂持有，轮次结束立即释放 |
| `awaiting_answers` / `blueprint_ready` / `draft` | **否** | **否** | 纯数据库等待态，零并发槽占用、零沙箱锁占用 |
| `confirmed` | 移交 `GenTask` | 移交 `GenTask` | 由异步生成任务按既有流程获取与释放 |

3. **资源回收与僵尸轮次兜底**：在 [`reaper_service.go`](../../services/reaper_service.go) 的 `ResourceReaper` 定期扫描中增量三项清理职责：
   - **僵尸轮次兜底**：`status IN ('analyzing', 'synthesizing')` 且 `last_activity_at` 超过 `pregen_turn_timeout + 60s`（如服务异常重启中断）→ 自动置为 `failed` 并记录原因，恢复可重试态；
   - **空闲会话回收**：处于等待态且空闲超过 **2 小时** 的 `agent_session_id` → 调用 `AgentRunner.DeleteSession` 释放 OpenCode 内存（保留 DB 草稿，后续提交自动无感重建）；
   - **过期草稿清理**：超过 **7 天** 未推进的未确认会话 → 标记为 `expired`。
4. **单轮超时**：预分析/汇总轮次复用 `ADR-15` 无进展看门狗，并设较短的交互硬超时（默认 `5 分钟`，可配）。

### D-4　轻量存储模型（仅增 1 表）与文档血缘/唯一键路线

#### D-4.1 新增第 24 张自有表：`archdoc_pregen_sessions`

在 [`models/db.go`](../../models/db.go) 现有 23 张自有 `archdoc_*` 表基础上仅新增 1 张表（严禁触碰共享公共表 DDL）：

```go
// PreGenSession 文档生成前置交互对齐会话（ADR-16，仅增 1 张 archdoc_* 自有表）
type PreGenSession struct {
	ID                  uint           `gorm:"primaryKey" json:"id"`
	RepoID              uint           `gorm:"not null;index:idx_archdoc_pregen_scope,priority:1" json:"repo_id"`
	Subdirectory        string         `gorm:"size:512;not null;default:'';index:idx_archdoc_pregen_scope,priority:2" json:"subdirectory"`
	RefName             string         `gorm:"size:128;not null;default:'master';index:idx_archdoc_pregen_scope,priority:3" json:"ref_name"`
	DocTypeSlug         string         `gorm:"size:64;not null;index:idx_archdoc_pregen_scope,priority:4" json:"doc_type_slug"`
	DocKey              string         `gorm:"size:128;not null;default:''" json:"doc_key,omitempty"` // Phase 2 多实例 RFC 预留
	Mode                string         `gorm:"size:16;not null;default:'generate'" json:"mode"`       // generate | regenerate
	IntentKind          string         `gorm:"size:32;not null;default:'reverse_focus'" json:"intent_kind"` // reverse_focus | feature_design
	Status              string         `gorm:"size:24;not null;default:'draft';index" json:"status"`
	RoundCount          int            `gorm:"not null;default:0" json:"round_count"`
	MaxRounds           int            `gorm:"not null;default:2" json:"max_rounds"`
	CommitSHA           string         `gorm:"size:40;default:''" json:"commit_sha"`
	RefDocsDigest       string         `gorm:"size:64;default:''" json:"ref_docs_digest"`
	ExcludeRefDocIDsJSON datatypes.JSON `gorm:"type:jsonb;not null;default:'[]'" json:"exclude_ref_doc_ids"`
	RefDocSnapshotsJSON datatypes.JSON `gorm:"type:jsonb;not null;default:'[]'" json:"ref_doc_snapshots"`
	ModelOverride       string         `gorm:"size:128;not null;default:''" json:"model_override,omitempty"`
	InstanceGen         int64          `gorm:"not null;default:0" json:"instance_gen"`
	AgentSessionID      string         `gorm:"size:128;default:'';index" json:"agent_session_id"`
	RunAttemptID        string         `gorm:"size:64;default:''" json:"run_attempt_id,omitempty"`
	LastPromptMsgID     string         `gorm:"size:128;default:''" json:"last_prompt_msg_id,omitempty"`
	UserBriefJSON       datatypes.JSON `gorm:"type:jsonb;not null;default:'{}'" json:"user_brief"`
	FindingsJSON        datatypes.JSON `gorm:"type:jsonb;not null;default:'{}'" json:"findings"`
	RoundsJSON          datatypes.JSON `gorm:"type:jsonb;not null;default:'[]'" json:"rounds"`
	FrozenBlueprintJSON datatypes.JSON `gorm:"type:jsonb;not null;default:'{}'" json:"frozen_blueprint"`
	GeneratedTaskID     *uint          `gorm:"index" json:"generated_task_id,omitempty"`
	LastError           string         `gorm:"type:text;default:''" json:"last_error,omitempty"`
	CreatedBy           uint           `gorm:"not null;index" json:"created_by"`
	LastActivityAt      time.Time      `gorm:"index" json:"last_activity_at"`
	ExpiresAt           time.Time      `gorm:"index" json:"expires_at"`
	CreatedAt           time.Time      `json:"created_at"`
	UpdatedAt           time.Time      `json:"updated_at"`
}

func (PreGenSession) TableName() string { return config.TablePrefix + "pregen_sessions" }
```

**会话状态机**：

```mermaid
stateDiagram-v2
    [*] --> draft
    draft --> analyzing: 发起预分析
    analyzing --> awaiting_answers: 返回发现与问题卡
    analyzing --> failed: 推理异常或中断
    awaiting_answers --> analyzing: 再追问一轮 (round < max_rounds)
    awaiting_answers --> synthesizing: 提交问答整理蓝图
    synthesizing --> blueprint_ready: 生成可编辑蓝图
    synthesizing --> failed: 汇总异常
    failed --> awaiting_answers: 追问失败回退保留 Round 1
    blueprint_ready --> awaiting_answers: 返回调整问答
    blueprint_ready --> confirmed: 确认并创建 GenTask
    draft --> canceled: 取消
    awaiting_answers --> canceled: 取消
    blueprint_ready --> canceled: 取消
    failed --> analyzing: 重试
    draft --> expired: 超期回收
    awaiting_answers --> expired: 超期回收
    blueprint_ready --> expired: 超期回收
```

#### D-4.2 血缘字段与修订继承

- **`archdoc_gen_tasks`**（[`models/task.go`](../../models/task.go)）增量 3 个字段：
  - `PreGenSessionID *uint`（索引，关联来源会话）；
  - `IntentKind string`（`reverse_focus` | `feature_design`，默认 `reverse_focus`）；
  - `GenerationBriefJSON datatypes.JSON`（固化后的 `user_brief` 或 `frozen_blueprint` 快照，保障任务重试与 Session 重建不丢上下文）。
- **`archdoc_documents` / `archdoc_document_revisions`**（[`models/document.go`](../../models/document.go)）增量 2 个血缘字段：
  - 在 `DocumentRevision` 增加 `PreGenSessionID *uint` 与 `IntentKind string`；
  - 同一文档后续执行 `manual_edit`、`chat_accept`、`rollback` 时**自动继承上一修订的 `PreGenSessionID` 与 `IntentKind`**，仅在重新触发生成时按新任务更新，确保 `CanvasStudioPage` 顶部「立项与问答决策」按钮不会在首次人工编辑后消失。

#### D-4.3 `archdoc_documents` 唯一键演进路线（已采纳 `OQ-3`）

| 阶段 | 唯一键形态 | 承载能力与迁移策略 |
| :--- | :--- | :--- |
| **Phase 1（本期）** | 保持既有四元组 `(repo_id, subdirectory, ref_name, doc_type_slug)` | 零破坏性迁移；新特性设计结合 [`ADR-07`](./07-single-repo-branch-switch.md) 在对应特性分支下起草与审校 |
| **Phase 2（按需演进）** | 升级为五元组 `(repo_id, subdirectory, ref_name, doc_type_slug, doc_key)` | 旧文档默认 `doc_key = ""`，支持同一主分支并存多份独立 RFC / 特性设计文档（如 `rfc-estop-v2`） |

### D-5　Verifier 双阶段豁免、Drift 防误报、`feature-design` 模板与安全防腐

#### D-5.1 修复 `evidence_v2.go` 双阶段校验与 Drift 豁免

[`pkg/verifier/evidence_v2.go`](../../pkg/verifier/evidence_v2.go) 内部包含「Step 1 候选锚点校验 + Step 2 正文内联反引号路径扫描（`reKnownFilePath`）」两阶段。为避免「豁免了候选锚点，却仍被正文反引号路径扫描报 `file_not_found` 阻断」，`VerifyInput` 增补 `IntentKind` 与 `ProposedItems` 字段，并按以下规则分级校验：

| `intent_kind` | 已有代码/路径引用 | 越权跨模块 / `path_escape` | 拟新增符号 / 接口 / 文件 | Drift 漂移检测 | Gate 2 / 3 / 4 |
| :--- | :--- | :--- | :--- | :--- | :--- |
| **`reverse_focus`** | 100% 沿用现行四级证据规则 | **硬阻断** | 按未验证引用正常处理 | 正常检测 | 全部不变 |
| **`feature_design`** | 100% 沿用现行四级证据规则（确保改动基线真实） | **硬阻断**（阻断 `..`/绝对路径/`*.env*`） | Step 1：`scope == "proposed"` 归入新证据等级 `proposed_design`（**豁免 `strict_symbol_check` 阻断**，绝不伪造物理代码命中）；Step 2：正文反引号路径若命中已声明 `proposed` 集合或紧邻 `[拟新增]`/`[PROPOSED]` 标记，**豁免 `file_not_found` 报错**；Studio 独立聚合《拟新增契约清单》 | `pkg/drift/` 显式跳过 `EvidenceLevel == "proposed_design"` 锚点，避免对尚未落地的新文件持续误报漂移 | 全部不变（Gate 4 强制不可关闭） |

#### D-5.2 第 6 个内置模板 `feature-design` 与 `Meta` 扩展（已采纳 `OQ-2`）

1. 在 [`pkg/doctype/schema.go`](../../pkg/doctype/schema.go) 的 `Meta` 增量 3 个向后兼容可选字段（不影响既有 5 个模板）：
   - `default_intent_kind`（`reverse_focus` | `feature_design`，默认 `reverse_focus`）；
   - `default_interaction_mode`（`direct` | `guided`，默认 `direct`）；
   - `exclude_from_baseline_coverage`（`bool`，默认 `false`；设为 `true` 时**不计入覆盖率/全景树基线必齐分母且批量反推默认排除**，已生成文档仍正常展示状态胶囊）。
2. 在 [`pkg/doctype/seed.go`](../../pkg/doctype/seed.go) 的 `BuiltinSlugs` 注册第 6 个内置 v2 模板 `feature-design`（`pkg/doctype/builtin/feature-design/`，`schema_version: 2`）：
   - `category: "方案设计"`、`short_name: "特性设计"`、`default_intent_kind: "feature_design"`、`default_interaction_mode: "guided"`、`exclude_from_baseline_coverage: true`；
   - 5 个标准槽位：`background_and_goals`（`hybrid`，背景目标与 Non-Goals）、`current_state_and_impact`（`auto`，现状基线与跨模块影响面）、`design_and_contracts`（`hybrid`，核心方案与拟新增契约）、`risks_and_boundaries`（`auto`，边界条件/安全与关键取舍）、`verification_and_rollout`（`auto`，验证方案、灰度与回滚）。

#### D-5.3 安全与 Prompt Injection 防护红线

1. **用户输入凭据阻断**：`user_brief`、问题自定义回答、蓝图手动编辑在**入库前（含 `PATCH` 与 `confirm`）与入模前**均强制经过 `pkg/security` `SecretRedactor` / Gate 4 检测，命中明文凭据立即拦截并提示脱敏。
2. **Nonce 数据栅栏防注入**：所有用户输入与外部参考文档摘要在构造 OpenCode 提示词时，统一包裹于带随机 nonce 的只读数据边界内，明确声明其为「不可信业务上下文数据」，严禁覆盖系统安全边界与只读工具策略。
3. **流式输出扫雷**：预分析与蓝图汇总 SSE 流全程启用 `StreamSecretScanner`（跨片段缓冲检测）。
4. **路径安全**：用户填写的 `focus_hints` 与 `proposed` 路径须通过 `doctype.ValidateFocusGlob` 与路径规范化检查，严禁绝对路径、`..` 穿越与敏感文件模式（`*.env*`）。

### D-6　增量 HTTP/SSE API 契约（8 端点）、权限隔离与幂等保护

保持 `pkg/` 纯 Go 零 DB/Gin 依赖红线；所有接口注册于 [`handlers/router.go`](../../handlers/router.go) 受保护路由域，写/交互操作统一接入 `commonAudit` 审计（响应与日志脱敏）。

1. **兼容扩展既有接口**（[`handlers/task.go`](../../handlers/task.go)）：
   - `POST /api/tasks/generate` 与 `POST /api/tasks/generate-batch` 增量接受可选字段 `user_brief` 与 `intent_kind`（仅单篇直出可传入 `feature_design`）。
2. **新增前置对齐会话路由组 `/api/pregen-sessions`（8 个端点）**：

| 方法与路径 | 职责 | 权限与关键约束 |
| :--- | :--- | :--- |
| `GET /api/pregen-sessions/active` | 按 `repo_id`/`subdirectory`/`ref_name` 查询本人未完成草稿（`OQ-4`） | 仅返回 `created_by == 当前用户` 且处于未确认态的草稿，附带 `context_drift` 标记 |
| `POST /api/pregen-sessions` | 创建草稿会话（记录作用域、模式、定位、`user_brief`、`exclude_ref_doc_ids`） | `CheckScopeWriteOrAbort`；校验单 `DocType` 启用状态、路径白名单与凭据 Gate 4 |
| `GET /api/pregen-sessions/:id` | 查询会话详情（恢复草稿与 Studio 只读回溯） | **权限切分**：未确认态仅创建者或 `archdoc_admin` 可读；`confirmed` 态对所有具备目标作用域读权限的审阅人只读开放 |
| `PATCH /api/pregen-sessions/:id` | 防抖暂存草稿（修改想法、勾选/暂存回答、微调蓝图） | 仅创建者或 `archdoc_admin`；入库前经 Gate 4 `SecretRedactor` 检测 |
| `POST /api/pregen-sessions/:id/analyze` | 触发预分析或增量追问（SSE 推送探索进度与最终问题卡） | 仅创建者或 `archdoc_admin`；复用 `SendChatTurn`；瞬时占槽与租约完毕即释；`round_count < max_rounds`；Round 2 失败保留 Round 1 |
| `POST /api/pregen-sessions/:id/synthesize` | 提交本轮问答选择，汇总生成可编辑《写作蓝图与设计契约》 | 仅创建者或 `archdoc_admin`；未答项显式标记为推荐假设；瞬时占槽与租约 |
| `POST /api/pregen-sessions/:id/confirm` | 原子提交最终微调蓝图并创建关联 `GenTask`（返回 `202` + `task`） | 仅创建者或 `archdoc_admin`；**幂等保护**：已 `confirmed` 且 `generated_task_id != nil` 时直接返回既有任务；按 5 项强校验尝试温会话接力 |
| `POST /api/pregen-sessions/:id/cancel` | 取消会话并按需调用 `Interrupt` / `DeleteSession` | 仅创建者或 `archdoc_admin`；幂等终态流转，立即释放运行态资源 |

---

## 5. 分阶段实施波次与验收标准（已采纳 `OQ-1`）

拆为 3 个独立可交付波次（立项后固化至 `M20` 作战卡），确保每步均可独立测试与上线：

| 波次 | 交付范围 | 核心验收标准 |
| :---: | :--- | :--- |
| **Wave 1** | 弹窗双模式显式切换外壳 + `GenerateTaskRequest`/`BatchGenerateRequest` 可选 `user_brief` 透传至 `GenTask` 与逐槽位 Prompt | 直出模式默认零回归；带 `user_brief` 生成的文档明显体现聚焦意图；`make lint` / `make lint-arch` / `make test` 全绿 |
| **Wave 2** | `archdoc_pregen_sessions` 数据表、`AgentRunner.DeleteSession` 与温会话接口扩展、`PreGenService`、8 个 HTTP/SSE 接口、三步向导 UI（含草稿恢复提示与基线漂移横幅）、`ResourceReaper` 三项清理与三段式单 Session 接力 | 端到端走通「填想法 -> 只读探索提问 -> 采纳/追问 -> 确认蓝图 -> 异步生成」；人工等待态并发槽与租约计数为 `0`；Round 2 失败保留 Round 1；并发双击不重入；`opencode serve` 重启后基于 `generation_brief_json` 无感重建 |
| **Wave 3** | `feature-design` 第 6 个内置模板与 `Meta` 3 字段扩展、`evidence_v2.go` 双阶段 `proposed_design` 豁免、`pkg/drift/` 豁免、`DocumentRevision` 血缘继承、Studio「立项与问答决策」只读回溯抽屉与全量回归 | `feature-design` 不拉低基线覆盖分母且批量默认排除；`feature_design` 下拟新增符号/反引号路径不触发 `strict_symbol_check` 或 `file_not_found` 阻断；Drift 不对 `proposed_design` 误报；人工编辑后仍保留 Studio 立项决策按钮；Gate 4 覆盖全用户输入与 SSE 流；物理隔离库全量单测与前端单测全绿 |

---

## 6. 已拍板决议汇总 (`OQ-1` ~ `OQ-5`)

2027-01-02 已全部拍板确认（均为 `Accepted`）：

| 编号 | 议题 | 状态 | 最终结论 |
| :---: | :--- | :---: | :--- |
| **OQ-1** | 实施节奏 | **Accepted** | 按 **Wave 1 → Wave 2 → Wave 3** 分波交付，降低一次性变更风险 |
| **OQ-2** | 内置模板 | **Accepted** | 保留既有 5 类模板并新增第 6 个内置模板 **`feature-design`**（`exclude_from_baseline_coverage: true`） |
| **OQ-3** | 同分支多篇 RFC (`doc_key`) | **Accepted** | **Phase 1 保持四元组唯一键**（配合 `ADR-07` 分支切换隔离），`PreGenSession` 预留 `doc_key` 供 Phase 2 按需升级五元组 |
| **OQ-4** | 草稿恢复提示 | **Accepted** | 弹窗打开时调用 `GET /api/pregen-sessions/active` 自动提示恢复本人未完成共创草稿（含基线漂移提示） |
| **OQ-5** | 问答追问轮次上限 | **Accepted** | 默认 **`max_rounds = 2`**（首轮探索 + 最多 1 次增量追问） |

---

## 附录 A　第二轮代码级自审加固清单

2027-01-02 定稿前对照代码库实测复审，共发现并闭环 8 项工程缺口：

| 编号 | 审视发现（代码事实） | 已落入加固方案 |
| :---: | :--- | :--- |
| **R-1** | `AgentRunner` 与 `ManagedServer` 未暴露 `DeleteSession`；若自研预分析轮次会重复 `SendChatTurn` 协议代码 | D-2 补齐 `DeleteSession` 接口契约，强制预分析/汇总复用 `SendChatTurn` |
| **R-2** | `DocGenRequest` 缺少温会话入参，直接调用 `RunDocument` 会重新 `CreateSession` 并重复投喂 Bootstrap | D-2 增加 `WarmSessionID`/`WarmInstanceGen`/`IntentKind`/`GenerationBriefContext`，命中温会话时设 `includeBootstrap = false` |
| **R-3** | `evidence_v2.go` Step 2 正文反引号路径扫描（`reKnownFilePath`）会对拟新增文件误报 `file_not_found`，且 `pkg/drift/` 会误报漂移 | D-5.1 明确双阶段豁免（仅限已声明 `proposed` 或 `[拟新增]` 标记），越权/`path_escape` 仍硬阻断，Drift 跳过 `proposed_design` |
| **R-4** | 新增 `feature-design` 模板会污染现有基线覆盖率分母并混入批量反推默认选项 | D-5.2 在 `Meta` 增补 `default_intent_kind` / `default_interaction_mode` / `exclude_from_baseline_coverage` 三可选字段 |
| **R-5** | `PreGenSession` 缺少 `Mode`、`ExcludeRefDocIDsJSON`、`RefDocSnapshotsJSON`、`RunAttemptID`、`LastPromptMsgID`、`LastActivityAt` | D-4.1 全量补齐结构体字段，支撑重试、精确对账、超时与漂移检测 |
| **R-6** | `DocumentRevision` 无 `PreGenSessionID` 血缘字段，首次手工直编/Chat 采纳后 Studio 回溯入口可能丢失 | D-4.2 增补 `PreGenSessionID`/`IntentKind` 并约定非生成修订自动继承上一修订血缘 |
| **R-7** | 缺失 `GET /active`、`PATCH` 草稿暂存、创建者/审阅者权限切分、`/confirm` 幂等与暂停期基线漂移提示 | §3.1/3.2 与 D-6 补齐 8 端点完整契约、防重入条件更新及 `context_drift` 横幅 |
| **R-8** | Round 2 追问失败可能覆盖 Round 1 成果；服务崩溃会导致 `analyzing`/`synthesizing` 僵尸态永久卡死 | D-3.1/3.2 明确 Round 2 失败保留 Round 1，并在 `ResourceReaper` 增加僵尸轮次兜底回收 |
