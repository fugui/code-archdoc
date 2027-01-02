---
id: "doc://archdoc/code-archdoc/adr/17"
title: "业务代码仓文档交付架构、两段式发布与仓库级聚合提 MR 工作流"
layer: service
subsystem: archdoc
service: code-archdoc
doc_kind: adr
status: active
owner: "code-archdoc 模块负责人"
depends_on:
  - "doc://archdoc/code-archdoc/adr/12"
  - "doc://archdoc/code-archdoc/adr/15"
  - "doc://archdoc/code-archdoc/adr/16"
---

# ADR-17　业务代码仓文档交付架构、两段式发布与仓库级聚合提 MR 工作流

- **日期**：2027-01-02（定稿修订版，代码基线 `108e0a9`）
- **状态**：已采纳（`Accepted` — `OQ-1` ~ `OQ-5` 已拍板定稿，承接并深化 [`ADR-12`](./12-git-backed-document-versioning-and-branching.md) Phase 2，可进入 `M21` 分波实施；详见 [`22-m21-repo-doc-git-delivery-and-mr-workflow.md`](../04-tasks/22-m21-repo-doc-git-delivery-and-mr-workflow.md)）
- **范围**：解决反推设计文档（`Document`）与业务代码仓之间的交付关系，确立**「两段式发布解耦 + 策略前置 + 仓库级聚合交付抽屉（主入口）+ 审校页轻量状态胶囊（快捷入口）+ 四级树统一同步体验」**的全系统设计方案，并明确防外部覆盖、防自触发漂移死循环、门禁复用与 API 契约草案
- **关联文档**：
  - [`00-north-star-vision.md`](../01-features/00-north-star-vision.md)（Git-first 活文档与双向自愈闭环）
  - [`02-docs-as-code-repo-spec.md`](../01-features/02-docs-as-code-repo-spec.md)（联邦三层仓库拓扑、YAML Frontmatter 1.0、`AGENTS.md` 百行规范与资产进仓红黑榜）
  - [`06-v2-git-first-evolution-blueprint.md`](../02-design/06-v2-git-first-evolution-blueprint.md)（v2 Git-first 演进蓝图与 `Graduate to Git` 移交机制）
  - [`ADR-03`](./03-evidence-anchor-and-publish-mount.md)（跨提交证据锚点与 `publish_dir` 挂载发布契约）
  - [`ADR-06`](./06-document-review-and-refine-studio.md)（Canvas Studio 审校批注篮与精修工作台）
  - [`ADR-07`](./07-single-repo-branch-switch.md)（单仓目标分支切换基线）
  - [`ADR-12`](./12-git-backed-document-versioning-and-branching.md)（Phase 1/M18 上位文档仓与双轨凭据已落地；Phase 2 由本 ADR 深化）
  - [`ADR-15`](./15-agent-first-generation-and-ir-simplification.md)（四级证据锚点、不可关闭 Gate 4 凭据硬门禁）
  - [`ADR-16`](./16-pre-generation-interactive-alignment.md)（`feature-design` 模板与 `proposed_design` 拟新增契约锚点）

---

## 1. 背景、核心矛盾与现状基座盘点

### 1.1 现状代码事实核验（基线 `bf3ccf8`）

通过核对当前仓库实现，底层渲染与提 MR 基础设施已具备大半，真正的缺口集中在**服务编排、漂移护栏与全系统交互模型**：

| 层次 | 现有能力与代码事实 | 代码锚点 |
| :--- | :--- | :--- |
| **发布通道** | `PublishService` 抽象持有 `publisher.PublishSink` 接口，但启动入口当前仅注入 `LocalFSPublishSink`。点击「发布」仅经 Verifier 硬门禁后原子落盘宿主机 `publish_dir/` 供 `code-bench` 挂载浏览与 ZIP 导出，与业务代码仓保持纯只读绑定 | [`services/publish_service.go`](../../services/publish_service.go)、[`main.go`](../../main.go#L171)、[`pkg/publisher/fs_sink.go`](../../pkg/publisher/fs_sink.go) |
| **目标感知渲染（已预埋）** | `pkg/publisher/renderer.go` 已实现 `RenderTargetBusinessRepo`、`GraduateToGit`、`DocRelDir`、`BusinessRepoFrontmatter` 与 `MapFrontmatterDocKind`（含 `feature-design` → `proposal` 映射），且已有单测 `TestRenderMarkdownTargetAwareAndGraduateToGit`，但尚未接入任何服务层调用 | [`pkg/publisher/renderer.go`](../../pkg/publisher/renderer.go#L52-L115)、[`pkg/publisher/publisher_test.go`](../../pkg/publisher/publisher_test.go#L403) |
| **Git 平台 API 与双轨凭据（已落地）** | `CodeArtsClient` 已实现 `EnsureBranch`、多文件原子 `CommitFiles`、`ListOpenMergeRequests`、`CreateOrUpdateMergeRequest`（严禁直推 `main`/`master`）；`DocRepoService.ResolveCodeArtsClient` 已实现「仓库级 AES-256-GCM 独立加密 Token 覆盖 > 平台默认 CodeArts Token 兜底」。**缺口**：`gitprovider.Provider` 尚未提供 `GetMergeRequest` 用于合入状态收敛 | [`pkg/gitprovider/types.go`](../../pkg/gitprovider/types.go)、[`pkg/gitprovider/codearts.go`](../../pkg/gitprovider/codearts.go)、[`services/doc_repo_service.go`](../../services/doc_repo_service.go#L1029)、[`models/doc_repo.go`](../../models/doc_repo.go) |
| **上位参考文档提 MR（M18 已落地）** | 四级架构树上位节点（`system` / `product` / `subsystem` / `group`）已打通 `DocRepoConfigModal` + `RefDocStudioPage` + `SubmitRefDocMRModal` 闭环；**缺口**：底层业务代码仓的反推设计文档（`Document`）尚未接通提 MR 闭环，两者状态语言未统一 | [`RefDocStudioPage.tsx`](../../frontend/src/pages/RefDocStudioPage.tsx)、[`SubmitRefDocMRModal.tsx`](../../frontend/src/components/refdoc/SubmitRefDocMRModal.tsx)、[`DocRepoConfigModal.tsx`](../../frontend/src/components/coverage/DocRepoConfigModal.tsx) |
| **漂移引擎（存在缺口）** | `pkg/drift/code_drift.go` 与 `services/drift_service.go` 尚未按受管文档路径过滤变更文件，也未分离 `published_commit_sha` 与 `synced_doc_commit_sha`；一旦文档 MR 合入业务仓导致 `HEAD` 前进，将面临自触发漂移误报风险。`pkg/frontmatter/linter.go` 已提供 `IsManagedDocPath` 可复用 | [`pkg/drift/code_drift.go`](../../pkg/drift/code_drift.go)、[`services/drift_service.go`](../../services/drift_service.go)、[`pkg/frontmatter/linter.go`](../../pkg/frontmatter/linter.go#L291) |
| **数据表与内置模板** | `models/db.go` 当前共注册 **24 张**自有 `archdoc_*` 表（含 M18 新增的 `archdoc_scope_doc_repos` / `archdoc_repo_git_auths` 与 M20 新增的 `archdoc_pregen_sessions`）；`pkg/doctype/builtin/` 当前含 **6 类**内置模板：`system-architecture`、`data-and-contract`、`ops-and-config`、`agents-context`、`code-walkthrough`、`feature-design` | [`models/db.go`](../../models/db.go#L18-L45)、[`models/document.go`](../../models/document.go)、[`models/module.go`](../../models/module.go)、[`pkg/doctype/seed.go`](../../pkg/doctype/seed.go) |

### 1.2 五大产品与工程痛点（`P-1` ~ `P-5`）

| 编号 | 痛点现象 | 本质根因与影响 |
| :---: | :--- | :--- |
| **P-1** | **「发布」与「入仓」语义混淆** | `StudioTopBar` 上的「发布」按钮仅将文档落盘至门户 `publish_dir/`，用户直观上易误以为文档已同步至代码仓，形成严重心智断层。 |
| **P-2** | **单仓多模块多文档下的 MR 碎片化** | 实际仓库（如包含多个子模块的 C++ Monorepo）往往一次反推/刷新 10~20 篇文档；若仅按单篇粒度逐一弹窗提 MR，将产生大量碎片化 MR，刷屏打扰业务仓 Maintainer。 |
| **P-3** | **路径无标准与低信噪比资产误入仓** | 若让每篇文档手工填写目标路径，百仓规模下目录必然混乱；且 `code-walkthrough`（源码导读）等强耦合实现细节的文档长期入仓会制造大量无效 Diff 噪音。 |
| **P-4** | **受管同步与冷启动移交边界不清** | 部分存量仓希望平台长期托管更新（`docs/archdoc/`），部分试点仓希望冷启动审校完成后移交 Git 成为唯一事实源（`Graduate to Git`）；若交互未显式区分，容易出现「平台覆盖工程师手改」的信任危机。 |
| **P-5** | **外部手改覆盖与自触发漂移循环** | 缺乏仓内文件内容冲突检测会静默覆盖同事在 IDE 内的直接修订；缺乏受管文档路径过滤与双 SHA 隔离，文档 MR 合入后会导致漂移雷达立即误报死循环。 |

### 1.3 本期边界与显式 Non-Goals

1. **严禁 Web Studio ↔ Git 自由双向同步覆盖**：延续 `ADR-12` 决议，拒绝把开发者在业务仓任意改写的 Markdown 自动反解析回平台槽位与批注表；移交 Git 后即切为只读索引态。
2. **严禁机器人直推或强推受保护主干**：全部写入严格走固定前缀机器人分支（`archdoc/sync/<sanitized_ref>`）并通过 Merge Request 合入。
3. **不将远程 Git / MR 提交耦合进 `POST /api/documents/:id/publish`**：保持站内门户定稿发布的低延迟、原子性与确定性，即使 CodeArts 临时不可用也不阻塞审校定稿。
4. **不破坏 `ADR-07` 单仓单活跃分支语义**：本 ADR 沿用 `archdoc_documents` 当前目标分支基线，同仓多分支并存（`F-20`）仍保留在 `ADR-12` Phase 3。

---

## 2. 候选方案评估与核心心智模型

### 2.1 四套系统级交互方案对比

| 候选方案 | 核心设计 | 优点 | 缺点与风险 | 结论 |
| :--- | :--- | :--- | :--- | :---: |
| **方案 A：仅在 Canvas Studio 顶栏加「提交 MR」按钮** | 每篇文档审校完毕后，在编辑页单独点击提 MR | 入口直观、实现路径短 | 缺仓库级全局视野；整仓 15 篇文档需重复操作 15 次；难以清晰管理 `portal_only` / `managed_sync` / `graduate_to_git` 策略 | ❌ 放弃（仅作辅助快捷入口吸收） |
| **方案 B：点击「发布」时自动异步提 MR 到代码仓** | 将定稿发布与业务仓 MR 合并为同一动作 | 看似少一次点击 | 审校 10 篇触发 10 次分支/MR 震荡；用户对「什么时候该推代码仓」与「写入哪个路径」丧失掌控感；与 `portal_only` 冲突 | ❌ 放弃 |
| **方案 C：两段式发布解耦 + 策略前置 + 仓库级聚合交付抽屉（主）+ 审校页轻量状态胶囊（辅）** | 单篇定稿发布只管进门户并进入「待入仓清单」；仓库级 `<Drawer>` 一次勾选多篇聚合提 1 个干净 MR；Canvas Studio 仅做轻量状态透出与单篇快捷触发 | 完美匹配多模块仓库现实；彻底消除 MR 碎片化；审校心流与代码仓交付互不打扰；与 M18 四级树上位文档仓语言统一 | 需新增 2 张轻量自有表与 1 套仓库交付编排服务/抽屉组件 | ✅ **采纳** |
| **方案 D：新建一级菜单「文档交付中心」** | 在侧边栏新增独立菜单集中处理所有仓库 MR | 可汇总全平台待同步项 | 割裂 `架构文档全景` 与 `未关联代码仓` 上下文，增加菜单层级与来回跳转成本 | ❌ 放弃 |

### 2.2 正交双状态机模型

将**「审校定稿态（平台单篇生命周期）」**与**「代码仓同步态（仓库交付生命周期）」**彻底解耦为两个正交维度：

```mermaid
stateDiagram-v2
    state "审校生命周期 (Document.status)" as Review {
        [*] --> draft: 生成 / 修订
        draft --> approved: 单篇定稿发布 (过 Verifier 硬门禁)
        approved --> draft: 撤回 / 增量刷新产生新草稿
    }

    state "代码仓同步态 (Document.git_sync_status)" as GitSync {
        [*] --> not_applicable: portal_only 或 DocType 策略跳过
        [*] --> pending_sync: 定稿后进入待入仓清单
        pending_sync --> mr_open: 仓库级聚合或单篇提交 MR
        mr_open --> synced: MR 已合并 (managed_sync)
        mr_open --> graduated: MR 已合并 (graduate_to_git)
        mr_open --> pending_sync: MR 已关闭未合并 / 定稿出新版本
        mr_open --> conflict: 目标文件被仓内外部手改
        pending_sync --> conflict: 预检发现仓内外部手改
        conflict --> mr_open: 人工确认覆写并更新 MR
        synced --> pending_sync: 修订新版本并再次定稿
        graduated --> pending_sync: 管理员显式重新接管 (可选逃生口)
    }

    Review --> GitSync: approved 驱动进入待同步队列
```

**关键约束**：
- 只有 `status == approved` 的定稿版本允许进入 `pending_sync` 并提交 MR（杜绝未审校草稿绕过 `SC-12` 权限隔离与 `SC-04` 安全门禁进入 Git 历史）。
- `drifted`（双维漂移雷达）作为独立保鲜告警继续生效；漂移修复并重新定稿后，`git_sync_status` 自动从 `synced` 切回 `pending_sync`（若存在 Open MR 则标记「新版待更新至 MR !iid」）。

### 2.3 三种仓库托管契约矩阵

按**仓库**一次定义同步契约，无需每篇文档重复决策：

| 托管模式 (`delivery_mode`) | 适用仓库类型 | 默认路径前缀 | 文件头部标记 | MR 合并后平台行为 |
| :--- | :--- | :--- | :--- | :--- |
| **`portal_only`** | 暂不接入业务仓 MR 的仓、强合规禁入仓 | 不写入代码仓 | — | 仅在 `code-bench` 门户消费与导出 ZIP |
| **`managed_sync`** | 存量老仓（过渡期由平台长期维护反推文档） | 除 `AGENTS.md` 外统一落位 `docs/archdoc/` | 写入 `DO NOT EDIT MANUALLY` 只读提示注释与精简平台元信息 | 置为 `synced`；后续源码变更仍在平台刷新 → 定稿 → 再次提 MR 更新 |
| **`graduate_to_git`** | 试点与主力新仓（对齐北极星 Docs-as-Code 终局） | 业务仓标准路径：`AGENTS.md`、`docs/`、`docs/proposals/` | **不写** `DO NOT EDIT` 注释；输出标准 YAML Frontmatter 1.0 | 置为 `graduated`（平台内转为**只读索引态**），后续由工程师在 IDE 通过 `/sync-doc` 与代码同 PR 演进 |

---

## 3. 全系统界面与操作交互架构（UX 与前端工程规范）

### 3.1 端到端用户旅程与四大界面触点分工

```mermaid
flowchart LR
    P["触点 1: 同步策略配置<br/>(ArchTree / RepoCoverage / AdminOps)<br/>一次定义模式 + 路径映射 + 凭据"]
    S["触点 3: Canvas Studio<br/>单篇审校 -> 定稿发布<br/>顶部轻胶囊透出同步态"]
    D["触点 2: 仓库级交付抽屉<br/>(核心主入口)<br/>Staging 勾选 + 预览/Diff + 聚合提 MR"]
    M["CodeArts Merge Request<br/>(archdoc/sync/ref 幂等复用)<br/>Maintainer Review & Merge"]
    R["触点 4: 架构全景与漂移雷达<br/>统一徽章 + 合入自动收敛<br/>漂移修复后回流待同步"]

    P --> S
    S -->|"进入待入仓清单"| D
    S -.->|"单篇快捷提 MR"| M
    D -->|"多篇打包 1 个聚合 MR"| M
    M -->|"合入/关闭状态收敛"| R
    R -.->|"新提交触发漂移"| S
```

| 界面位置 | 对应页面 / 文件 | 承担职责 | 操作粒度 |
| :--- | :--- | :--- | :---: |
| **触点 1：同步策略配置** | [`ArchTreeCoveragePage.tsx`](../../frontend/src/pages/ArchTreeCoveragePage.tsx)、[`RepoCoveragePage.tsx`](../../frontend/src/pages/RepoCoveragePage.tsx)、[`AdminOpsPage.tsx`](../../frontend/src/pages/AdminOpsPage.tsx) | 平台默认 CodeArts 凭据与仓库独立授权管理；单仓托管模式、路径覆盖规则与 `[skip ci]` 默认开关 | 平台默认 + 单仓覆盖 |
| **触点 2：仓库级交付抽屉**（**主入口**） | 在 `ArchTreeCoveragePage` 与 `RepoCoveragePage` 的每个仓库行拉起新建 `RepoGitDeliveryDrawer` | 聚合展示本仓全部文档同步态、Pre-flight 入仓渲染预览/Diff、外部手改冲突告警、多选打包一键提 1 个聚合 MR | 仓库 + 活跃分支 |
| **触点 3：Canvas Studio 顶栏**（**轻量辅助**） | [`CanvasStudioPage.tsx`](../../frontend/src/pages/CanvasStudioPage.tsx)、[`StudioTopBar.tsx`](../../frontend/src/components/studio/StudioTopBar.tsx) | 「发布」更名为「定稿发布」；紧邻显示状态驱动的 Git 同步胶囊与单篇快捷菜单；`graduated` 态展示只读横幅 | 单篇（可直达本仓抽屉） |
| **触点 4：架构全景与漂移雷达** | `ArchTreeCoveragePage`、[`DriftRadarPage.tsx`](../../frontend/src/pages/DriftRadarPage.tsx) | 统一上位参考文档（M18）与底层业务仓反推文档的 Git 同步徽章；漂移修复定稿后提示「更新代码仓 MR」 | 全局巡检与治理 |

### 3.2 触点 1：开箱即用的 `DocType` → 仓内路径默认映射规则

遵循 [`02-docs-as-code-repo-spec.md`](../01-features/02-docs-as-code-repo-spec.md) 资产进仓红黑榜，平台预置以下默认规则，确保业务团队**零配置即可提 MR**，单仓策略弹窗仅用于按需覆写：

| 内置 `DocType` (`slug`) | 默认是否入仓 | `graduate_to_git` 整仓路径 | `graduate_to_git` 子模块路径 (`<subdir>`) | `managed_sync` 路径策略 |
| :--- | :---: | :--- | :--- | :--- |
| `agents-context` | **是** | `AGENTS.md` | `<subdir>/AGENTS.md` | 同左（直接落位供本地 AI Agent 消费，可选省略 Frontmatter） |
| `system-architecture` | **是** | `docs/architecture.md` | `<subdir>/docs/architecture.md` | `<managed_root>/architecture.md` 或 `sub/<subdir>/architecture.md` |
| `data-and-contract` | **是** | `docs/contracts.md` | `<subdir>/docs/contracts.md` | `<managed_root>/contracts.md` 或 `sub/<subdir>/contracts.md` |
| `ops-and-config` | **是** | `docs/runbook.md` | `<subdir>/docs/runbook.md` | `<managed_root>/runbook.md` 或 `sub/<subdir>/runbook.md` |
| `feature-design` | **是** | `docs/proposals/<slug>.md` | `<subdir>/docs/proposals/<slug>.md` | `<managed_root>/proposals/<slug>.md` 或 `sub/<subdir>/proposals/<slug>.md` |
| `code-walkthrough` | **否（默认跳过）** | —（仅留门户浏览） | —（仅留门户浏览） | —（策略允许单仓显式放开） |

> 注：`<managed_root>` 默认值为 `docs/archdoc`；单仓策略中支持按 `doc_type_slug` 覆盖开关与目标相对路径模板，所有路径经 `sandbox.NormalizeSubdir` / 相对路径校验，严禁绝对路径、`..` 穿越或 `.git/`。

单仓策略弹窗复用 `@code/common` `<Modal>`，并在顶部直接透出当前仓库生效的双轨 CodeArts 授权来源（`仓库独立授权` / `平台统一授权` / `未配置写授权`）；未配置时提供直达 [`AdminOpsPage.tsx`](../../frontend/src/pages/AdminOpsPage.tsx) 的引导链接。

### 3.3 触点 2：仓库级「代码仓文档交付抽屉」（核心主入口）

在 `ArchTreeCoveragePage` 与 `RepoCoveragePage` 的每个仓库行操作区（紧邻「生成文档」「导出 ZIP」），增加一枚状态感知触发按钮：
- 存在已定稿待入仓文档时：`同步到代码仓 (3)`（主色徽章角标）；
- 存在未合并 Open MR 且无新增待提交变更时：`MR !48 评审中 ↗`（点击可打开抽屉或直跳 MR）；
- 全部应入仓文档均已同步/移交时：`代码仓已同步`（低调绿标）；
- 策略为 `portal_only` 时隐藏数字角标，点击直接打开策略说明与一键开启引导。

点击后拉起 `@code/common` `<Drawer>`（宽幅 `xl`），结构分为三段：

```text
+---------------------------------------------------------------------------------+
| 代码仓文档交付 · demo-cpp-motion-ctrl                           [策略配置] [关闭] |
| 目标分支: main | 模式: 受管同步 (docs/archdoc/) | 授权: 平台统一 Token [刷新状态]  |
+---------------------------------------------------------------------------------+
| 活跃 MR: !48 评审中 (archdoc/sync/main -> main) · 更新于 10 分钟前      [打开 ↗]  |
+---------------------------------------------------------------------------------+
| [x] 待提交变更 (3 篇)                                            [预览选中 Diff] |
|   [x] motion / 数据模型与接口契约 v3  -> docs/archdoc/sub/motion/contracts.md    |
|       [更新]  (上次同步 v2 · commit a1b2c3d)                                     |
|   [x] 整仓 / 系统架构设计 v2          -> docs/archdoc/architecture.md            |
|       [新增]                                                                     |
|   [ ] sensor / 运维与配置手册 v1      -> docs/archdoc/sub/sensor/runbook.md      |
|       [外部手改冲突!] 仓内文件自上次同步后被他人修改                  [查看 Diff]  |
|       -> [ ] 我已核对 Diff，确认本次覆写并在 MR 描述中注明冲突                     |
|                                                                                 |
| 已同步 (2 篇) · 按策略跳过 (1 篇: 源码导读)                              [展开 ▾] |
+---------------------------------------------------------------------------------+
| 提交分支: archdoc/sync/main  (将幂等更新现有 MR !48，不重复建单)                   |
| MR 标题:  [ docs(archdoc): 同步 demo-cpp-motion-ctrl 架构文档 (3 篇)          ]  |
| Commit:   [ docs(archdoc): sync architecture docs [skip ci]                   ]  |
| [x] Commit 附加 [skip ci]（避免纯文档更新触发全量编译测试）                        |
|                                                [取消]  [预览渲染]  [提交聚合 MR] |
+---------------------------------------------------------------------------------+
```

核心交互细节：
1. **眼见为实的 Pre-flight 预览**：点击「查看 Diff / 预览渲染」调用 `preview` 接口，直接展示经过 `RenderTargetBusinessRepo` 转换后的真实入仓 Markdown（源码证据链接已重写为仓内相对路径 `#L_start-L_end`、Frontmatter 1.0 已渲染、无 404 站内深链）及与目标分支现存文件的 Unified Diff。
2. **外部手改冲突显式保护**：凡判定为 `external_modified` 或 `unmanaged_exists` 的条目，**默认取消勾选**并在行内显式标黄/标红告警；只有人工核对 Diff 后手动勾选「确认覆写并在 MR 描述中注明冲突」才允许并入本次提交。
3. **固定机器人分支幂等复用**：默认推送 `archdoc/sync/<sanitized_ref>`；若该分支已存在 `Open` MR，自动复用该分支执行新提交并更新 MR 描述，杜绝重复建单。
4. **失败可诊断与无静默失败**：若凭据失效（`401/403` / `CH.00401008`）或触发 Gate 4 凭据拦截，抽屉内原位展示明确错误摘要与可点击修复路径（跳转 `AdminOpsPage` 或对应文档 `CanvasStudioPage`）。

### 3.4 触点 3：Canvas Studio 审校台（克制联动）

在 [`StudioTopBar.tsx`](../../frontend/src/components/studio/StudioTopBar.tsx) 中**不堆砌**目标路径、分支、Commit 输入框，保持专注审校心流，仅做 3 项克制改进：
1. **文案精确化**：现有「发布」按钮更名为「**定稿发布**」（Tooltip 明确说明：锁定当前修订发布至门户知识库，并按仓策略进入代码仓待提交清单）。
2. **紧邻新增「Git 同步胶囊」**（仅 `status == approved` 时展示，状态驱动）：
   - `portal_only` / 策略跳过：不展示或弱化展示 `仅门户` 灰标；
   - `pending_sync`：`待入代码仓` → 点击弹出轻量下拉菜单：
     - 「仅将本篇提交 MR」（弹出路径已按规则预填的精简确认弹窗，复用同一 `submit-mr` 接口）；
     - 「查看本仓待提交清单 (N 篇)」（直接打开仓库级交付抽屉）；
   - `mr_open`：`MR !48 评审中 ↗`（若当前已重新定稿出新版，显示 `v4 待更新至 MR !48`）；
   - `synced`：`已同步代码仓`；
   - `graduated`：`已移交 Git`（并在画布顶部渲染信息横幅：「本文档已移交业务代码仓作为唯一事实源，请在 IDE 中修改并通过 PR 演进」；常规编辑/精修/再发布操作默认只读锁定，保留管理员逃生口见 §6 `OQ-2`）。
3. **定稿后非阻塞轻引导**：点击「定稿发布」成功后，Toast 附带轻量快捷动作：`已定稿发布至门户 · [提交 MR 到 <repo>]`，用户连续审校下一篇时无需理会，急于入仓时一点直达。

### 3.5 触点 4：四级架构树全景统一与双维漂移雷达闭环

1. **四级架构树语言统一**：在 [`ArchTreeCoveragePage.tsx`](../../frontend/src/pages/ArchTreeCoveragePage.tsx) 中，上位节点（`system` / `product` / `subsystem` / `group`，对应 M18 `archdoc_scope_doc_repos` 与 `RefDoc`）与底层业务仓节点（`module` / 业务代码仓，对应本 ADR）复用同一套轻量同步徽章规范（`待入仓` / `MR !iid` / `已同步` / `外部冲突` / `已移交`）。
2. **漂移保鲜闭环**：在 [`DriftRadarPage.tsx`](../../frontend/src/pages/DriftRadarPage.tsx) 中，当用户完成「增量刷新 → 审校 → 定稿发布」后，条目状态自动流转为「已更新，待同步至代码仓」，并附「打开本仓交付抽屉」快捷动作，形成完整「代码变更 → 漂移告警 → 文档刷新定稿 → MR 回推业务仓」闭环。

### 3.6 前端规范与门禁对齐

- 所有新增弹窗与侧边抽屉严格复用 `@code/common` 的 `<Modal>`、`<Drawer>`、`useConfirm` 与 `StatusTag`，严禁手写 `position: fixed` 全屏遮罩；
- 全部颜色与层级严格引用 `theme.css` 的 `--color-*`（亮/暗双模）与 `--z-index-*` Token，确保 `make lint` 中 `check-overlay-guard.mjs` 与 `check-select-guard.mjs` 零告警通过；
- 不新增独立全局裸样式选择器，遵循扁平 BEM 命名约定。

---

## 4. 后端领域架构、数据模型、底层护栏与 API 契约草案

### 4.1 数据模型增量（24 → 26 张 `archdoc_*` 自有表）

严格遵守 `ADR-01` 表前缀隔离与零共享表 DDL 红线，仅新增 2 张自有表并向 `archdoc_documents` 增加向后兼容冗余同步列：

#### 新增表 1：`archdoc_repo_git_delivery_policies`（`models.RepoGitDeliveryPolicy`）

| 字段 | 类型与约束 | 说明 |
| :--- | :--- | :--- |
| `id` | `PK` | 主键 |
| `repo_id` | `uint, uniqueIndex` | 关联共享台账 `repositories.id` |
| `delivery_mode` | `varchar(24), not null, default 'managed_sync'` | `portal_only` \| `managed_sync` \| `graduate_to_git`（未建策略行时服务层缺省值亦为 `managed_sync`，仅用户显式触发提交 MR，零自动推送侵入） |
| `managed_root_dir` | `varchar(256), default 'docs/archdoc'` | `managed_sync` 模式受管根目录（规范化相对路径） |
| `path_overrides_json` | `jsonb, default '{}'` | 按 `doc_type_slug` 覆盖 `{ enabled, path_pattern }` |
| `branch_prefix` | `varchar(64), default 'archdoc/sync'` | 机器人分支前缀（强制防直推主干） |
| `append_skip_ci` | `boolean, default true` | Commit Message 是否默认附加 `[skip ci]`（已采纳 `OQ-4`，提交前允许单次取消） |
| `auto_index_on_merge` | `boolean, default true` | 预留：MR 合入后是否联动 `ADR-13` 索引刷新 |
| `omit_agents_frontmatter` | `boolean, default true` | `AGENTS.md` 入仓时是否省略 YAML Frontmatter（已采纳 `OQ-3`，仅保留顶部单行引用元信息） |
| `updated_by` / timestamps | `uint* / time` | 审计与更新时间 |

#### 新增表 2：`archdoc_doc_git_deliveries`（`models.DocGitDelivery`）

| 字段 | 类型与约束 | 说明 |
| :--- | :--- | :--- |
| `id` | `PK` | 主键 |
| `repo_id` / `ref_name` | `uint, index` / `varchar(128), index` | 目标仓库与分支 |
| `delivery_mode` | `varchar(24), not null` | 本批次执行时的快照模式（`managed_sync` \| `graduate_to_git`） |
| `source_branch` | `varchar(255), not null` | 机器人推送分支（如 `archdoc/sync/main`） |
| `mr_iid` / `mr_url` | `bigint` / `varchar(512)` | CodeArts Merge Request 编号与链接 |
| `mr_state` | `varchar(24), index` | `open` \| `merged` \| `closed` \| `failed` |
| `commit_sha` | `varchar(64)` | 本批次提交在机器人分支产生的最新 SHA |
| `merge_commit_sha` | `varchar(64)` | 收敛为 `merged` 后记录目标分支合入 SHA（供双 SHA 隔离） |
| `items_json` | `jsonb, not null` | 本次提交文档快照列表：`[{ doc_id, doc_type_slug, revision_no, target_path, file_action, content_sha256, overwrite_confirmed }]` |
| `created_by` / timestamps | `uint / time` | 发起人与创建/收敛时间 |

#### 增量字段：`archdoc_documents`（向后兼容默认值，支撑 O(1) 状态展示）

| 新增字段 | 类型与默认值 | 用途 |
| :--- | :--- | :--- |
| `git_target_path` | `varchar(512), default ''` | 最近计算/同步的业务仓相对路径 |
| `git_sync_status` | `varchar(24), default 'not_applicable', index` | `not_applicable` \| `pending_sync` \| `mr_open` \| `synced` \| `graduated` \| `conflict` |
| `synced_revision_no` | `int, default 0` | 最近一次已成功合入业务仓的文档修订号 |
| `synced_doc_commit_sha` | `varchar(64), default ''` | 文档 MR 合入目标分支的提交 SHA（用于漂移快速跳过） |
| `synced_content_sha256` | `varchar(64), default ''` | 最近一次平台写入业务仓的渲染后正文 SHA-256（用于外部手改冲突检测） |
| `active_mr_iid` / `active_mr_url` | `bigint, default 0` / `varchar(512), default ''` | 当前关联的 Open MR 引用 |
| `graduated_at` | `time*, nullable` | 正式移交 Git SSOT 的时间戳（非空即表示进入只读索引态） |

### 4.2 目标感知渲染与特殊文档适配

1. **复用 `pkg/publisher/renderer.go`**：调用 `RenderMarkdown` 时传入 `Target: RenderTargetBusinessRepo`、`GraduateToGit: (mode == "graduate_to_git")`、`DocRelDir: path.Dir(targetPath)` 与构建好的 `BusinessRepoFrontmatter`（复用 `MapFrontmatterDocKind` 自动将 `feature-design` 映射为 `proposal`）。
2. **拟新增契约锚点适配（对接 `ADR-16`）**：当 `feature-design` 含 `evidence_level == "proposed_design"` 的拟新增文件/符号引用时，业务仓渲染器严禁生成指向尚不存在文件的相对路径 Markdown 链接（防 404），统一保留纯文本并附加 `[拟新增]` 语义标注。
3. **相对链接基准一致性**：仓内源码证据链接基于 `DocRelDir` 与源码仓根相对路径动态计算（例如从 `docs/archdoc/sub/motion/contracts.md` 指向 `motion/axis_controller.hpp` 计算为 `../../../../motion/axis_controller.hpp#L21-L38`），确保在 CodeArts Web 与本地 IDE 中点击均直达源码行。
4. **`AGENTS.md` 精简规则**：遵循 [`02-docs-as-code-repo-spec.md`](../01-features/02-docs-as-code-repo-spec.md) §5 百行预算，当 `omit_agents_frontmatter == true` 且目标为 `AGENTS.md` 时，输出精简头部引用行替代完整 YAML Frontmatter。

### 4.3 三大底层安全与可靠性护栏

#### 护栏 1：门禁不可绕过与凭据零泄露（`SC-04`）
- 提 MR 前强制复核每篇入选文档的目标修订 `rev.CanApprove == true && vReport.BlockerCount == 0`；
- 对每篇文档经过 `RenderTargetBusinessRepo` 渲染后的最终字节流再执行一次 `security.NewSecretRedactor()`（Gate 4 终检），任一文档命中明文凭据立即以 `422 VERIFIER_BLOCKED` 整批阻断，绝不允许敏感信息永久污染 Git 历史；
- 复用 `DocRepoService.ResolveCodeArtsClient` 双轨凭据解析，日志、响应与 `commonAudit` 审计快照严禁出现明文 Token。

#### 护栏 2：外部手改冲突四态检测
针对每篇目标文档在目标分支 `HEAD` 上的 `targetPath` 文件内容与 `doc.SyncedContentSHA256` 进行比对（优先读取已同步本地只读沙箱最新 ref，必要时回源校验），输出明确四态：

| 冲突状态 | 判定条件 | 抽屉默认行为 |
| :--- | :--- | :--- |
| **`create`** | 目标路径在业务仓当前分支不存在 | 默认勾选（`file_action: "create"`） |
| **`clean_update`** | 目标路径存在，且当前 SHA-256 与 `doc.SyncedContentSHA256` 一致 | 默认勾选（`file_action: "update"`） |
| **`unmanaged_exists`** | 目标路径存在，但 `doc.SyncedContentSHA256` 为空（仓内已有非平台维护文件） | **默认取消勾选** + 标黄告警，需人工确认覆写 |
| **`external_modified`** | 目标路径存在，且当前 SHA-256 ≠ `doc.SyncedContentSHA256`（自上次同步后被他人修改） | **默认取消勾选** + 标红告警，需核对 Diff 并确认覆写 |

#### 护栏 3：防自触发漂移死循环 + MR 状态自动收敛
1. **受管路径过滤**：在 `pkg/drift/code_drift.go` 的 `CodeDriftInput` 扩展 `IgnoredPaths []string` / `IgnoredPrefixes []string`，在 `services/drift_service.go` 调用时注入仓库策略的 `managed_root_dir` 与 `pkg/frontmatter.IsManagedDocPath` 判定。当 `DiffNameStatus(published_commit_sha, remote_head_sha)` 的全部变更文件均命中忽略规则时，直接返回 `HasDrift = false`（`ParsedFiles = 0`）；混合变更时仅忽略受管文档文件。
2. **双 SHA 快速跳过路径**：当 `remote_head_sha == doc.SyncedDocCommitSHA` 时，无需执行 `DiffNameStatus`，O(1) 判定无代码漂移。
3. **MR 状态自动收敛**：在 `pkg/gitprovider/types.go` 的 `Provider` 接口与 `codearts.go` 中补齐 `GetMergeRequest(ctx, projectID, mrIID int64) (*MergeRequest, error)`。在交付抽屉打开、用户点「刷新状态」及后台巡检时轮询处于 `mr_open` 的批次：
   - 若 MR 状态变为 `merged`：将对应文档 `git_sync_status` 更新为 `synced`（`managed_sync`）或 `graduated`（`graduate_to_git`，同时写 `graduated_at`），记录 `synced_revision_no`、`synced_content_sha256` 与 `synced_doc_commit_sha`（及 `merge_commit_sha`），清零 `active_mr_*`；
   - 若 MR 状态变为 `closed`：将文档回退为 `pending_sync` 并清零 `active_mr_*`，便于后续重新提交。

### 4.4 RESTful API 契约清单

全部接口位于受保护路由组，写操作与单仓交付读取权限复用 `RBACService.CheckScopeWritePermission(ctx, user, repoID, "")`（即 `IsRepoLevelWriter`：管理员或仓库负责人/成员，详见 [`services/rbac.go`](../../services/rbac.go#L32-L79)）；写操作统一接入 `commonAudit` 记录审计日志：

| 方法与路径 | 说明 | RBAC 守卫 | 关键错误码 |
| :--- | :--- | :--- | :--- |
| `GET /api/repos/:repo_id/git-delivery-policy` | 查询仓库代码仓交付策略与生效双轨凭据来源 | 登录态 | `404` 仓不存在 |
| `PUT /api/repos/:repo_id/git-delivery-policy` | 创建/更新仓库交付策略（模式、根目录、路径覆写、`[skip ci]`） | `CheckScopeWritePermission` | `400` 路径穿越 / 非法枚举、`403` 越权 |
| `GET /api/repos/:repo_id/git-delivery-plan` | 聚合返回本仓文档 Staging 分组清单、外部冲突四态、活跃 MR 与凭据状态 | 登录态 | `404` 仓不存在 |
| `POST /api/repos/:repo_id/git-delivery/preview` | 对指定文档列表执行 `RenderTargetBusinessRepo` 渲染并与仓内现存文件生成 Unified Diff | `CheckScopeWritePermission` | `400` 非法 doc_id、`403` 越权 |
| `POST /api/repos/:repo_id/git-delivery/submit-mr` | 聚合或单篇统一提 MR 入口（原子多文件 Commit + 幂等创建/更新机器人分支 MR） | `CheckScopeWritePermission` | `403` 越权、`409` 存在未确认外部冲突、`422` `VERIFIER_BLOCKED` / 未配置写凭据 / 含非 `approved` 文档（严禁 `draft` 直提） |
| `POST /api/repos/:repo_id/git-delivery/refresh-mr-status` | 立即查询本仓活跃 MR 状态并执行合入/关闭状态收敛 | 登录态（写收敛幂等） | `502` Git 平台不可达 |
| `POST /api/documents/:id/reclaim-from-git` | `OQ-2` 逃生口：将 `graduated`（已移交 Git 只读态）文档重新接管回平台修订/审校态（清空 `graduated_at` 并将 `git_sync_status` 置为 `pending_sync`）；请求体须含 `confirm: true` 与 `reason` | `CheckScopeWritePermission`（仓库负责人或管理员） | `400` 缺少二次确认、`403` 越权、`409` 文档当前非 `graduated` 态 |

---

## 5. 风险权衡矩阵与分波次实施规划（M21 路线图）

### 5.1 核心风险与缓解矩阵

| 风险 | 影响 | 缓解策略 |
| :--- | :--- | :--- |
| **凭据泄露永久污染 Git 历史** | 严重安全事故 | 强制要求 `approved` + Gate 4 对最终渲染后文本全量复扫，零例外阻断 |
| **静默覆写工程师手改活文档** | 破坏团队信任 | 哈希冲突四态检测 + 冲突条目默认取消勾选 + 显式确认后仍在 MR 描述列出冲突清单 |
| **文档 MR 合入触发漂移死循环** | 误报刷屏与无谓 Token 浪费 | 受管路径过滤 + `synced_doc_commit_sha` 双 SHA 快速路径 + 可选 `[skip ci]` |
| **多仓并发推送或分支冲突** | MR 更新失败 | 按 `(repo_id, ref_name)` 串行互斥并始终基于目标分支最新 `HEAD` 重建受管文件提交 |
| **CodeArts API 瞬时抖动或无写权限** | 交付阻塞 | 两段式解耦保障门户定稿不受影响；`401/403` / `CH.00401008` 明确映射并引导至 `AdminOpsPage` 配置仓库独立 Token |

### 5.2 分波次实施路线（建议承接为 `M21`）

```text
Wave 1 — 底座模型、Render 适配与漂移护栏
  ├── 新增 RepoGitDeliveryPolicy / DocGitDelivery 模型与 Document 同步冗余列（24 -> 26 表）
  ├── 扩展 gitprovider.Provider.GetMergeRequest（含 Mock/单测）
  ├── 增强 pkg/publisher/renderer.go 支持 proposed_design 拟新增纯文本标注与 AGENTS.md 省略 Frontmatter
  └── 落地 pkg/drift/code_drift.go 与 drift_service.go 受管路径过滤 + 双 SHA 快速跳过

Wave 2 — 业务仓交付服务与 7 个 REST API（TDD）
  ├── 实现 services/repo_git_delivery_service.go（策略/默认映射/Staging 计划/冲突四态/预览 Diff/聚合提 MR/状态收敛/reclaim-from-git 逃生口）
  ├── 注册 handlers/repo_git_delivery.go 全部 7 个路由与 commonAudit 审计
  └── 补齐隔离库单测与端到端测试（正常/越权 403/未定稿 422/凭据阻断 422/冲突 409/幂等复用 MR/reclaim 二次确认与审计/漂移零误报）

Wave 3 — 全系统 UI 交付与四级树统一
  ├── 新建 RepoGitDeliveryPolicyModal 与 RepoGitDeliveryDrawer（Staging/预览/Diff/冲突告警/聚合提 MR）
  ├── ArchTreeCoveragePage / RepoCoveragePage 仓库行接入交付状态按钮与策略入口
  ├── CanvasStudioPage / StudioTopBar 文案升级「定稿发布」+ Git 同步胶囊 + 单篇快捷提 MR + Toast 轻引导
  └── DriftRadarPage 联动展示修复后待更新代码仓 MR 状态与快捷抽屉入口

Wave 4 — Graduate to Git 只读锁、重新接管逃生口与收敛闭环验收
  ├── graduated 状态顶部只读横幅与编辑/发布守卫（含仓库负责人/管理员二次确认理由弹窗调用 POST /api/documents/:id/reclaim-from-git）
  ├── 后台巡检联动活跃 MR 状态收敛
  └── 全量 make test && make lint && make build-all 零警告通过
```

---

## 6. 已拍板决议清单（`OQ-1` ~ `OQ-5` — Decided）

2027-01-02 评审确认，全部 5 项产品与治理默认值已按推荐方案正式拍板定稿，作为 [`M21` 作战卡](../04-tasks/22-m21-repo-doc-git-delivery-and-mr-workflow.md) 的不可违背约束：

| 编号 | 议题 | 最终拍板结论 | 工程落点 |
| :---: | :--- | :--- | :--- |
| **`OQ-1`** | **未显式配置策略时的仓库默认托管模式** | **`managed_sync`（已采纳）**——默认就绪，仅在用户显式点击「提交 MR」时触发远程动作，零自动推送侵入 | `RepoGitDeliveryPolicy.DeliveryMode` 建表默认值 `'managed_sync'`，未建策略行时服务层缺省生效值同为 `managed_sync` |
| **`OQ-2`** | **`graduate_to_git` 移交后只读逃生口** | **保留「重新接管回平台」（已采纳）**——仅限仓库负责人或管理员，须二次确认填写原因并记录审计日志 | 新增 `POST /api/documents/:id/reclaim-from-git`（要求 `confirm: true` + `reason` + `commonAudit`）及 `CanvasStudioPage` 二次确认弹窗 |
| **`OQ-3`** | **`AGENTS.md` 入仓 Frontmatter 策略** | **默认省略 YAML Frontmatter（已采纳）**——仅保留顶部单行引用元信息，严守百行预算并避免干扰 CLI Agent 解析 | `RepoGitDeliveryPolicy.OmitAgentsFrontmatter` 默认 `true`；`pkg/publisher/renderer.go` 扩展 `OmitFrontmatter` 开关 |
| **`OQ-4`** | **Commit Message 默认附加 `[skip ci]`** | **策略默认开启，提交前允许单次取消（已采纳）** | `RepoGitDeliveryPolicy.AppendSkipCI` 默认 `true`；交付抽屉与单篇提 MR 弹窗提供可取消复选框 |
| **`OQ-5`** | **是否允许跳过「定稿发布」直提 `draft` 草稿** | **严禁（已采纳）**——必须先过 Verifier 门禁定稿发布为 `approved`，确保草稿权限隔离（`SC-12`）与凭据安全红线（`SC-04`）绝不被绕过 | `submit-mr` 强校验 `doc.Status == approved`、`rev.CanApprove == true && vReport.BlockerCount == 0` 及 Gate 4 终检，违者返回 `422` |
