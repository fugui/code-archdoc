---
id: "doc://archdoc/code-archdoc/adr/16"
title: "文档生成前置交互对齐与引导式设计起草架构"
layer: service
subsystem: archdoc
service: code-archdoc
doc_kind: adr
status: proposed
owner: "code-archdoc 模块负责人"
---

# ADR-16　文档生成前置交互对齐与引导式设计起草架构

- **日期**：2027-01-02（基线 `e951419`）
- **状态**：提议中（`Proposed`）—— 待审阅拍板 `OQ-1` ~ `OQ-5` 后冻结 SDD 契约与 `M20` 作战卡
- **范围**：在既有 `code-archdoc` 反推生成能力上补齐**前置意图对齐**与**引导式预分析问答**，同时兼容「现状反推」与「新特性 / 变更设计」两类写作场景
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
| **生成入口 UI** | 弹窗配置范围、分支、策略、模型、参考文档范围与 `1~N` 个 `DocType`，直接提交异步任务 | [`GenerateTaskModal.tsx`](../../frontend/src/components/GenerateTaskModal.tsx) |
| **任务入参** | `GenerateTaskRequest` 仅含范围、分支、`DocType`、`Mode`、`Model`、`ExcludeRefDocIDs`，零用户意图输入 | [`generation_service.go`](../../services/generation_service.go) |
| **编排与并发** | `GenerationOrchestrator` 通过 `acquireOpenCodeSlot` 控制并发，复用 `ActiveLeaseManager` 保护沙箱与快照租约 | [`agent_generation.go`](../../services/agent_generation.go)、[`lease_manager.go`](../../services/lease_manager.go) |
| **只读视图导出** | `ExportReadOnlySubmoduleView`（无 `.git`、`git archive`）与 `ExportReadOnlyRefView`（内容寻址 `ref_views/v1_<digest>/`） | [`snapshot_views.go`](../../services/snapshot_views.go)、[`ref_doc_views.go`](../../services/ref_doc_views.go) |
| **运行时会话** | 单常驻 `opencode serve` 支持 `CreateSession`（`location.directory`）、`SwitchModel`、`Interrupt`、`DeleteSession` 与 `/api/event` SSE | [`client.go`](../../pkg/agent/opencode/client.go)、[`types.go`](../../pkg/agent/types.go) |
| **数据与门禁** | 23 张自有 `archdoc_*` 表；`archdoc_documents` 以 `(repo_id, subdirectory, ref_name, doc_type_slug)` 四元组唯一；Verifier 四级证据 + 不可关闭 Gate 4 | [`db.go`](../../models/db.go)、[`document.go`](../../models/document.go)、[`evidence_v2.go`](../../pkg/verifier/evidence_v2.go)、[`secret_gate.go`](../../pkg/verifier/secret_gate.go) |

### 1.2 核心痛点 (`P-1` ~ `P-4`)

| 编号 | 痛点现象 | 影响与根因 |
| :---: | :--- | :--- |
| **P-1** | **零意图盲写** | 触发弹窗无任何补充意图入口，所有背景与聚焦诉求只能等整篇文档生成完毕后，再进 `CanvasStudioPage` 逐段返工精修。 |
| **P-2** | **代码事实与人的意图未先对齐** | 尤其是新特性 / 变更设计场景，代码仓只存在「旧现状」，不存在「新设计意图」；若不先读码再针对性发问，AI 只能猜测边界与方案取舍，产生空泛或偏离预期的内容。 |
| **P-3** | **交互模式缺乏显式分层** | 现有界面标题与流程完全围绕「反推」设计，既未区分「低摩擦速出」与「深度共创」，也没有清晰的步骤心智模型（填想法 -> 看预分析与问答 -> 定蓝图 -> 正式生成）。 |
| **P-4** | **新特性设计的门禁与唯一键边界缺失** | Verifier Gate 1 默认面向「已存在代码符号」校验，新特性方案必然包含尚未编码的新接口/新表/新结构体；同时 `archdoc_documents` 的四元组唯一键若不明确演进路线，同分支多篇特性设计会出现覆盖风险。 |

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
| **方案 A：显式双模式 + 三步结构化向导 + 单表 + 三段式单 Session 接力** | 在现有触发弹窗顶层提供显式「直接反推 / 引导共创」双模式切换卡；引导共创采用 Step 1 -> Step 2 -> Step 3 向导；后端新增 1 张 `archdoc_pregen_sessions` 表，复用同一托管 OpenCode 会话串联预分析、正式生成与 Studio Chat | 与现有能力和界面自然融合；交互心智极度清晰；避免无边界闲聊；预分析成果无缝延续进正式生成与审校 | 需新增 1 张表、6 个轻量 API 与三步向导 UI 组件 | **推荐采纳** |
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
- 默认保持「直接反推」，确保既有用户零学习成本；若用户从特定入口（如后续「起草设计方案」快捷按钮）打开，则默认选中「引导共创」。
- 切换至「引导共创」时：
  - `DocType` 选择器自动切换为**单选**（聚焦单篇深度对齐）；
  - 弹窗宽度按需由 `width="lg"` 切换为 `width="xl"`，为 Step 2 问答卡片与 Step 3 蓝图预览提供充足空间；
  - 底部主按钮文案实时变为 **「开始代码预分析与提问 →」**。
- 「直接反推」模式下在模式与 `DocType` 之间新增轻量折叠项 **「补充关注点 / 写作说明（可选）」**（映射到 `user_brief.goal`），满足低摩擦补充诉求。

### 3.2 三步向导线框与状态流转

进入「引导共创」后，弹窗顶部固定显示三步进度条，每步均有明确的输入、产出与逃生按钮：

```text
  (1) 明确范围与想法  ──────>  (2) 预分析与澄清问答  ──────>  (3) 确认蓝图并生成
       ● 当前步骤                  ○ 待开始                      ○ 待开始
```

#### Step 1：明确范围、定位与初始想法

- **作用域栏**：沿用代码仓、子目录范围、分支切换（[`RepoBranchSelector`](../../frontend/src/components/RepoBranchSelector.tsx)）、模型选择与参考文档范围（`RefDocSelectionTree`）。
- **单选 `DocType`** + **显式写作定位切换**（两枚互斥语义胶囊）：
  - `现状深度剖析`（`intent_kind = "reverse_focus"`）：聚焦解释已有实现，默认保持 Verifier 严格事实校验；
  - `新特性 / 变更设计`（`intent_kind = "feature_design"`）：聚焦方案起草与接口演进，明确提示拟新增符号将归类为「拟新增契约」而不按缺失代码阻断。
- **结构化初始想法卡片**（提供 2~3 个快捷填充示例胶囊降低书写门槛）：
  - **核心目标 / 要解决的问题**（必填或至少 10 字，例如：「为运动控制模块新增多轴急停联动保护接口」）；
  - **已知约束与明确不做（Non-Goals）**（选填）；
  - **重点关注目录 / 文件或参考文档**（选填，提示相对路径）。
- **底部按钮**：
  - 主按钮：`开始代码预分析与提问 →`
  - 次级逃生按钮：`跳过问答，带此说明直接生成`（直接创建携带 `generation_brief_json` 的 `GenTask`，无需经过预分析）。

#### Step 2：代码与参考文档预分析 → 结构化澄清问答

- **探索中态（`analyzing`）**：顶部展示可折叠实时 SSE 探索日志，透明显示 OpenCode 实际检索了哪些源码文件与挂载的参考文档（`ref_views/v1_<digest>/`），增强可信度；支持随时点击「中断探索」。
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

- 一页纸**可编辑冻结摘要**（由后端从 Step 1 + Step 2 决策综合生成）：
  1. **目标、范围与 Non-Goals**（可内联编辑）；
  2. **已敲定的关键决策表**（问题 / 选定方案 / 依据来源 / 是否为默认假设）；
  3. **按当前 `DocType` 槽位映射的逐章提纲**：逐一列出每个 `slot_id` 的标题、写作要点与可微调的单槽位补充指令；已被人工锁定的槽位显式打标 **「🔒 锁定豁免，本次不重写」**；
  4. **门禁策略提示**：若为 `feature_design`，显式提示拟新增接口/表/结构体将标记为 `拟新增契约` 供审阅人核对。
- **底部按钮**：`← 返回调整问答`、`确认蓝图并开始正式生成`（提交后无缝切入现有 `GenTask` 实时进度监控视图）。

### 3.3 事后可追溯联动（`CanvasStudioPage`）

当 `GenTask` 关联了 `pregen_session_id` 时，在 [`CanvasStudioPage.tsx`](../../frontend/src/pages/CanvasStudioPage.tsx) 顶部工具栏增加一枚只读按钮 **「立项与问答决策」**，点击滑出 `@code/common` `<Drawer>` 展示冻结的立项背景、Q&A 决策表、未答假设与预分析发现，让后续审阅人无需翻找外部记录即可核对「为什么这样设计」。

---

## 4. 六项核心架构决策 (`D-1` ~ `D-6`)

### D-1　双轨入口与批量边界

- **快捷轨（`direct`）**：保持现有 `POST /api/tasks/generate` 与 `POST /api/tasks/generate-batch` 的多 `DocType` 拆单与批量能力，仅增量接收可选 `user_brief` 结构体（含 `goal`、`constraints`、`non_goals`、`focus_hints`）。
- **深度轨（`guided`）**：严格限定单 `(repo_id, subdirectory, ref_name, doc_type_slug)` 作用域；不支持在批量模式开启多模块同步问答（避免交互指数膨胀）。

### D-2　三段式单 Session 连续接力与无感重建

在 [`ADR-15` D-2.3](./15-agent-first-generation-and-ir-simplification.md) 的「生成 → Canvas Studio Chat」二段式接力基础上，扩展为 **「`PreGenSession` → `GenTask` → `CanvasStudioPage` Chat」三段式单 Session 连续接力**：

1. **只读工作区零冗余复用**：预分析阶段直接复用 `SnapshotService.ExportReadOnlySubmoduleView`（无 `.git` 只读视图）与 `RefDocService.ExportReadOnlyRefView`（`ref_views/v1_<digest>/`），保证预分析与后续生成看到完全一致的提交快照与参考文档集合。
2. **复用 5 项强校验条件**：从 `PreGenSession` 转入 `GenTask`（以及后续转入 Studio Chat）时，仅当以下 5 项同时成立才直接复用 `agent_session_id`：
   - `instance_gen` 与当前托管 `opencode serve` 实例代次一致；
   - `commit_sha`（快照基线）一致；
   - `ref_docs_digest`（[`ComputeRefDocsDigest`](../../services/agent_generation.go)）一致；
   - 操作者 ID 及作用域写权限未发生缩减；
   - 会话仍存在（必要时通过 `SwitchModel` 探测存活并切换目标模型）。
3. **无感重建兜底**：任一条件失效（如服务重启、分支切换、参考文档更新、会话被回收）时，自动创建新 Session，并把持久化在 `archdoc_gen_tasks.generation_brief_json` 中的冻结蓝图与 Q&A 决策作为权威引导上下文注入首轮提示，对用户完全透明。

### D-3　结构化协议、并发槽位与租约纪律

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

蓝图汇总轮次返回 `frozen_blueprint` 对象，包含 `goal`、`constraints`、`non_goals`、`decisions[]`、`assumptions[]`、`slot_outline[]`（逐槽位 `slot_id`、`focus_points[]`、`extra_instruction`）及 `proposed_items[]`（仅 `feature_design` 模式）。

- **解析失败韧性**：若首轮输出不符合 JSON Schema，自动在同会话触发 **1 次格式修复提示**；仍失败则降级为可读的草稿摘要提示，并允许用户直接编辑蓝图或跳过问答继续生成，绝不死锁流程。

#### D-3.2 零挂起占用铁律（并发槽位与租约纪律）

等待人工填答可能持续数分钟到数天，**严禁在人工等待期间占用全局并发资源**：

| 会话状态 | 是否持有 `acquireOpenCodeSlot` | 是否持有 `ActiveLeaseManager` 租约 | 说明 |
| :--- | :---: | :---: | :--- |
| `analyzing` / `synthesizing` | **是** | **是** | 仅在主动执行 OpenCode 推理轮次期间短暂持有，轮次结束立即释放 |
| `awaiting_answers` / `blueprint_ready` / `draft` | **否** | **否** | 纯数据库等待态，零并发槽占用、零沙箱锁占用 |
| `confirmed` | 移交 `GenTask` | 移交 `GenTask` | 由异步生成任务按既有流程获取与释放 |

- **资源回收联动**：由 `ResourceReaper` 定期扫描并清理：
  - 空闲超过 **2 小时** 且处于等待态的 `agent_session_id`（调用 `DeleteSession` 释放 OpenCode 内存，仅保留 DB 持久化草稿与问答状态，后续提交自动无感重建）；
  - 超过 **7 天** 未推进的未确认会话标记为 `expired`。
- **单轮超时**：预分析/汇总轮次复用 `ADR-15` 无进展看门狗，并设较短的交互硬超时（默认 `5 分钟`，可配）。

### D-4　轻量存储模型（仅增 1 表）与文档唯一键演进路线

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
	IntentKind          string         `gorm:"size:32;not null;default:'reverse_focus'" json:"intent_kind"` // reverse_focus | feature_design
	Status              string         `gorm:"size:24;not null;default:'draft';index" json:"status"`
	RoundCount          int            `gorm:"not null;default:0" json:"round_count"`
	MaxRounds           int            `gorm:"not null;default:2" json:"max_rounds"`
	CommitSHA           string         `gorm:"size:40;default:''" json:"commit_sha"`
	RefDocsDigest       string         `gorm:"size:64;default:''" json:"ref_docs_digest"`
	ModelOverride       string         `gorm:"size:128;not null;default:''" json:"model_override,omitempty"`
	InstanceGen         int64          `gorm:"not null;default:0" json:"instance_gen"`
	AgentSessionID      string         `gorm:"size:128;default:'';index" json:"agent_session_id"`
	UserBriefJSON       datatypes.JSON `gorm:"type:jsonb;not null;default:'{}'" json:"user_brief"`
	FindingsJSON        datatypes.JSON `gorm:"type:jsonb;not null;default:'{}'" json:"findings"`
	RoundsJSON          datatypes.JSON `gorm:"type:jsonb;not null;default:'[]'" json:"rounds"`
	FrozenBlueprintJSON datatypes.JSON `gorm:"type:jsonb;not null;default:'{}'" json:"frozen_blueprint"`
	GeneratedTaskID     *uint          `gorm:"index" json:"generated_task_id,omitempty"`
	LastError           string         `gorm:"type:text;default:''" json:"last_error,omitempty"`
	CreatedBy           uint           `gorm:"not null;index" json:"created_by"`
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

#### D-4.2 `archdoc_gen_tasks` 增量字段

在 [`models/task.go`](../../models/task.go) 增加 3 个轻量字段，确保任务重试、跨实例重建与 Studio 回溯不依赖会话活跃态：
- `PreGenSessionID *uint`（索引，关联来源会话）；
- `IntentKind string`（`reverse_focus` | `feature_design`，默认 `reverse_focus`）；
- `GenerationBriefJSON datatypes.JSON`（固化后的 `user_brief` 或 `frozen_blueprint` 快照）。

#### D-4.3 `archdoc_documents` 唯一键演进路线

| 阶段 | 唯一键形态 | 承载能力与迁移策略 |
| :--- | :--- | :--- |
| **Phase 1（本期）** | 保持既有四元组 `(repo_id, subdirectory, ref_name, doc_type_slug)` | 零破坏性迁移；新特性设计建议结合 [`ADR-07`](./07-single-repo-branch-switch.md) 在对应特性分支下起草与审校 |
| **Phase 2（按需演进）** | 升级为五元组 `(repo_id, subdirectory, ref_name, doc_type_slug, doc_key)` | 旧文档默认 `doc_key = ""`，支持同一主分支并存多份独立 RFC / 特性设计文档（如 `rfc-estop-v2`） |

### D-5　Verifier 门禁分级适配与安全防腐

#### D-5.1 按 `intent_kind` 分级处理 Gate 1 证据校验

| `intent_kind` | 已有代码/路径引用 | 越权跨模块引用 | 拟新增符号 / 接口 / 表 | Gate 2 / Gate 3 / Gate 4 |
| :--- | :--- | :--- | :--- | :--- |
| **`reverse_focus`** | 100% 沿用现行四级证据规则 | 硬阻断 | 按未验证引用正常处理 | 全部保持不变 |
| **`feature_design`** | 100% 沿用现行四级证据规则（确保改动基线真实） | **硬阻断** | 提示模型标注 `[拟新增]` 并上报 `scope = "proposed"`；归类为新证据类型 `proposed_design`，**豁免 `strict_symbol_check` 阻断**，并在 Studio 单独聚合为《拟新增契约清单》，严禁伪造为物理代码命中 | 全部保持不变（Gate 4 凭据阻断强制不可关闭） |

#### D-5.2 安全与 Prompt Injection 防护红线

1. **用户输入凭据阻断**：`user_brief`、问题自定义回答、蓝图手动编辑在**入库前与入模前**均强制经过 `pkg/security` `SecretRedactor` / Gate 4 检测，命中明文凭据立即拦截并提示脱敏。
2. **Nonce 数据栅栏防注入**：所有用户输入与外部参考文档摘要在构造 OpenCode 提示词时，统一包裹于带随机 nonce 的只读数据边界内，明确声明其为「不可信业务上下文数据」，严禁覆盖系统安全边界与只读工具策略。
3. **流式输出扫雷**：预分析与蓝图汇总的 SSE 事件流全程启用 `StreamSecretScanner`（跨片段缓冲检测）。
4. **路径安全**：用户填写的 `focus_hints` 必须通过 `doctype.ValidateFocusGlob` 与 `sandbox.SafeJoin` 校验，严禁绝对路径、`..` 穿越与敏感文件模式（`*.env*`）。

### D-6　增量 HTTP/SSE API 契约与权限审计

保持 `pkg/` 纯 Go 零 DB/Gin 依赖红线；所有写/交互端点统一接入 `CheckScopeWriteOrAbort` 三层 RBAC 与 `commonAudit` 审计（响应与日志均脱敏）。

1. **兼容扩展既有接口**（[`handlers/task.go`](../../handlers/task.go)）：
   - `POST /api/tasks/generate` 与 `POST /api/tasks/generate-batch` 增量接受可选字段 `user_brief` 与 `intent_kind`（仅单篇直出可传入 `feature_design`）。
2. **新增前置对齐会话路由组 `/api/pregen-sessions`**（注册于 [`handlers/router.go`](../../handlers/router.go) 受保护路由域）：

| 方法与路径 | 职责 | 关键约束 |
| :--- | :--- | :--- |
| `POST /api/pregen-sessions` | 创建草稿会话（记录作用域、定位、`user_brief`） | 校验单 `DocType` 启用状态、路径白名单与凭据 Gate 4 |
| `GET /api/pregen-sessions/:id` | 查询会话详情（支持关闭弹窗后恢复草稿与 Studio 只读回溯） | 校验作用域读/写权限与归属 |
| `POST /api/pregen-sessions/:id/analyze` | 触发预分析或增量追问（SSE 推送探索进度与最终问题卡） | 瞬时占用 `acquireOpenCodeSlot` 与快照租约，完毕立即释放；限 `round_count < max_rounds` |
| `POST /api/pregen-sessions/:id/synthesize` | 提交本轮问答选择，汇总生成可编辑《写作蓝图与设计契约》 | 未答项显式标记为推荐假设；瞬时占用槽位与租约 |
| `POST /api/pregen-sessions/:id/confirm` | 冻结蓝图并创建关联 `GenTask`（返回 `202` + `task`） | 乐观状态校验（仅 `blueprint_ready`），按 5 项强校验尝试三段式复用 `agent_session_id` |
| `POST /api/pregen-sessions/:id/cancel` | 取消会话并按需调用 `Interrupt` / `DeleteSession` | 幂等终态流转，立即释放运行态资源 |

---

## 5. 分阶段实施波次与验收标准

建议拆为 3 个独立可交付波次（立项后固化至 `M20` 作战卡），确保每步均可独立测试与上线：

| 波次 | 交付范围 | 核心验收标准 |
| :---: | :--- | :--- |
| **Wave 1** | 弹窗双模式显式切换外壳 + `GenerateTaskRequest`/`BatchGenerateRequest` 可选 `user_brief` 透传至 `GenTask` 与逐槽位 Prompt | 直出模式默认零回归；带 `user_brief` 生成的文档明显体现聚焦意图；`make lint` / `make test` 全绿 |
| **Wave 2** | `archdoc_pregen_sessions` 数据表、`PreGenService`、6 个 HTTP/SSE 接口、三步向导 UI（Step 1~3）与三段式单 Session 接力 | 端到端走通「填想法 -> 只读探索提问 -> 采纳/追问 -> 确认蓝图 -> 异步生成」；人工等待态并发槽与租约计数为 `0`；`opencode serve` 重启后可基于 `generation_brief_json` 无感重建 |
| **Wave 3** | `feature_design` 门禁 `proposed_design` 适配、Studio「立项与问答决策」只读回溯抽屉、可选 `feature-design` 内置模板与全量回归 | `feature_design` 下拟新增符号不触发 `strict_symbol_check` 阻断且在 Studio 独立聚合展示；Gate 4 凭据阻断覆盖用户输入与 SSE 探索流；物理隔离库全量单测与前端单测全绿 |

---

## 6. 待拍板议题 (`OQ-1` ~ `OQ-5`)

审阅本 ADR 时，请重点确认以下 5 项决策（括号内为推荐默认项）：

| 编号 | 议题 | 选项 | 推荐与理由 |
| :---: | :--- | :--- | :--- |
| **OQ-1** | **实施节奏** | A. 按 Wave 1 -> 2 -> 3 分波交付 / B. 一次合并完成 Wave 1~3 | **推荐 A**：Wave 1 可最快落地「显式模式卡 + 可选补充说明」，降低一次性变更风险 |
| **OQ-2** | **内置模板** | A. 复用既有 5 类模板 + 新增 `feature-design` 专用内置模板 / B. 仅复用既有 5 类模板 | **推荐 A**：新特性/变更设计有专属章节结构（背景目标、Non-Goals、方案选型、拟新增契约、影响面与回滚），配合引导共创体验最佳 |
| **OQ-3** | **同分支多篇 RFC (`doc_key`)** | A. Phase 1 维持四元组（靠特性分支隔离），Phase 2 再扩 `doc_key` / B. Phase 1 直接升级五元组唯一键 | **推荐 A**：避免触碰现有发布路径、漂移与前端路由契约，待特性设计高频使用后再平滑升级五元组 |
| **OQ-4** | **草稿恢复提示** | A. 在弹窗内提示「检测到未完成的引导共创草稿，是否继续」 / B. 仅在任务/会话列表中查看 | **推荐 A**：前置对齐可能中断后次日继续，弹窗自动提示恢复可显著减少重复提问成本 |
| **OQ-5** | **问答轮次上限** | A. 默认 `max_rounds = 2` / B. 默认 `max_rounds = 3` | **推荐 A**：1 轮通常已能覆盖 80% 澄清需求，保留 1 次追问足够收敛，同时防止交互拖沓 |
