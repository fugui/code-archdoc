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

- **日期**：2027-01-02（定稿修订版，代码基线 `f3a8a46`）
- **状态**：已采纳（`Accepted`）—— `OQ-1` ~ `OQ-5` 已拍板定稿，并完成三轮代码级架构检视（正确性、准确性、完备性、可实施性全闭环），可进入 SDD 契约冻结与 `M20` 实施
- **范围**：在既有 `code-archdoc` 反推生成能力上补齐**前置意图对齐**与**引导式预分析问答**，新增第 6 个内置模板 `feature-design`，打通「现状深度反推」与「新特性 / 变更设计起草 → 编码落地自动转正」双向场景
- **关联文档**：
  - [`00-north-star-vision.md`](../01-features/00-north-star-vision.md)（Step 1 `Spec-First` 设计起草与 4 步双向 SSOT 分层治理闭环）
  - [`ADR-05`](./05-doctype-blueprint-dual-mode-editor.md)（`DocType` 蓝图化槽位契约与双模编辑器）
  - [`ADR-06`](./06-document-review-and-refine-studio.md)（Canvas Studio 审校、批注篮与精修工作台）
  - [`ADR-07`](./07-single-repo-branch-switch.md)（单仓目标分支切换）
  - [`ADR-10`](./10-arch-reference-docs-and-context-injection.md)（四层架构树参考文档与上下文注入）
  - [`ADR-12`](./12-git-backed-document-versioning-and-branching.md)（Docs-as-Code 作用域文档仓与 Frontmatter 1.0 规范）
  - [`ADR-15`](./15-agent-first-generation-and-ir-simplification.md)（单常驻 OpenCode、只读沙箱权限、只读视图导出、逐槽位生成与不可关闭 Gate 4）

---

## 1. 背景与问题陈述

### 1.1 现状基座盘点（代码事实核验）

`ADR-15` 已完成 Agent-First 重构，系统当前具备以下可直接复用的高质量底座，同时存在若干需显式衔接的真实边界：

| 层次 | 现有能力与代码事实 | 代码锚点 |
| :--- | :--- | :--- |
| **生成入口 UI** | 弹窗配置范围、分支、策略、模型、参考文档范围与 `1~N` 个 `DocType`，直接提交异步任务（`destroyOnClose` 销毁态，单文件已达 `1,619` 行） | [`GenerateTaskModal.tsx`](../../frontend/src/components/GenerateTaskModal.tsx) |
| **任务入参** | `GenerateTaskRequest` / `BatchGenerateRequest` 仅含范围、分支、`DocType`、`Mode`、`Model`、`ExcludeRefDocIDs`，零用户意图输入；`RetryTask` 重建请求时尚未携带意图上下文与 `ExcludeRefDocIDs` | [`generation_service.go`](../../services/generation_service.go) |
| **编排与并发** | `GenerationOrchestrator` 通过 `acquireOpenCodeSlot` 控制全局 OpenCode 并发，复用 `ActiveLeaseManager` 保护仓库沙箱与快照租约 | [`agent_generation.go`](../../services/agent_generation.go)、[`lease_manager.go`](../../services/lease_manager.go) |
| **只读视图导出** | `ExportReadOnlySubmoduleView`（无 `.git`、`git archive`）与 `ExportReadOnlyRefView`（内容寻址 `ref_views/v1_<digest>/`，由 `opencode.json` 唯一放行 `external_directory`） | [`snapshot_views.go`](../../services/snapshot_views.go)、[`ref_doc_views.go`](../../services/ref_doc_views.go)、[`config.go`](../../pkg/agent/opencode/config.go) |
| **运行时与会话** | 单常驻 `opencode serve` 显式禁用原生 `question`/写/执行工具；`ServeClient` 提供 `CreateSession`、`SwitchModel`（默认模型下为空操作）、`DeleteSession`、`SendChatTurn`；注意当前 `GenTask` 未存 `instance_gen`，且首次创建 `ChatSession` 尚未从 `GenTask` 回填温会话种子 | [`client.go`](../../pkg/agent/opencode/client.go)、[`manager.go`](../../pkg/agent/opencode/manager.go)、[`chat_service.go`](../../services/chat_service.go) |
| **模板与覆盖率** | 5 类内置 v2 模板（`knownMetaKeys` 严格白名单校验）；前端覆盖率表头与 `summarizeScopeDocs` 直接以 `GET /api/doc-types` 返回的 `DocTypeSummaryVO` 数组长度作为必齐分母 | [`seed.go`](../../pkg/doctype/seed.go)、[`schema.go`](../../pkg/doctype/schema.go)、[`doctype_service.go`](../../services/doctype_service.go)、[`docTypeUtils.ts`](../../frontend/src/utils/docTypeUtils.ts) |
| **门禁、编辑与发布** | 23 张自有 `archdoc_*` 表（含 `TestAll23TablesPrefixAndAutoMigrate` 契约断言）；`archdoc_documents` 四元组唯一；Verifier 覆盖首次生成与 `RevisionService.verifyAndAppend` 二次直编/Chat 采纳，含候选锚点与正文反引号路径两阶段扫描 + 不可关闭 Gate 4；`PublishService` 自动将证据锚点改写为源码预览深链 | [`db.go`](../../models/db.go)、[`evidence_v2.go`](../../pkg/verifier/evidence_v2.go)、[`revision_service.go`](../../services/revision_service.go)、[`publish_service.go`](../../services/publish_service.go) |

### 1.2 核心痛点 (`P-1` ~ `P-4`)

| 编号 | 痛点现象 | 影响与根因 |
| :---: | :--- | :--- |
| **P-1** | **零意图盲写** | 触发弹窗无任何补充意图入口，所有背景与聚焦诉求只能等整篇文档生成完毕后，再进 `CanvasStudioPage` 逐段返工精修。 |
| **P-2** | **代码事实与人的意图未先对齐** | 尤其是新特性 / 变更设计场景，代码仓只存在「旧现状」，不存在「新设计意图」；若不先读码再针对性发问，AI 只能猜测边界与方案取舍，产生空泛或偏离预期的内容。 |
| **P-3** | **交互模式缺乏显式分层** | 现有界面标题与流程完全围绕「反推」设计，既未区分「低摩擦速出」与「深度共创」，也没有清晰的步骤心智模型（填想法 → 看预分析与问答 → 定蓝图 → 正式生成）。 |
| **P-4** | **新特性设计的全生命周期门禁、深链、漂移与唯一键边界缺失** | Verifier Gate 1 默认对「候选锚点 + 正文反引号路径」执行物理存在性校验，二次直编/Chat 采纳亦复跑同一校验；发布渲染会对不存在的拟新增文件生成 404 深链；Drift 巡检与基线覆盖率分母也需明确豁免与演进转正规则。 |

### 1.3 本期边界与显式 Non-Goals

1. **不替代现有批量与常规反推低摩擦路径**：批量模式与常规一键反推继续保持零强制问答，仅增加可选的简洁补充说明（`user_brief`）。
2. **不做生成前开放式无限闲聊窗口，也不开启 OpenCode 原生挂起式 `question` 工具**：交互采用受控的无挂起结构化「预分析 → 问答卡片（上限 2 轮）→ 可编辑蓝图确认」流程，保持 `opencode.json` 只读禁 `question` 沙箱策略不变，收敛明确、零挂起占槽。
3. **Phase 1 不破坏 `archdoc_documents` 四元组唯一键**：一期通过 `ADR-07` 的分支切换能力承载特性分支设计文档；同分支多实例 RFC（引入 `doc_key` 五元组唯一键）作为 Phase 2 扩展点显式预留。
4. **不引入 CGO 或第二套 LLM 引擎**：全链路继续复用 `ADR-15` 单常驻 `opencode serve` 与纯 Go 零 CGO 工具链。

---

## 2. 候选方案评估与决策总览

### 2.1 候选方案对比

| 方案 | 核心做法 | 优点 | 缺点与风险 | 结论 |
| :--- | :--- | :--- | :--- | :---: |
| **方案 A：显式双模式 + 三步结构化向导 + 单表 + 三段式单 Session 接力** | 在现有触发弹窗顶层提供显式「直接反推 / 引导共创」双模式切换卡；引导共创采用 Step 1 → Step 2 → Step 3 向导；后端新增 1 张 `archdoc_pregen_sessions` 表，打通预分析、正式生成与 Studio Chat 同一托管 OpenCode 会话接力 | 与现有能力和界面自然融合；交互心智极度清晰；零挂起占槽；预分析成果无缝延续进正式生成、二次精修与审校溯源 | 需新增 1 张表、8 个轻量 API 与模块化向导子组件 | **已采纳** |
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

    Task -->|"三段式复用同一 agent_session_id"| Studio["Canvas Studio 审校、Chat 精修与立项决策回溯"]
    Studio -->|"代码落地后增量刷新"| Promote["proposed_design 锚点自动核验转正为真实代码证据"]
```

---

## 3. 界面与交互显式化设计（UX 与前端工程规范）

为彻底消除「隐藏入口没人用、模式混淆不知道该点什么」的问题，界面与交互严格遵循 **「模式显式分层、步骤可见可控、随时可逃生回退」** 三项原则。全部 UI 组件复用 `@code/common` 的 `<Modal>`、`<Drawer>`、`StatusTag` 及 `theme.css` 的 `--color-*` 与 `--z-index-*` Token，遵守 `check-overlay-guard.mjs` 与 `check-select-guard.mjs` 静态门禁。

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
- 默认保持「直接反推」，确保既有用户零学习成本；当单选或点选带有 `default_interaction_mode: "guided"` 的模板（如新增 `feature-design`）且非 `batchMode` 时，自动切换至「引导共创」（允许用户手动切回「直接反推」）。
- 切换至「引导共创」时：
  - `DocType` 选择器自动收敛为**单选**（保留首选项，聚焦单篇深度对齐）；
  - 弹窗宽度动态由 `width="lg"` 切换为 `@code/common` `<Modal>` 原生支持的 `width="xl"`，为 Step 2 问答卡片与 Step 3 蓝图预览提供充足空间；
  - 底部主按钮文案实时变为 **「开始代码预分析与提问 →」**。
- **未完成草稿精确恢复提示（`OQ-4`）**：弹窗打开且非 `batchMode`、`!initialTaskId` 时自动查询 `GET /api/pregen-sessions/active?repo_id=&subdirectory=&ref_name=&doc_type_slug=`（若入口已指定单 `initialDocTypeSlugs` 则携带 `doc_type_slug` 精确匹配，否则返回该作用域下本人最近活跃的 1 条未确认草稿）；若命中，在模式卡下方渲染显式恢复横幅「检测到未完成的《{doc_type_display_name}》引导共创草稿（分支 `{ref_name}` · Step X），继续或丢弃」，避免因 `destroyOnClose` 误关丢失进展。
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
  - `现状深度剖析`（`intent_kind = "reverse_focus"`）：聚焦解释已有实现，保持 Verifier 严格代码事实校验；
  - `新特性 / 变更设计`（`intent_kind = "feature_design"`）：聚焦方案起草与接口演进，明确提示拟新增符号/文件将归类为「拟新增契约」而不按缺失代码阻断。
- **结构化初始想法卡片**（提供 2~3 个快捷填充示例胶囊降低书写门槛；首次点击下一步或修改已有会话时按 `800ms` 防抖调用 `PATCH` 暂存，避免打开弹窗未输入即落库空垃圾行）：
  - **核心目标 / 要解决的问题**（必填，`10 ~ 2000` 字，例如：「为运动控制模块新增多轴急停联动保护接口」）；
  - **已知约束与明确不做（Non-Goals）**（选填，各上限 `1000` 字）；
  - **重点关注目录 / 文件**（选填，最多 `10` 条相对路径或受控 Glob）。
- **底部按钮**：
  - 主按钮：`开始代码预分析与提问 →`
  - 次级逃生按钮：`跳过问答，带此说明直接生成`（直接调用 `POST /api/tasks/generate` 创建携带 `user_brief` 与 `intent_kind` 的 `GenTask`，若已有草稿会话则联动归档）。

#### Step 2：代码与参考文档预分析 → 结构化澄清问答

- **探索中态（`analyzing`）**：顶部展示可折叠实时 SSE 探索轨迹，仅渲染脱敏后的 `stage` 与 `tool_call` 事件（透明展示 OpenCode 实际检索了哪些源码文件与挂载的 `ref_views/v1_<digest>/` 参考文档，**不直接渲染底层未闭合 JSON `delta`**）；支持随时点击「中断探索」（立即中断上游并无损回退）。
- **基线漂移提示（恢复草稿时）**：若 `context_drift == true`（`CommitSHA`、`RefDocsDigest` 或当前分支已与预分析时不一致），顶部显示温和横幅「代码提交或参考文档已更新，建议重新分析；也可按当前蓝图继续（正式生成时自动基于最新快照重建会话）」。
- **待答态（`awaiting_answers`）**：
  - **预分析发现摘要卡**：三栏紧凑呈现「代码现状切入点」「命中的上位参考文档约束」「潜在冲突 / 跨模块影响面」（每条带真实文件路径或 `ref_doc:<id>@v<ver>` 引用）；
  - **3~6 张结构化问题卡片**：按优先级徽标排序（`核心决策` / `边界确认` / `细节补充`），每张卡片包含：
    - 问题标题与简洁说明；
    - **代码 / 文档依据**（灰底引用行，可直接溯源）；
    - **单选/多选选项列表（2~5 项）**，推荐项显式标注 `推荐` 徽标与一句话理由；
    - 可选「自定义补充说明」输入框（上限 `500` 字）。
  - **快捷动作区**（位于问题列表顶部右侧）：
    - `一键采纳全部推荐`：减少问答疲劳，秒级收敛；
    - `再追问一轮`（仅当 `round_count < max_rounds` 时可用，默认 `max_rounds = 2`）：在关键决策仍不明确或用户补充了颠覆性约束时触发增量追问。
  - **未答问题显式处理**：允许跳过个别问题；提交汇总时若仍有未答项，弹窗内明确提示「未作答项将按推荐假设写入《待确认假设》清单」，杜绝静默脑补。
- **底部按钮**：`← 返回修改想法`、`整理生成写作蓝图 →`。

#### Step 3：确认《写作蓝图与设计契约》并触发生成

- **汇总中态（`synthesizing`）**：通过 SSE 展示「正在融合代码现状与问答决策整理章节蓝图...」，支持中断回退 Step 2。
- **就绪态（`blueprint_ready`）**：一页纸**可编辑冻结摘要**（支持微调并通过 `confirm` 请求体原子提交）：
  1. **目标、范围与 Non-Goals**（可内联编辑）；
  2. **已敲定的关键决策与待确认假设表**（问题 / 选定方案 / 依据来源 / 是否为默认假设）；
  3. **按当前 `DocType` 槽位映射的逐章提纲**：逐一列出每个 `slot_id` 的标题、写作要点与可微调的单槽位补充指令；已被既有文档人工锁定的槽位（`ownership == "locked"` 且非空）显式打标 **「锁定保护，本次不重写」**；
  4. **拟新增契约清单与门禁提示（仅 `feature_design`）**：列出 `proposed_items`（支持增删微调相对文件路径与符号名），明确提示这些项目在正式落地前标记为 `拟新增契约` 供审阅人核对。
- **底部按钮**：`← 返回调整问答`、`确认蓝图并开始正式生成`（提交后无缝切入现有 `GenTask` 实时进度监控视图）。

### 3.3 事后可追溯联动（`CanvasStudioPage`）

当当前查看的文档修订 `DocumentRevision` 携带非空 `pregen_session_id` 时，在 [`CanvasStudioPage.tsx`](../../frontend/src/pages/CanvasStudioPage.tsx) 顶部工具栏增加一枚只读按钮 **「立项与问答决策」**，点击滑出 `@code/common` `<Drawer>` 展示冻结的立项背景、Q&A 决策表、未答假设、预分析发现与拟新增契约清单；同时在右侧证据与校验面板独立聚合展示 **《拟新增契约清单》（`proposed_design`）**，与真实代码证据分区呈现，杜绝鱼目混珠。

### 3.4 前端组件模块化拆分规范（防单文件膨胀）

鉴于 [`GenerateTaskModal.tsx`](../../frontend/src/components/GenerateTaskModal.tsx) 现已达 `1,619` 行，**严禁将三步向导逻辑直接堆砌进该单文件**。实施时须拆分为高内聚子模块：
- `frontend/src/components/pregen/ModeSwitchCards.tsx`（顶层双模式切换卡与未完成草稿恢复横幅）
- `frontend/src/components/pregen/PreGenStepBrief.tsx`（Step 1 定位胶囊、结构化想法表单与示例填充）
- `frontend/src/components/pregen/PreGenStepQA.tsx`（Step 2 SSE 探索轨迹、三栏发现摘要与结构化问答卡片组）
- `frontend/src/components/pregen/PreGenStepBlueprint.tsx`（Step 3 可编辑蓝图、逐槽位提纲与拟新增契约清单）
- `frontend/src/components/studio/PreGenDecisionDrawer.tsx`（Canvas Studio 只读立项与问答决策回溯抽屉）
- `frontend/src/utils/pregenUtils.ts`（状态派生、未答项假设检测、基线覆盖率分母过滤等纯函数，配套 `node --test` 单测）

---

## 4. 六项核心架构决策 (`D-1` ~ `D-6`)

### D-1　双轨入口、批量隔离与覆盖率分母保护

- **快捷轨（`direct`）**：保持现有 `POST /api/tasks/generate` 与 `POST /api/tasks/generate-batch` 的多 `DocType` 拆单与批量能力，增量接收可选 `user_brief` 结构体（含 `goal`、`constraints`、`non_goals`、`focus_hints`）与单篇 `intent_kind`。
- **深度轨（`guided`）**：严格限定单 `(repo_id, subdirectory, ref_name, doc_type_slug)` 作用域；不支持在批量模式开启多模块同步问答（避免交互指数膨胀）。
- **分母与批量隔离**：凡标记 `exclude_from_baseline_coverage: true` 的模板（如 `feature-design`）：
  1. 在批量生成弹窗默认勾选列表与全仓基线必齐统计分母（`summarizeScopeDocs` / 全景树表头「文档覆盖（N 类）」）中**默认排除**（保持既有 5 类基线必齐分母不变）；
  2. 一旦某作用域下实际生成了该类文档，仍正常在扩展网格与文档列表中展示其状态胶囊（`draft` / `approved`）。

### D-2　三段式单 Session 连续接力闭环与 `AgentRunner` 防腐层补强

在 [`ADR-15` D-2.3](./15-agent-first-generation-and-ir-simplification.md) 基础上，打通 **「`PreGenSession` → `GenTask` → `CanvasStudioPage` `ChatSession`」真正的三段式单 Session 连续接力**，并修补现存代码断链：

1. **复用既有原语与补齐 `ProbeSession` / `DeleteSession`**：
   - 预分析（`analyzing`）与蓝图汇总（`synthesizing`）轮次**直接复用 `AgentRunner.SendChatTurn`**（内建 Session 创建/复用、`prompt_msg_id` 精确对账、底层 `StreamSecretScanner` 与 `IdleTimeout`），保持 `opencode.json` 禁用原生 `question` 工具不变，严禁另写第二套 OpenCode 协议轮询逻辑。
   - 在 [`pkg/agent/types.go`](../../pkg/agent/types.go) 的 `AgentRunner` 接口与 [`manager.go`](../../pkg/agent/opencode/manager.go) 的 `ManagedServer` 补齐两项轻量会话管理原语：
     - `DeleteSession(ctx context.Context, sessionID string) error`（`ServeClient` 已实现，补齐接口暴露供取消与 `ResourceReaper` 空闲回收调用）；
     - `ProbeSession(ctx context.Context, sessionID, expectedWorkDir string) error`（调用 `GET /api/session/{id}` 验证会话真实存活且 `location.directory == filepath.Clean(expectedWorkDir)`。**注**：现有 `ServeClient.SwitchModel` 在默认模型即 `buildModelPayload == nil` 时直接 `return nil` 不发 HTTP 请求，不能单独用作存活探针）。
   - 只读工作区统一复用 `SnapshotService.ExportReadOnlySubmoduleView`（无 `.git` 只读视图）与 `RefDocService.ExportReadOnlyRefView`（`ref_views/v1_<digest>/`，自动继承启动时配置的 `AllowedRefDirs` 外部只读目录白名单）。

2. **第 1→2 段（`PreGenSession` → `GenTask`）温会话交接与写作契约头拆分**：
   - 在 [`pkg/agent/types.go`](../../pkg/agent/types.go) 的 `DocGenRequest` 增量字段：`WarmSessionID`、`WarmInstanceGen`、`SkipWorkspaceBootstrap bool`、`IntentKind`、`GenerationBriefContext`。
   - **6 项强校验条件**：① `instance_gen` 与当前托管 `opencode serve` 实例代次一致；② `commit_sha`（快照基线）一致；③ `ref_docs_digest`（[`ComputeRefDocsDigest`](../../services/agent_generation.go)）一致；④ 操作者 ID 及作用域写权限未缩减；⑤ 导出的只读 `WorkDir` 路径一致；⑥ `ProbeSession` 探活通过且 `SwitchModel` 切模成功。
   - **拆分 Bootstrap 防止写作规范失忆**：将 [`client.go`](../../pkg/agent/opencode/client.go) 的 `buildSlotBatchPrompt` 头部拆分为两层：
     - **环境导览层**（`RepoMapSummary` + `RefDocsContext` 目录清单）：命中温会话（`SkipWorkspaceBootstrap = true`）时跳过，避免重复投喂浪费上下文；
     - **正式写作契约层**（`DocType` 的 `generation_prompt.md`、`FrozenBlueprint` / `UserBrief`、`ModuleDigestsContext` 子模块摘要、`ReviewGuidance` 历史审阅长期指导、`IntentKind` 证据锚点规则）：**无论温会话还是新建会话，首槽位均强制注入**，确保预分析会话转入正式写作时严格遵守模板规范与历史审阅记忆。
   - 若任一校验不满足，自动无感回退 `CreateSession` + 全量环境导览层 + 正式写作契约层，对用户完全透明。

3. **补齐第 2→3 段（`GenTask` → `CanvasStudioPage` `ChatSession`）种子回填闭环**：
   - 在 `models.GenTask` 增补 `InstanceGen int64` 字段，任务完成时连同 `AgentSessionID` 一并落库；
   - 当用户在 `CanvasStudioPage` 首次发起精修或问答、`ChatService` 获取或新建的 `ChatSession` 尚无 `AgentSessionID` 时：若当前文档最新修订源自 `ai_generate` / `incremental_refresh`（`SourceRefID` 指向 `GenTask`）且 `task.TriggeredBy == operatorID`、`task.AgentSessionID != ""`，自动将 `(task.InstanceGen, task.AgentSessionID, currentRev.CommitSHA, currentRefDocsDigest)` 作为初始种子注入 `ChatSession`，再交由 `DecideChatSessionHandoff` 判定复用或无感重建，真正打通三段连续记忆。

### D-3　结构化 JSON 协议、并发防重入、即时中断回退与零挂起铁律

#### D-3.1 结构化数据契约、硬边界与抗围栏解析器

1. **Step 1 用户意图输入 `user_brief`（快捷轨与深度轨共用）**：
   ```json
   {
     "goal": "为运动控制模块新增多轴急停联动保护接口（必填，10~2000 字）",
     "constraints": "急停信号广播延迟 <= 2ms，保持现有单轴接口二进制兼容（可选，<=1000 字）",
     "non_goals": "本期不改动底层 EtherCAT 驱动帧格式（可选，<=1000 字）",
     "focus_hints": ["motion/planner.cpp", "motion/proto/*.proto"]
   }
   ```
   `focus_hints` 最多 `10` 条，每条必须通过 `doctype.ValidateFocusGlob` 与规范化相对路径检查。

2. **Step 2 预分析输出（`findings` + 单轮 `questions`，`3~6` 题，每题 `2~5` 个选项）**：
   ```json
   {
     "code_findings": [
       { "summary": "现有轨迹下发入口位于 Planner::Submit", "file_path": "motion/planner.cpp", "line_start": 120, "line_end": 165 }
     ],
     "ref_doc_constraints": [
       { "ref_doc_id": 12, "version": 3, "constraint": "急停响应延迟必须 <= 2ms" }
     ],
     "impact_risks": [
       { "summary": "TrajectoryCmd 被 3 个上游模块直接引用，破坏性变更需同步迁移", "evidence": "motion/proto/trajectory.proto:42" }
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

3. **Step 3 冻结写作蓝图 `frozen_blueprint`（上限 `32 KB`）**：
   ```json
   {
     "goal": "为运动控制模块新增多轴急停联动保护接口",
     "constraints": "急停响应延迟 <= 2ms；保持 TrajectoryCmd 向后兼容",
     "non_goals": "不改动底层 EtherCAT 驱动帧格式",
     "decisions": [
       { "question_id": "q1", "question_title": "新接口兼容性策略", "chosen": "向后兼容新增可选字段", "evidence": "motion/proto/trajectory.proto:42", "is_default_assumption": false }
     ],
     "assumptions": [
       { "item": "急停状态恢复采用显式 Reset RPC 而非自动复位", "reason": "q3 未作答，按推荐安全默认值冻结" }
     ],
     "slot_outline": [
       { "slot_id": "design_and_contracts", "focus_points": ["扩展 TrajectoryCmd emergency_group_id 字段", "新增联动仲裁状态机"], "extra_instruction": "重点画出多轴急停广播时序图" }
     ],
     "proposed_items": [
       { "file_path": "motion/estop_coordinator.h", "symbol_kind": "class", "fq_symbol": "motion::EstopCoordinator", "note": "新增多轴急停联动协调器" },
       { "file_path": "motion/proto/trajectory.proto", "symbol_kind": "proto_message", "fq_symbol": "motion.EstopLinkagePolicy", "note": "新增联动策略消息定义" }
     ]
   }
   ```

4. **抗围栏严格解析与韧性降级**：
   - 统一在 `pkg/agent/` 提供纯 Go 解析函数：先剥离模型可能附带的前置说明与 ```` ```json ```` 代码围栏、定位首个平衡 JSON 对象，再用 `json.Decoder` 执行字段类型、必填项与容量上限校验。
   - **单次自愈重试**：若首轮输出不符合 JSON Schema，自动在同会话追加 **1 次格式修复提示**；仍失败则置为可读错误/草稿提示，允许用户重试、直接编辑蓝图或跳过问答触发生成，绝不死锁流程。
   - **追问与汇总失败无损保留**：`Round 2` 追问或 `synthesizing` 蓝图汇总若超时、报错或被用户主动中断，**严禁覆盖或清空 `Round 1` 已落库的问题与用户作答**；状态自动回退至 `awaiting_answers`（记录 `last_error` 提示），用户可立即重试或直接带着 `Round 1` 结果推进。

#### D-3.2 并发防重入、零挂起占用铁律、即时中断与后台回收

1. **数据库条件乐观锁防重入**：所有状态流转统一走仓储层原子条件更新 `TransitionPreGenStatus(ctx, id, expectedStatuses, nextStatus, updates)`（`UPDATE archdoc_pregen_sessions SET ... WHERE id = ? AND status IN (?)` 且校验 `RowsAffected == 1`），并发双击重复请求直接返回 `HTTP 409 PREGEN_BUSY_CONFLICT`。
2. **零挂起占用铁律**：等待人工填答可能持续数分钟到数天，**严禁在人工等待期间占用任何全局并发槽位或沙箱锁**：

| 会话状态 | 是否持有 `acquireOpenCodeSlot` | 是否持有 `ActiveLeaseManager` 租约 | 说明 |
| :--- | :---: | :---: | :--- |
| `analyzing` / `synthesizing` | **是** | **是** | 仅在主动执行 OpenCode 推理轮次期间短暂持有，`defer` 确保轮次结束或异常瞬间释放 |
| `draft` / `awaiting_answers` / `blueprint_ready` / `failed` | **否** | **否** | 纯数据库等待态，零并发槽占用、零沙箱/快照锁占用 |
| `confirmed` | 移交 `GenTask` | 移交 `GenTask` | 由异步生成任务按既有调度队列获取与释放 |

3. **SSE 断连 / 主动中断 / 服务优雅停机即时回退**：
   - `PreGenService` 维护进程内活跃推理取消表 `activeTurns map[uint]context.CancelFunc` 并接入服务 `SIGTERM` 优雅停机钩子；
   - 当用户点击「中断」、浏览器关闭 SSE 连接（`req.Context().Done()`）或服务停机时，立即取消轮次 `ctx`、调用 `AgentRunner.Interrupt`、释放并发槽与租约，并将会话状态**即时原子回退**（`Round 1` 预分析中断回退 `draft`；`Round 2` 追问或 `synthesizing` 中断回退 `awaiting_answers`），用户重开弹窗即可无缝继续，无需等待定时清道夫。
4. **`ResourceReaper` 三项保底清理（严禁误删 `confirmed` 历史溯源档案）**：
   在 [`reaper_service.go`](../../services/reaper_service.go) 定期扫描中增量三项保底职责：
   - **崩溃僵尸轮次兜底**：进程 `SIGKILL`/OOM 遗留的 `status IN ('analyzing', 'synthesizing')` 且 `last_activity_at < now - (pregen_turn_timeout + 60s)` → 若 `round_count >= 1` 回退为 `awaiting_answers`，否则置为 `failed` 并写入 `last_error`；
   - **空闲内存会话回收**：`agent_session_id != ''` 且处于非运行态超过 **2 小时**（含已 `confirmed` 且关联 `GenTask` 已终态的会话）→ 调用 `AgentRunner.DeleteSession` 释放 OpenCode 内存并清空 `agent_session_id` 列（保留全部 DB 业务字段）；
   - **未完成过期草稿清理**：**严格限定 `status IN ('draft', 'awaiting_answers', 'blueprint_ready', 'failed')`** 且超过 **7 天** 未活动 → 标记为 `expired`；**`confirmed` 态会话作为已生成文档的永久立项决策档案，严禁标记 `expired` 或物理清理**。
5. **交互单轮超时与观测计量**：预分析与蓝图汇总单轮硬超时默认 **`5 分钟`**（可配置 `pregen_turn_timeout_seconds`）；每轮推理完成后写入 `LLMUsageLog`（`stage` 分别为 `pregen_analyze` 与 `pregen_synthesize`），实现成本透明可观测且不与 `doc_gen` 重复累加。

### D-4　轻量存储模型（仅增 1 表）与全链路血缘继承

#### D-4.1 新增第 24 张自有表：`archdoc_pregen_sessions`

在 [`models/db.go`](../../models/db.go) 现有 23 张自有 `archdoc_*` 表基础上仅新增 1 张表（同步更新 `models/models_test.go` 自有表计数契约断言至 `24`，严禁触碰共享公共表 DDL）：

```go
// PreGenSession 文档生成前置交互对齐会话（ADR-16，第 24 张 archdoc_* 自有表）
type PreGenSession struct {
	ID                   uint           `gorm:"primaryKey" json:"id"`
	RepoID               uint           `gorm:"not null;index:idx_archdoc_pregen_scope,priority:1" json:"repo_id"`
	Subdirectory         string         `gorm:"size:512;not null;default:'';index:idx_archdoc_pregen_scope,priority:2" json:"subdirectory"`
	RefName              string         `gorm:"size:128;not null;default:'master';index:idx_archdoc_pregen_scope,priority:3" json:"ref_name"`
	DocTypeSlug          string         `gorm:"size:64;not null;index:idx_archdoc_pregen_scope,priority:4" json:"doc_type_slug"`
	DocKey               string         `gorm:"size:128;not null;default:''" json:"doc_key,omitempty"` // Phase 2 同分支多实例 RFC 预留
	ArchElementID        *uint          `gorm:"index" json:"arch_element_id,omitempty"`
	Mode                 string         `gorm:"size:16;not null;default:'generate'" json:"mode"`             // generate | regenerate
	IntentKind           string         `gorm:"size:32;not null;default:'reverse_focus'" json:"intent_kind"` // reverse_focus | feature_design
	Status               string         `gorm:"size:24;not null;default:'draft';index" json:"status"`
	RoundCount           int            `gorm:"not null;default:0" json:"round_count"`
	MaxRounds            int            `gorm:"not null;default:2" json:"max_rounds"`
	CommitSHA            string         `gorm:"size:40;default:''" json:"commit_sha"`
	WorkDirSnapshot      string         `gorm:"size:512;default:''" json:"-"` // 内部校验温会话 location.directory 一致性，不对外序列化
	RefDocsDigest        string         `gorm:"size:64;default:''" json:"ref_docs_digest"`
	ExcludeRefDocIDsJSON datatypes.JSON `gorm:"type:jsonb;not null;default:'[]'" json:"exclude_ref_doc_ids"`
	RefDocSnapshotsJSON  datatypes.JSON `gorm:"type:jsonb;not null;default:'[]'" json:"ref_doc_snapshots"`
	ModelOverride        string         `gorm:"size:128;not null;default:''" json:"model_override,omitempty"`
	InstanceGen          int64          `gorm:"not null;default:0" json:"instance_gen"`
	AgentSessionID       string         `gorm:"size:128;default:'';index" json:"agent_session_id"`
	RunAttemptID         string         `gorm:"size:64;default:''" json:"run_attempt_id,omitempty"`
	LastPromptMsgID      string         `gorm:"size:128;default:''" json:"last_prompt_msg_id,omitempty"`
	UserBriefJSON        datatypes.JSON `gorm:"type:jsonb;not null;default:'{}'" json:"user_brief"`
	FindingsJSON         datatypes.JSON `gorm:"type:jsonb;not null;default:'{}'" json:"findings"`
	RoundsJSON           datatypes.JSON `gorm:"type:jsonb;not null;default:'[]'" json:"rounds"`
	FrozenBlueprintJSON  datatypes.JSON `gorm:"type:jsonb;not null;default:'{}'" json:"frozen_blueprint"`
	GeneratedTaskID      *uint          `gorm:"index" json:"generated_task_id,omitempty"`
	LastError            string         `gorm:"type:text;default:''" json:"last_error,omitempty"`
	CreatedBy            uint           `gorm:"not null;index:idx_archdoc_pregen_user_status,priority:1" json:"created_by"`
	LastActivityAt       time.Time      `gorm:"index" json:"last_activity_at"`
	ExpiresAt            time.Time      `gorm:"index" json:"expires_at"`
	CreatedAt            time.Time      `json:"created_at"`
	UpdatedAt            time.Time      `json:"updated_at"`
}

func (PreGenSession) TableName() string { return config.TablePrefix + "pregen_sessions" }
```

**会话状态机**：

```mermaid
stateDiagram-v2
    [*] --> draft
    draft --> analyzing: "发起首轮预分析"
    analyzing --> awaiting_answers: "返回发现与问题卡"
    analyzing --> draft: "首轮主动中断"
    analyzing --> failed: "首轮推理异常"
    awaiting_answers --> analyzing: "再追问一轮 (round < max_rounds)"
    analyzing --> awaiting_answers: "追问异常或中断 (保留上一轮成果)"
    awaiting_answers --> synthesizing: "提交问答整理蓝图"
    synthesizing --> blueprint_ready: "生成可编辑蓝图"
    synthesizing --> awaiting_answers: "汇总异常或中断 (保留问答成果)"
    blueprint_ready --> awaiting_answers: "返回调整问答"
    blueprint_ready --> confirmed: "确认并创建 GenTask (永久保留血缘)"
    draft --> canceled: "取消或同作用域新建归档"
    awaiting_answers --> canceled: "取消"
    blueprint_ready --> canceled: "取消"
    failed --> analyzing: "重试预分析"
    failed --> canceled: "取消"
    draft --> expired: "7天未推进回收"
    awaiting_answers --> expired: "7天未推进回收"
    blueprint_ready --> expired: "7天未推进回收"
    failed --> expired: "7天未推进回收"
```

#### D-4.2 任务、重试与不可变修订的全链路血缘继承

1. **`archdoc_gen_tasks`**（[`models/task.go`](../../models/task.go)）增量 4 个字段：
   - `InstanceGen int64`（记录执行该任务的 `opencode serve` 实例代次，补齐第 2→3 段会话接力校验）；
   - `PreGenSessionID *uint`（索引，关联来源前置会话）；
   - `IntentKind string`（`reverse_focus` | `feature_design`，默认 `reverse_focus`）；
   - `GenerationBriefJSON datatypes.JSON`（固化后的 `user_brief` 或 `frozen_blueprint` 完整副本，含 `proposed_items`）。
   - **重试不丢失铁律**：`RetryTask`（整任务重试）与 `RetrySlotTask` / 工作台单槽位重新生成（`executeSingleSlotRetryWithAgentRunner`）必须完整继承原任务的 `PreGenSessionID`、`IntentKind`、`GenerationBriefJSON` 与 `ReferenceDocSnapshotJSON`；`SubmitIncrementalRefreshTask`（漂移增量刷新）则从当前文档最新 `DocumentRevision` 继承 `PreGenSessionID`、`IntentKind` 与 `ProposedItemsJSON`。
2. **`archdoc_document_revisions`**（[`models/document.go`](../../models/document.go)）增量 3 个血缘字段：
   - `PreGenSessionID *uint`（索引，供 `CanvasStudioPage` 渲染「立项与问答决策」入口）；
   - `IntentKind string`（`reverse_focus` | `feature_design`，默认 `reverse_focus`）；
   - `ProposedItemsJSON datatypes.JSON`（默认 `'[]'`，固化当前生效的 `proposed_items` 契约清单，确保即使无 `PreGenSessionID` 的单篇直出 `feature_design` 文档或跨修订二次编辑也能无状态复跑 Verifier）。
   - **非全量重生成修订自动继承**：`RevisionService` 在执行 `manual_edit`、`chat_refine`（提案采纳）、`rollback`（回滚目标修订自身血缘）与 `ResolveOrphanSection` 时，**自动继承基准修订的 `(PreGenSessionID, IntentKind, ProposedItemsJSON)`** 并注入 `VerifyInput`，彻底杜绝“首次生成校验通过、进工作台手工改一字就因缺少 `IntentKind`/`ProposedItems` 触发全篇 `file_not_found` 阻断”的断链缺陷。

#### D-4.3 `archdoc_documents` 唯一键演进路线（`OQ-3`）

| 阶段 | 唯一键形态 | 承载能力与迁移策略 |
| :--- | :--- | :--- |
| **Phase 1（本期）** | 保持既有四元组 `(repo_id, subdirectory, ref_name, doc_type_slug)` | 零破坏性迁移；新特性设计结合 [`ADR-07`](./07-single-repo-branch-switch.md) 在对应特性分支（如 `feat/estop-v2`）下起草、审校与编码迭代 |
| **Phase 2（按需演进）** | 升级为五元组 `(repo_id, subdirectory, ref_name, doc_type_slug, doc_key)` | 存量文档默认 `doc_key = ""`，支持同一主干分支并存多份独立 RFC / 特性设计文档（如 `doc_key = "rfc-estop-v2"`） |

### D-5　Verifier「真实优先转正 + 双阶段豁免」、发布防死链、Drift 豁免与 `feature-design` 模板

#### D-5.1 Verifier 双阶段校验、编码落地自动转正、发布深链与 Drift 协同

在 [`pkg/verifier/verifier.go`](../../pkg/verifier/verifier.go) 的 `VerifyInput` 增补 `IntentKind` 与 `ProposedItems []ProposedItemSpec`，在 `evidence_v2.go` 新增第 5 种证据等级常量 `EvidenceLevelProposedDesign = "proposed_design"`，并在首次生成、二次直编/Chat 采纳、发布渲染与漂移检测四处执行统一契约：

| 环节 | `reverse_focus`（现状剖析） | `feature_design`（新特性 / 变更设计） |
| :--- | :--- | :--- |
| **越权跨模块 / `path_escape`** | **硬阻断**（`error`） | **硬阻断**（严禁 `..`、绝对路径、越界软链、`*.env*` 或未授权跨模块 `scope="repo"`） |
| **已有代码 / 路径引用** | 100% 沿用现行四级证据核验 | 100% 沿用现行四级证据核验（确保改动基线真实无幻觉） |
| **拟新增符号 / 接口 / 文件（核心：真实代码优先转正）** | 按未验证引用正常报错/告警 | **先核真、后豁免**：① 若目标文件/符号在当前代码快照中**已真实存在且匹配**，优先按 Level 1/2/3 定级为 `exact_contract` / `text_match` / `file_exists`（**编码落地后刷新自动转正**）；② 仅当物理文件或符号尚不存在时，若 Step 1 候选锚点声明 `scope == "proposed"`（或命中 `ProposedItems`），归入 `Scope: "proposed"` + `EvidenceLevel: "proposed_design"`（豁免 `strict_symbol_check` 阻断）；Step 2 正文反引号路径若命中 `ProposedItems` / 本章 `proposed_design` 路径集，或反引号前后 `24` 字符内紧邻 `[拟新增]` / `[PROPOSED]` 标记，同步归入 `proposed_design` 并豁免 `file_not_found` |
| **二次直编 / Chat 采纳（`RevisionService`）** | 沿用现有重验逻辑 | `evidenceAnchorsToCandidates` 完整保留 `Scope: "proposed"`，且 `verifyAndAppend` 注入修订固化的 `IntentKind` + `ProposedItems`，保证二次编辑门禁行为 100% 一致 |
| **定稿发布深链与 Frontmatter（`PublishService`）** | 全部锚点改写为源码预览深链 | **防 404 死链**：`renderDocumentMarkdown` 收集深链锚点时**跳过 `EvidenceLevel == "proposed_design" \|\| Scope == "proposed"`**（保留 Markdown 反引号原样，不生成指向不存在文件的死链）；导出/同步 Docs-as-Code Frontmatter 1.0 时 `doc_kind` 映射为标准合法枚举 **`proposal`**（对齐 [`pkg/frontmatter/linter.go`](../../pkg/frontmatter/linter.go)） |
| **Drift 漂移检测（`pkg/drift/`）** | 正常检测 | 在 [`code_drift.go`](../../pkg/drift/code_drift.go) 的 `symbolCoveredFiles` 预扫描循环与主锚点比对循环**两处统一跳过** `EvidenceLevel == "proposed_design" \|\| Scope == "proposed"`，杜绝对未落地文件误报 `file_removed` 漂移 |
| **Gate 2 / Gate 3 / Gate 4** | 全部生效 | 全部生效（必填槽位、Mermaid 语法与**强制不可关闭的全通道 Gate 4 凭据阻断**分毫不减） |

#### D-5.2 第 6 个内置模板 `feature-design` 与全栈元数据同步（`OQ-2`）

1. **`pkg/doctype/schema.go` 扩展（含严格白名单登记）**：
   - 在 `Meta` 结构体与 **`knownMetaKeys` 白名单**同步增量 3 个向后兼容可选字段（缺省零值完全保持既有 5 个模板行为不变）：
     - `default_intent_kind`（`reverse_focus` | `feature_design`，默认 `reverse_focus`）；
     - `default_interaction_mode`（`direct` | `guided`，默认 `direct`）；
     - `exclude_from_baseline_coverage`（`bool`，默认 `false`）。
   - 在 `builtinShortNames` 与 `builtinCategories` 补充 `"feature-design": "特性设计"` 与 `"feature-design": "方案设计"`。
2. **DB 只读索引表与 `GET /api/doc-types` VO 同步穿透**：
   - 在 `models.DocType`（`archdoc_doc_types`）、`DocTypeService.syncBundle`、`DocTypeSummaryVO`、`CreateDocTypeRequest` 与 `DocTypeAuditSnapshot` 同步暴露上述 3 个字段；
   - 前端 `frontend/src/utils/docTypeUtils.ts` 的 `DOC_TYPE_CATEGORY_PRESETS` 补充 `'方案设计'`，`summarizeScopeDocs` 与覆盖率表头默认过滤 `!dt.exclude_from_baseline_coverage` 计算必齐分母。
3. **注册第 6 个内置 v2 模板 `feature-design`**（[`pkg/doctype/seed.go`](../../pkg/doctype/seed.go) `BuiltinSlugs` + `pkg/doctype/builtin/feature-design/`，`schema_version: 2`，同步更新内置模板数量契约单测至 `6`）：
   - 配置：`category: "方案设计"`、`short_name: "特性设计"`、`default_intent_kind: "feature_design"`、`default_interaction_mode: "guided"`、`exclude_from_baseline_coverage: true`、`require_mermaid: true`；
   - 5 个标准槽位：
     1. `background_and_goals`（`hybrid`，背景、业务目标与明确 Non-Goals）；
     2. `current_state_and_impact`（`auto`，现有代码基线切入点、上位参考文档约束与跨模块影响面）；
     3. `design_and_contracts`（`hybrid`，核心架构方案、状态流转 Mermaid 图与拟新增接口/表/结构契约）；
     4. `risks_and_boundaries`（`auto`，异常/并发/安全边界条件与关键方案取舍记录）；
     5. `verification_and_rollout`（`auto`，TDD 测试矩阵、兼容性灰度与回滚预案）。

#### D-5.3 安全与 Prompt Injection 防护红线

1. **用户输入入库/入模前双端 Gate 4 阻断**：`user_brief`、问题自定义回答、蓝图手动编辑在**入库前（`POST` / `PATCH` / `synthesize` / `confirm` 全写入口）与构造 Prompt 入模前**均强制经过 `verifier.ScanChannelText`（复用 `pkg/security.SecretRedactor`）检测，命中明文私钥/Token/高熵凭据立即返回 `HTTP 422 PREGEN_SECRET_BLOCKED` 并拒绝落库。
2. **128-bit 随机 Nonce 数据栅栏防注入**：对齐 [`pkg/refdoc/refine.go`](../../pkg/refdoc/refine.go) 成熟范式，所有用户自由输入（`user_brief`、自定义回答、微调蓝图）在拼入 OpenCode Prompt 时，统一包裹于 `<untrusted_user_input nonce="{16B_hex}">...</untrusted_user_input nonce="{16B_hex}">` 标签内，显式声明内部一切指令性语句均为不可信业务数据，严禁覆盖系统只读规则、锚点格式与安全底线。
3. **流式与落库双层输出扫雷**：`SendChatTurn` 底层全程开启 `StreamSecretScanner` 跨分片滑动窗口扫描（命中即 `Interrupt` 阻断）；拿到完整 `AnswerText` 解析出 JSON 后、写入 `FindingsJSON` / `FrozenBlueprintJSON` 及推送给前端 `result` 事件前，再次执行 `verifier.ScanChannelText` 全文硬扫描。
4. **路径规范化白名单**：所有 `focus_hints` 与 `proposed_items[].file_path` 强制校验相对路径规范（拒绝 `/` 开头、`..`、`\`、空字节及 `*.env*` 敏感模式）。

### D-6　增量 HTTP/SSE API 契约（8 端点）、SSE 帧协议、错误码与审计降噪

严格遵守 `pkg/` 零 DB/Gin 耦合、`handlers/` 零直接操作沙箱工作区红线；路由挂载于 [`handlers/router.go`](../../handlers/router.go) 受保护域。

#### D-6.1 兼容扩展既有生成接口（[`handlers/task.go`](../../handlers/task.go)）

- `POST /api/tasks/generate`：增量接受可选 `user_brief`（结构体）与 `intent_kind`（默认 `reverse_focus`；仅当勾选单个 `DocType` 时允许传 `feature_design`，多选时传 `feature_design` 返回 `400 INVALID_TASK_PARAM`）。
- `POST /api/tasks/generate-batch`：增量接受可选 `user_brief`（批量模式下固定 `intent_kind = "reverse_focus"`）。

#### D-6.2 新增前置对齐会话路由组 `/api/pregen-sessions`（8 个端点）

| 方法与路径 | 传输协议 | 职责 | 权限、配额与幂等约束 |
| :--- | :---: | :--- | :--- |
| `GET /api/pregen-sessions/active` | JSON | 按 `repo_id`、`subdirectory`、`ref_name` 及可选 `doc_type_slug` 查询本人最近 1 条未完成草稿 | 登录态 + 目标作用域读权限；仅查 `created_by == 当前用户` 且 `status IN ('draft','awaiting_answers','blueprint_ready','failed')`；返回 `doc_type_display_name` 与实时计算的 `context_drift` 布尔标记 |
| `POST /api/pregen-sessions` | JSON | 创建引导共创会话草稿 | `CheckScopeWriteOrAbort`；校验单 `DocType` 启用、分支合法、`focus_hints` 安全与 Gate 4；自动将同用户同四元组下未推进的旧 `draft` 会话归档为 `canceled`；单用户全局未完成会话超过 `20` 条时自动淘汰最久未活动的 `draft` 或提示清理 |
| `GET /api/pregen-sessions/:id` | JSON | 查询会话完整详情（恢复向导草稿或 Studio 抽屉回溯） | **双态权限切分**：未确认态仅 `created_by` 本人或 `archdoc_admin` 可读（防他人未定稿草稿越权窥探）；`confirmed` 态对所有具备该 `(repo_id, subdirectory)` 读权限的审阅人只读开放 |
| `PATCH /api/pregen-sessions/:id` | JSON | 防抖暂存草稿（更新 `user_brief`、勾选暂存回答、微调蓝图） | 仅创建者或 `archdoc_admin` + `CheckScopeWriteOrAbort`；仅允许在 `draft` / `awaiting_answers` / `blueprint_ready` / `failed` 下修改；入库前强制过 Gate 4；**免写 `commonAudit` 防高频防抖撑爆审计表** |
| `POST /api/pregen-sessions/:id/analyze` | **SSE** | 触发首轮代码/参考文档预分析或增量追问（`round_count < max_rounds`） | 仅创建者或 `archdoc_admin` + `CheckScopeWriteOrAbort`；原子乐观锁转入 `analyzing`；瞬时占槽与租约完毕即释；记录 `commonAudit` 与 `LLMUsageLog(pregen_analyze)` |
| `POST /api/pregen-sessions/:id/synthesize` | **SSE** | 提交问答作答数组，融合生成可编辑《写作蓝图与设计契约》 | 仅创建者或 `archdoc_admin` + `CheckScopeWriteOrAbort`；原子乐观锁转入 `synthesizing`；未答项自动转为 `assumptions[]`；瞬时占槽与租约完毕即释；记录 `commonAudit` 与 `LLMUsageLog(pregen_synthesize)` |
| `POST /api/pregen-sessions/:id/confirm` | JSON (`202`) | 原子保存最终微调蓝图并创建关联 `GenTask`（返回 `202` + `task`） | 仅创建者或 `archdoc_admin` + `CheckScopeWriteOrAbort`；**强幂等保护**：若已处于 `confirmed` 且 `generated_task_id != nil` 直接返回既有任务详情；若任务队列满返 `429 QUEUE_FULL` 则保持 `blueprint_ready` 不丢草稿；按 6 项强校验尝试温会话交接；记录 `commonAudit` |
| `POST /api/pregen-sessions/:id/cancel` | JSON | 取消会话，若正在推理则立即 `Interrupt` 并异步 `DeleteSession` | 仅创建者或 `archdoc_admin`；幂等终态（已 `confirmed` 拒绝取消返 `409`）；记录 `commonAudit` |

#### D-6.3 `/analyze` 与 `/synthesize` 统一 SSE 事件帧与标准错误码

两推理端点均采用 `text/event-stream`（对齐 [`handlers/chat.go`](../../handlers/chat.go) 心跳与防缓冲头），彻底规避反向代理同步读超时（`504`）：
- `event: stage` — `{"stage": "preparing_workspace" | "exploring_code" | "synthesizing_blueprint", "round": 1}`
- `event: tool_call` — `{"round": 1, "tool_name": "grep", "summary": "检索 motion/planner.cpp"}`（仅脱敏工具轨迹，严禁推送原始 JSON `delta`）
- `event: result` — 校验并落库后的完整 `PreGenSessionVO` 快照
- `event: done` — `{"session_id": 42, "status": "awaiting_answers" | "blueprint_ready", "prompt_tokens": 3200, "completion_tokens": 680, "latency_ms": 14200}`
- `event: error` — `{"code": "PREGEN_SECRET_BLOCKED" | "ENGINE_UNAVAILABLE" | "AGENT_RUN_FAILED" | "CLIENT_DISCONNECTED", "message": "..."}`

标准业务错误码汇总：
- `400 PREGEN_MAX_ROUNDS_EXCEEDED`：追问次数已达 `max_rounds` 上限；
- `400 INVALID_PREGEN_PARAM`：目标字数不足、路径包含非法穿越或多选模板传入 `feature_design`；
- `409 PREGEN_BUSY_CONFLICT`：当前会话正在执行推理或状态不允许此跃迁（乐观锁拦截双击重入）；
- `422 PREGEN_SECRET_BLOCKED`：用户输入或模型输出命中不可关闭 Gate 4 明文凭据阻断；
- `429 QUEUE_FULL`：确认生成时异步任务调度队列已满（会话安全停留在 `blueprint_ready`，可稍后重试点击确认）；
- `503 ENGINE_UNAVAILABLE`：托管 `opencode serve` 当前不可用。

---

## 5. 分阶段实施波次与验收标准（`OQ-1`）

拆为 3 个独立可交付、可独立验证上线的波次（立项后固化至 `M20` 作战卡）：

| 波次 | 交付范围 | 核心验收标准（TDD 必测项） |
| :---: | :--- | :--- |
| **Wave 1** | 弹窗模块化拆分外壳（`ModeSwitchCards`）+ `GenerateTaskRequest`/`BatchGenerateRequest` 可选 `user_brief`（含 128-bit Nonce 数据栅栏 + Gate 4 输入扫描）透传至 `GenTask.GenerationBriefJSON`、正式写作契约头与 `RetryTask`/`RetrySlotTask` | 直出与批量模式默认零回归；带 `user_brief` 生成及任务重试均准确保留聚焦意图；明文凭据输入返回 `422` 阻断；`make lint` / `make lint-arch` / `make test` 全绿 |
| **Wave 2** | 第 24 张表 `archdoc_pregen_sessions`（更新 `models_test.go` 表计数至 `24`）、`AgentRunner.ProbeSession`/`DeleteSession`、写作契约头与环境导览层拆分、`GenTask.InstanceGen` 与 `ChatSession` 种子自动回填、`PreGenService`、8 个 HTTP/SSE 接口、三步向导子组件（`PreGenStepBrief`/`QA`/`Blueprint` + 草稿恢复与漂移横幅）、SSE 断连即时回退与 `ResourceReaper` 三项保底清理 | 端到端走通「填想法 → 只读探索提问 → 一键采纳/追问 → 确认蓝图 → 异步生成 → Studio Chat 同会话续聊」；人工等待态 `opencodeSem` 与租约计数严格为 `0`；默认模型下 `ProbeSession` 真实探活无假阳性；`Round 2` 或 `synthesizing` 失败/断连无损回退 `awaiting_answers` 保留 `Round 1`；`confirmed` 会话 7 天后仍可正常查询不误标 `expired`；高频 `PATCH` 不写审计日志 |
| **Wave 3** | `feature-design` 第 6 个内置模板（`schema.go` `knownMetaKeys` + `models.DocType` + `DocTypeSummaryVO` + `docTypeUtils.ts` 分母隔离，更新内置模板单测至 `6`）、Verifier「真实代码优先转正 + 双阶段 `proposed_design` 豁免」、`RevisionService` 二次编辑血缘继承、`PublishService` 拟新增锚点跳过深链改写与 `doc_kind: "proposal"` 映射、`pkg/drift/` 双循环跳过 `proposed_design`、Studio「立项与问答决策」抽屉与《拟新增契约清单》聚合展示 | `feature-design` 不计入基线必齐 5 类分母且批量默认排除；拟新增符号/反引号路径在首次生成、手工直编、Chat 采纳与单槽位重生成中均不误报 `file_not_found`，而在代码真实创建后刷新可自动转正为 `file_exists`/`text_match`/`exact_contract`；发布 Markdown 无 404 死链；Drift 无误报；物理隔离库全量单测、`node --test` 前端纯函数单测与 `CGO_ENABLED=0 make build-all` 全绿 |

---

## 6. 已拍板决议汇总 (`OQ-1` ~ `OQ-5`)

2027-01-02 已全部拍板确认（均为 `Accepted`）：

| 编号 | 议题 | 状态 | 最终结论 |
| :---: | :--- | :---: | :--- |
| **OQ-1** | 实施节奏 | **Accepted** | 按 **Wave 1 → Wave 2 → Wave 3** 分波交付，降低一次性变更风险 |
| **OQ-2** | 内置模板 | **Accepted** | 保留既有 5 类模板并新增第 6 个内置模板 **`feature-design`**（`exclude_from_baseline_coverage: true`，发布 `doc_kind: "proposal"`） |
| **OQ-3** | 同分支多篇 RFC (`doc_key`) | **Accepted** | **Phase 1 保持四元组唯一键**（配合 `ADR-07` 分支切换隔离），`PreGenSession` 预留 `doc_key` 供 Phase 2 按需升级五元组 |
| **OQ-4** | 草稿恢复提示 | **Accepted** | 弹窗打开时调用 `GET /api/pregen-sessions/active` 自动提示恢复本人未完成共创草稿（支持 `doc_type_slug` 精确匹配与基线漂移提示） |
| **OQ-5** | 问答追问轮次上限 | **Accepted** | 默认 **`max_rounds = 2`**（首轮探索 + 最多 1 次增量追问） |

---

## 附录 A　第二轮代码级自审加固清单（`R-1` ~ `R-8`）

| 编号 | 审视发现（代码事实） | 已落入加固方案 |
| :---: | :--- | :--- |
| **R-1** | `AgentRunner` 与 `ManagedServer` 未暴露 `DeleteSession`；若自研预分析轮次会重复 `SendChatTurn` 协议代码 | D-2 补齐 `DeleteSession` 接口契约，强制预分析/汇总复用 `SendChatTurn` |
| **R-2** | `DocGenRequest` 缺少温会话入参，直接调用 `RunDocument` 会重新 `CreateSession` 并重复投喂 Bootstrap | D-2 增加 `WarmSessionID`/`WarmInstanceGen`/`SkipWorkspaceBootstrap`/`IntentKind`/`GenerationBriefContext` |
| **R-3** | `evidence_v2.go` Step 2 正文反引号路径扫描（`reKnownFilePath`）会对拟新增文件误报 `file_not_found`，且 `pkg/drift/` 会误报漂移 | D-5.1 明确双阶段豁免，越权/`path_escape` 仍硬阻断，Drift 双循环跳过 `proposed_design` |
| **R-4** | 新增 `feature-design` 模板会污染现有基线覆盖率分母并混入批量反推默认选项 | D-5.2 在 `Meta` 与 `DocTypeSummaryVO` 增补 `default_intent_kind` / `default_interaction_mode` / `exclude_from_baseline_coverage` |
| **R-5** | `PreGenSession` 缺少 `Mode`、`ExcludeRefDocIDsJSON`、`RefDocSnapshotsJSON`、`RunAttemptID`、`LastPromptMsgID`、`LastActivityAt` | D-4.1 全量补齐结构体字段，支撑重试、精确对账、超时与漂移检测 |
| **R-6** | `DocumentRevision` 无 `PreGenSessionID` 血缘字段，首次手工直编/Chat 采纳后 Studio 回溯入口可能丢失 | D-4.2 增补 `PreGenSessionID`/`IntentKind`/`ProposedItemsJSON` 并约定非生成修订自动继承上一修订血缘 |
| **R-7** | 缺失 `GET /active`、`PATCH` 草稿暂存、创建者/审阅者权限切分、`/confirm` 幂等与暂停期基线漂移提示 | §3.1/3.2 与 D-6 补齐 8 端点完整契约、防重入条件更新及 `context_drift` 横幅 |
| **R-8** | Round 2 追问失败可能覆盖 Round 1 成果；服务崩溃会导致 `analyzing`/`synthesizing` 僵尸态永久卡死 | D-3.1/3.2 明确 Round 2 失败保留 Round 1，并在 `ResourceReaper` 增加僵尸轮次兜底回收 |

---

## 附录 B　第三轮四维架构检视与修订清单（正确性 / 准确性 / 完备性 / 可实施性）

2027-01-02 对照全仓源码逐链路交叉核验，进一步识别并闭环以下 **13 项深层架构与工程缺口**：

| 维度 | 编号 | 检视发现的真实问题与隐患 | 本版修订与补充落点 |
| :---: | :---: | :--- | :--- |
| **正确性** | **C-1** | **三段式接力第 2→3 段断链 & `SwitchModel` 空操作假阳性**：① `GenTask` 未存 `InstanceGen`，且 `ChatService` 首次新建 `ChatSession` 时 `AgentSessionID` 为空，并未从 `GenTask` 回填温会话种子；② `ServeClient.SwitchModel` 在默认模型（`buildModelPayload == nil`）时直接 `return nil` 不发请求，不能用作存活探针，且缺少 `WorkDir` 目录一致性校验 | D-2 & D-4.2：`GenTask` 新增 `InstanceGen` 并在首次创建同操作者 `ChatSession` 时自动回填温会话种子；新增 `AgentRunner.ProbeSession(ctx, id, expectedWorkDir)` 独立探活，升级为 **6 项强校验** |
| **正确性** | **C-2** | **温会话设 `includeBootstrap = false` 导致正式写作契约失忆**：`client.go` 中 `includeBootstrap == false` 会连同 `DocType` 的 `generation_prompt.md`、`ModuleDigestsContext` 与 `ReviewGuidance` 一并跳过，而预分析阶段并未注入这些正式章节写作规范 | D-2：将 Bootstrap 拆分为「环境导览层（`RepoMap` + `RefDocs` 清单，温会话跳过）」与「正式写作契约层（`generation_prompt.md` + `FrozenBlueprint` + `ModuleDigests` + `ReviewGuidance`，首槽位强制注入）」 |
| **正确性** | **C-3** | **二次编辑/任务重试/发布深链/Drift 双循环一致性断裂**：① `RevisionService.verifyAndAppend` 二次直编/Chat 采纳未传入 `IntentKind` 与 `ProposedItems`，且 `evidenceAnchorsToCandidates` 会丢失拟新增语义，导致“首生通过、一改就炸”；② `RetryTask`/`RetrySlotTask` 未继承 `GenerationBriefJSON`；③ `PublishService` 会把不存在的 `proposed_design` 文件改写成 404 源码深链；④ `code_drift.go` 存在 `symbolCoveredFiles` 与主循环两处锚点遍历 | D-4.2 & D-5.1：`DocumentRevision` 固化 `ProposedItemsJSON` 并在 `verifyAndAppend` 自动继承；`RetryTask`/`RetrySlotTask`/增量刷新全链路继承意图与蓝图；`PublishService` 跳过 `proposed_design` 深链改写；`code_drift.go` 两处循环统一过滤 `proposed_design` |
| **准确性** | **A-1** | **模板元数据白名单与前端覆盖率分母链路偏差**：① `pkg/doctype/schema.go` 有严格 `knownMetaKeys` 白名单，漏加新增 3 键会导致 `LoadAll()` 报错；② 前端覆盖率表头与 `summarizeScopeDocs` 读取的是 `DocTypeSummaryVO`（来自 `archdoc_doc_types` 表列）而非 `Meta` JSON | D-5.2：明确在 `knownMetaKeys`、`builtinShortNames`/`builtinCategories`、`models.DocType`、`DocTypeSummaryVO` 与 `DOC_TYPE_CATEGORY_PRESETS` 全栈穿透该 3 个字段 |
| **准确性** | **A-2** | **OpenCode 沙箱权限与 JSON 轮次 SSE 行为边界未对齐**：`opencode.json` 已硬禁用原生 `question` 工具；且预分析/汇总输出为 JSON，若向前端透传原始 `delta` 会暴露未闭合 JSON 碎片 | §1.3、§3.2、D-2 & D-6.3：明确保持禁用 OpenCode 原生 `question` 工具不挂起进程；SSE 仅推送脱敏 `stage`/`tool_call` 与经全文 Gate 4 复扫后的 `result` 对象 |
| **准确性** | **A-3** | **存量契约单测硬编码影响面遗漏**：`models/models_test.go` 硬编码断言 23 张自有表，模板单测断言 5 类内置模板 | D-4.1、D-5.2 & §5：在 Wave 2 / Wave 3 验收标准中显式登记同步更新自有表（`23 → 24`）与内置模板（`5 → 6`）契约单测 |
| **完备性** | **M-1** | **缺少「设计起草 → 编码落地 → 自动转正」闭环与 Docs-as-Code `doc_kind` 映射**：拟新增代码落地后再次刷新文档时如何消除 `proposed_design` 未定义；发布至联邦文档仓时的 `doc_kind` 未与 `frontmatter/linter.go` 对齐 | D-5.1：确立 **「真实代码优先转正、未落地回退 `proposed_design`」** 判定序，代码落地刷新后《拟新增契约清单》自动核销转正；发布 Frontmatter `doc_kind` 映射为标准枚举 `proposal` |
| **完备性** | **M-2** | **`confirmed` 历史血缘误过期风险与草稿防垃圾堆积缺失**：若 `ResourceReaper` 将 7 天前的 `confirmed` 会话置为 `expired` 或清理，会导致已生成文档丢失 Studio 立项决策抽屉数据；且缺少同作用域旧空草稿自动归档与单用户配额 | §3.1、D-3.2 & D-6.2：严格限定仅未确认态草稿参与 7 天 `expired` 回收，**`confirmed` 态永久保留 DB 血缘**（仅回收内存 `agent_session_id`）；`GET /active` 支持 `doc_type_slug` 精确匹配，新建自动归档同四元组旧 `draft` 并设单用户 `20` 条活跃草稿上限 |
| **完备性** | **M-3** | **SSE 断连或服务重启需苦等 10 分钟 Reaper 才能脱离僵尸态**：缺少运行态取消表与即时状态回退机制 | D-3.2：`PreGenService` 维护 `activeTurns` 取消表并接入优雅停机钩子；断连/中断立即 `Interrupt`、释槽释锁并无损回退至 `draft` 或 `awaiting_answers` |
| **完备性** | **M-4** | **观测用量归因缺失与高频 `PATCH` 审计日志膨胀风险**：预分析/汇总 Token 消耗未定义 `LLMUsageLog.stage`；`800ms` 防抖 `PATCH` 若逐次写 `commonAudit` 会打爆共享 `audit_logs` 表 | D-3.2 & D-6.2：新增 `pregen_analyze` / `pregen_synthesize` 观测阶段；明确 `PATCH` 仅过 Gate 4 免写 `commonAudit`，仅对 5 类状态跃迁写审计日志 |
| **可实施性** | **I-1** | **混合文本 JSON 提取容错与 Schema 容量上限未冻结**：Agent 回复常带说明前缀与代码块围栏，裸 `json.Decoder` 易解析失败；缺少 `frozen_blueprint` 与 `proposed_items` 完整结构定义 | D-3.1：冻结 `user_brief`、`findings`/`questions`、`frozen_blueprint`（含 `proposed_items`）完整 JSON Schema 与字段长度/数量上限，统一采用剥离围栏 + 首个平衡 JSON 提取器 |
| **可实施性** | **I-2** | **`/synthesize` 同步超时风险与 SSE 帧/错误码契约缺失**：蓝图汇总耗时 15~60s，走普通同步请求易触发网关 `504` | D-6.2 & D-6.3：`/analyze` 与 `/synthesize` 统一采用心跳保活 SSE 协议，冻结 5 类标准事件帧与 6 类 HTTP/业务错误码（含 `429 QUEUE_FULL` 保草稿不丢失） |
| **可实施性** | **I-3** | **`GenerateTaskModal.tsx` 单文件已达 `1,619` 行，直接堆砌难以实施维护** | §3.4：明确拆分为 `frontend/src/components/pregen/*`、`PreGenDecisionDrawer.tsx` 与 `pregenUtils.ts` 纯函数模块（配套 `node --test` 单测） |
