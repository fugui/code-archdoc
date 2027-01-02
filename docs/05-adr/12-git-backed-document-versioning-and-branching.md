# ADR-12: 文档 Git 化托管、多分支基线与业务代码仓单向回推架构演进

- **文档编号**：`12-git-backed-document-versioning-and-branching.md`
- **日期**：2026-12-09（2026-12-20 依据北极星宗旨修订；2026-12-25 依据评审拍板定稿）
- **状态**：已采纳 (Accepted — Phase 1 / M18 SDD 已冻结并实施；详见 [`19-m18-scope-doc-repos-and-refdoc-git-sync.md`](../04-tasks/19-m18-scope-doc-repos-and-refdoc-git-sync.md))
- **关联议题**：[`00-north-star-vision.md`](../01-features/00-north-star-vision.md)；[`02-docs-as-code-repo-spec.md`](../01-features/02-docs-as-code-repo-spec.md)；[`06-v2-git-first-evolution-blueprint.md`](../02-design/06-v2-git-first-evolution-blueprint.md)；[`01-feature-matrix.md`](../01-features/01-feature-matrix.md)（`KA-02`, `KA-05`, `KA-07`, `F-11`, `F-12`, `F-17`, `F-20`, `F-34`, `F-37`, `Non-Goal 3`, `Non-Goal 4`, `Non-Goal 8`）；[`ADR-01`](./01-microfrontend-and-table-prefix-isolation.md)；[`ADR-03`](./03-evidence-anchor-and-publish-mount.md)；[`ADR-04`](./04-module-scope-discovery-and-hierarchical-docs.md)；[`ADR-07`](./07-single-repo-branch-switch.md)；[`ADR-10`](./10-arch-reference-docs-and-context-injection.md)；[`ADR-11`](./11-ref-doc-refine-studio.md)；[`ADR-17`](./17-repo-doc-git-delivery-and-mr-workflow.md)

---

## 1. 背景、现状盘点与问题拆解 (Context & Problem Statement)

### 1.1 三类文档资产现状基线

截至目前（`ADR-01` ~ `ADR-11`），`code-archdoc` 实际上管理了三类性质截然不同的文档资产，其存储载体、版本模型与权限边界如下表所示：

| 资产类型 | 当前事实源（SSOT）与持久化位置 | 当前发布/消费路径 | 当前分支与版本能力 | 代码依据 |
| :--- | :--- | :--- | :--- | :--- |
| **1. 反推设计文档 (`Document`)** | PostgreSQL 为编辑/审校态 SSOT（`archdoc_documents`、`archdoc_document_revisions`、`archdoc_section_evidences`、`archdoc_review_comments`、`archdoc_chat_proposal_items`、`archdoc_document_drifts`） | 审批定稿后通过 `PublishService` 经 `PublishSink`（当前仅 `LocalFSPublishSink`）原子写入本地 `publish_dir/`，供 `code-bench` 同机符号链接挂载或 ZIP 导出 | **不可变修订流水号**（`RevisionNo`）；受 `ADR-07` 限制为**单仓单活跃分支**（`archdoc_repo_module_policies.target_branch`），切换分支会重绑存量文档 `ref_name` | [`models/document.go`](../../models/document.go)、[`services/publish_service.go`](../../services/publish_service.go)、[`pkg/publisher/fs_sink.go`](../../pkg/publisher/fs_sink.go)、[`services/branch_service.go`](../../services/branch_service.go) |
| **2. 架构参考文档 (`ReferenceDoc`)** | 元数据、TOC 与四层架构树 M:N 绑定存于 PG（`archdoc_reference_docs`、`archdoc_reference_bindings`）；正文文件原子落盘于本地 `data/ref_docs/<doc_id>/v1..vN.md` | `/arch-tree` 原位抽屉与 `/ref-docs/:docId/studio` 维护；生成与 Chat 时按需注入 L0/L1 上下文 | **磁盘不可变版本序列**（`v1..vN.md` + `expected_version` 乐观锁 + 前滚恢复）；绑定至架构作用域，无 Git 分支维度 | [`models/reference_doc.go`](../../models/reference_doc.go)、[`services/ref_doc_service.go`](../../services/ref_doc_service.go)、[`config/config.go`](../../config/config.go) |
| **3. 文档类型模板 (`DocType`)** | 本地受控目录 `data/doc_types/<slug>/` 四文件为 SSOT（`meta.json`、`template.md`、`generation_prompt.md`、`refine_prompt.md`）；PG 仅存只读同步索引（`archdoc_doc_types`、`archdoc_doc_type_revisions`） | `DocTypeRegistry.SyncAll` 计算有序聚合哈希，Web 蓝图编辑器修改后先原子写盘再重同步 PG | **修订号 + 聚合哈希**（`DocTypeRevision`），驱动 `Spec Drift`；无多环境 GitOps 同步机制 | [`models/doctype.go`](../../models/doctype.go)、[`docs/02-design/03-doctype-drift-and-publishing.md`](../02-design/03-doctype-drift-and-publishing.md) |

### 1.2 架构会议议题的 4 个独立诉求拆解

在架构讨论中，“把文档保存到代码仓中进行版本、分支管理”实际上混杂了 **4 个相互独立的工程诉求**。如果不拆开识别，很容易把「基础设施持久化诉求」与「研发工作流随码交付诉求」绑定死，导致过度设计或破坏现有核心能力：

| 诉求编号 | 业务诉求 | 本质痛点 | 是否必须写入各个业务代码仓？ |
| :---: | :--- | :--- | :--- |
| **`R-1`** | **摆脱单机裸盘风险与跨机同步瓶颈** | `publish_dir/` 与 `data/ref_docs/` 均依赖单机本地磁盘；缺乏异地灾备、原生 Git 提交日志、跨实例同步机制，也无法直接满足 [`ADR-03` §3.4](./03-evidence-anchor-and-publish-mount.md#34-p1-跨机部署演进路径) 的跨机部署诉求 | **否**。一个受控的「统一文档 Git 仓」即可彻底解决 |
| **`R-2`** | **同仓多分支 / Release 基线并存** | 受 `ADR-07` 单仓单活跃分支限制，无法同时为 `main` 和 `release/v2.0` 维护各自独立的文档版本、证据锚点与漂移状态 | **否**。这是平台数据模型、视图与路径隔离能力（对应 [`01-feature-matrix.md`](../01-features/01-feature-matrix.md) 预留的 `F-20`） |
| **`R-3`** | **Docs-as-Code 随业务仓交付与评审** | 开发者拉取业务仓在 IDE 或使用本地 AI Coding Agent 时，希望直接看到与当前代码分支/Tag 严格对齐的架构文档与 `AGENTS.md`，并能通过 MR/PR Review 合入代码仓 | **是**。这需要单向回推至业务代码仓（对应 `F-17`） |
| **`R-4`** | **系统级发版基线冻结与跨仓审计** | 当业务发版或季度架构评审时，需要跨多个微服务代码仓与上位系统文档一起打出一个一致的基准 Tag（如 `release-2026.12`）留档追溯 | **否**。单一业务仓无法承载跨仓全景；需要「统一文档 Git 仓」通过 Tag/分支完成跨仓整体快照冻结 |
| **`R-5`** | **联邦上位架构 Git 仓接入与 Release Manifest 整机基线对齐** | 按北极星宗旨（[`00-north-star-vision.md`](../01-features/00-north-star-vision.md)），整机级 `arch-system/`、子系统级 `arch-subsys-*/`、全局 ADR 与整机发版清单天然以 Git 架构仓为 SSOT，需要作为上游权威源反向接入平台供反推注入与后续索引建图 | **否**（写业务仓无助于此）。需支持**Git 架构仓 → 平台 `ReferenceDoc` 单向拉取镜像**，并锁定各仓 Commit 至 `Release Manifest` 基线 |

### 1.3 现有代码底座预留资产与工程缺口盘点

通过核对当前代码基线，底座已具备良好演进基础，但也存在必须提前解决的结构性缺口：

1. **已预留利好资产**：
   - **发布通道已抽象**：[`services/publish_service.go`](../../services/publish_service.go) 持有 [`publisher.PublishSink`](../../pkg/publisher/fs_sink.go#L31-L35) 接口而非直接耦合文件系统操作，易于扩展多 Sink 组合分发。
   - **多分支字段已预留**：[`models/document.go`](../../models/document.go#L14-L17)（`idx_archdoc_doc_scope_unique` 含 `RepoID, Subdirectory, RefName, DocTypeSlug`）、[`models/snapshot.go`](../../models/snapshot.go#L14-L18)（`idx_archdoc_snapshot_key` 含 `RefName`）与 [`models/drift.go`](../../models/drift.go#L14-L15)（`idx_archdoc_remote_head_unique` 含 `RefName`）均已在索引层包含 `ref_name`（见 [`ADR-07` §4](./07-single-repo-branch-switch.md#4-演进兼容性面向-p1-f-20-多分支基线)）。
   - **共享仓库元数据已齐备**：`code-common/backend/models` 的 [`Repository`](../../../code-common/backend/models/repository.go#L10-L32) 已包含 `ProjectID` 与 `HTTPURL` 字段，推进 Git 平台 API 对接时无需违反 `ADR-01` 对共享表执行 DDL。

2. **现存工程缺口（演进必须补齐）**：
   - **`archdoc_repo_modules` 缺少分支维度**：[`models/module.go`](../../models/module.go#L50-L63) 中唯一索引 `idx_archdoc_repo_module` 仅为 `(repo_id, subdirectory)`，尚无 `ref_name`；多分支并存时不同分支增删目录会互相覆盖。
   - **发布相对路径无分支隔离**：[`publisher.BuildPublishRelPath`](../../pkg/publisher/fs_sink.go#L69-L92) 仅拼接 `<repo_slug>/[sub/<subdir>/]<doc_type>.md`，多分支文档同时发布时会直接互相覆盖。
   - **证据深链目标强绑定门户**：[`pkg/publisher/renderer.go`](../../pkg/publisher/renderer.go#L65-L97) 中 `BuildEvidenceDeepLinkWithScope` 固定输出站内 SPA 路由 `/archdoc/docs/<doc_id>/evidence?...`，在 `code-bench`（`D-03`）有效，但在 GitLab/Gitea 网页或本地 IDE 中点击必然 `404`。
   - **漂移引擎尚无受管目录过滤与双 SHA 区分**：[`services/drift_service.go`](../../services/drift_service.go#L210-L273) 与 [`pkg/drift/code_drift.go`](../../pkg/drift/code_drift.go#L71-L145) 未过滤文档回推提交变更；一旦将文档 MR 合入业务仓导致 `HEAD` 前进，若无忽略规则（尤其在 `repo_level` 降级路径下）将触发**自触发漂移死循环**。
   - **`gitsync` 当前纯只读**：`code-common/backend/gitsync` 仅封装了只读拉取、diff 与对象读取，依据 [`01-feature-matrix.md`](../01-features/01-feature-matrix.md#L60) `KA-02`，宿主机仅配置只读 SSH Key，尚无写凭据管理、Commit/Push 及 MR/PR 创建能力。

---

## 2. 候选架构方案全景评估 (Options Considered)

| **候选方案** | 核心设计 | 优点 | 缺陷与架构风险 | 评估结论 |
| :--- | :--- | :--- | :--- | :---: |
| **方案 1：彻底 Git 化**（以 Git 取代 PG 作为全量文档 SSOT） | 取消 PG 文档/修订/锚点表，所有文档、草稿、批注、模板直接存在 Git 仓库，平台直接读写 Git 分支与提交 | 概念极简；所有资产原生存在于 Git，零 DB 与 Git 同步不一致问题 | **击穿 `code-archdoc` 核心架构**：强依赖 `slot_id`、三态所有权、语义锚点、独立 `RefCitationsJSON` 与批注篮；直编/多槽位 Chat 高频事务用 Git 模拟极慢且易冲突；难以表达草稿隔离（`SC-12`）与子目录级权限 | ❌ **建议否决** |
| **方案 2（原草案）：强制独立统一文档 Git 仓（Central Docs Repo）** | 强制新建一个独立中央文档仓，集中复制存储全部业务仓反推文档与参考文档 | 零侵入业务仓；只需管理 1 个仓库写凭据 | 在已决定“代码仓即存档位置”的前提下，若再维护全量中央副本仓，会造成**三处副本互相打架**；多产品多权限隔离不够灵活 | ⚠️ **已收敛降级为「可选全局兜底仓」** |
| **方案 3（定稿）：多产品四级树「作用域文档仓绑定」+ 业务代码仓存档 + 精修一键提 MR** | 1. **上位节点（全局 `system` / 产品 `product` / 子系统 `subsystem` / 功能组 `group`）**：按需绑定已有 Git 仓（`archdoc_scope_doc_repos` + `doc_root_path` 子目录 + 向上自动继承），`docs_only` 纯文档仓自动排除出业务源码未关联统计；<br>2. **功能模块 (`module`)**：直接随源码落位对应业务代码仓（`docs/` 与 `AGENTS.md`）；<br>3. **工作流**：Git 为最终存档与 SSOT；平台支持单向拉取镜像（`origin=git_synced`）并保留 **`RefDoc Studio` 精修后一键提 MR 到对应文档仓** | 1. **零三处维护**：每个文档有唯一目标 Git 仓；<br>2. **兼容 4 种组织形态**：可单仓多目录起步、可子系统独立仓、可复用 Monorepo `docs/subsystem/`、业务模块零配置直落业务仓；<br>3. **对齐多产品现实**：产品级文档仓天然承载 `releases/<ver>/manifest.yaml` 与 `glossary.yaml` | 需建设双轨 CodeArts 写凭据（统一平台 Token + 仓库级独立加密授权覆盖）；Phase 2 需补齐防自触发漂移死循环护栏 | ✅ **最终采纳（Phase 1 落地作用域文档仓与 RefDoc 闭环，Phase 2 落地业务仓 MR 回推）** |
| **方案 4：平台 Studio ↔ 业务代码仓全量自由双向覆盖** | 平台发布推 MR 至业务仓，同时开发者在业务仓直接改 Markdown 后自动解析回平台覆盖槽位与修订 | 看似同时满足平台交互与 IDE 手改自由 | **合并复杂度不可控**：开发者在业务仓直接删改标题、移动章节或删除证据链接后，无法无损反推回 `slot_id`、`locked` 保护态、独立 `RefCitationsJSON` 与批注定位器，极易静默丢失人工锁定成果 | ❌ **明确否决**（严禁 Web ↔ Git 自由双向覆盖） |

> **收敛说明（对齐 [`06-v2-git-first-evolution-blueprint.md`](../02-design/06-v2-git-first-evolution-blueprint.md)）**：本 ADR 否决的是「平台 Studio ↔ Git 长期双向同步编辑」，**而非**否决「文档移交 Git 后由工程师在 IDE 自主演进」。过渡期内，未完成 Docs-as-Code 改造的存量仓继续沿用方案 2/3（受管单向输出）；终局目标为 **Git-first + `Graduate to Git` 移交机制**——存量冷启动草稿在 PG 临时审校并过 `Verifier` 后提 MR 合入业务仓 `docs/`，合入即移交 Git 成为长期 SSOT，此后平台转为只读索引态，允许工程师通过 IDE + `/sync-doc` 与代码同 PR 原子演进。

---

## 3. 提议的目标架构与核心决策草案 (`D-1` ~ `D-6`)

### 3.1 总体演进架构图

```mermaid
flowchart TB
    subgraph FederatedSrc["外部联邦架构源 (意图驱动 SSOT)"]
        FederatedArchRepo["外部联邦架构 Git 仓<br/>(arch-system / arch-subsys-* / catalog.yaml / 全局 ADR)"]
        ArchRepoSync["单向拉取镜像<br/>(Git -> ReferenceDoc + Release Manifest)"]
        FederatedArchRepo -->|"PR 评审合入 / 发版 Commit 锁定"| ArchRepoSync
    end

    subgraph PlatformSSOT["code-archdoc 平台控制面 (PG 为编排与审校态 SSOT)"]
        Docs["反推文档 (Document / Revision / Slot / Evidence / ReviewComment)"]
        RefDocs["架构参考文档 (ReferenceDoc / 4层绑定 / RefCitations)"]
        DocTypes["文档类型资产 (DocType / 蓝图定义)"]
        MultiBranch["多分支基线治理 (F-20: Repo + TrackedBranches + Code/Spec Drift)"]
        Docs --> MultiBranch
    end

    ArchRepoSync -.->|"git_synced 只读受管文档"| RefDocs
    ArchRepoSync -.->|"Release Manifest 基线元数据"| MultiBranch

    Docs -->|"审批定稿 + Verifier 硬门禁"| PublishOrch["PublishService + Outbox 补偿队列"]
    RefDocs -->|"站内自建 vN.md 原子更新"| AssetSync["资产 Git 同步器 (可选)"]
    DocTypes -->|"meta/template/prompt 变更"| AssetSync

    subgraph MultiSink["目标感知渲染与 MultiPublishSink"]
        Renderer["目标感知渲染器 (Target-Aware Renderer)"]
        FSSink["LocalFSPublishSink (同机 publish_dir / code-bench 兼容)"]
        CentralSink["CentralDocsGitSink (统一文档 Git 仓)"]
        InRepoSink["BusinessRepoMRSink (业务仓单向 Bot MR / F-17)"]
        Renderer --> FSSink
        Renderer --> CentralSink
        Renderer --> InRepoSink
    end

    PublishOrch --> Renderer
    AssetSync --> CentralSink

    CentralSink -->|"P1 跨机同步 / 统一 Tag 归档"| CodeBench["code-bench 开发者文档中心"]
    InRepoSink -->|"机器人分支 + MR/PR (禁直推主干)"| BizRepo["业务代码仓 (docs/archdoc/ 与 AGENTS.md)"]
    BizRepo -->|"新提交含受管路径过滤"| DriftGuard["DriftOrchestrator (防自触发漂移循环)"]
    DriftGuard --> MultiBranch

    CentralSink -.->|"预留: ADR-13 索引层 / ADR-14 MCP"| FutureIndex["PG 轻量图谱 + 混合检索 & MCP 跨仓雷达"]
```

### 3.2 决策 D-1：事实源分层契约与 Git-first 终局演进策略

确立 **「Git-first 终局原则」**：联邦 Git 仓库为长期唯一事实源（SSOT）；PostgreSQL 逐步收敛为 **「只读投影 / MCP 索引源 + 临时冷启动/审校工作态 + 平台运营治理态」**，避免长期双 SSOT 并行冲突（详见 [`06-v2-git-first-evolution-blueprint.md`](../02-design/06-v2-git-first-evolution-blueprint.md)）：

| 资产类型 | 编辑与审校态 SSOT | Git 托管载体 | 同步方向 | 分支/版本映射策略 |
| :--- | :--- | :--- | :--- | :--- |
| **原生 / 已移交活文档 (`svc-*/docs/`、`AGENTS.md`)** | **业务代码仓 Git**（`Graduate to Git` 移交后或 Spec-First 新建） | **业务代码仓**（与 `src/` 同分支同 PR 评审） | **Git → 平台只读索引**（IDE + `/sync-doc` 自主演进，不再回写 PG 槽位） | 严格跟随代码仓分支 / Tag 与整机 `Release Manifest` |
| **冷启动 / 过渡期反推设计文档 (`Document`)** | PostgreSQL（**临时工作态**：`archdoc_documents` / `document_revisions` / `section_evidences` / `review_comments`） | **统一文档 Git 仓**（过渡期全量兜底）<br>+ **业务代码仓**（经 `Verifier` 提 MR 合入后执行 **`Graduate to Git` 移交**） | **平台 → Git 单向发布**（草稿绝不进 Git；移交合入后 PG 会话归档，切为 Git 只读索引态） | 过渡期按 `(repo_id, subdir, ref_name, doc_type_slug)` 隔离多分支；移交后随业务仓目标分支演进 |
| **站内自建参考文档 (`ReferenceDoc`, `origin=manual`)** | PostgreSQL 元数据与绑定 + 本地版本存储（远期可迁 Git 仓后端） | **统一文档 Git 仓**（天然跨仓，承接 `system`/`subsystem`/`group` 级） | **平台 → Git 单向归档** | 版本序列对应 Git 历史；不绑定单一业务代码仓分支（遵循 `ADR-10` 上位架构属性） |
| **联邦上位架构文档 (`ReferenceDoc`, `origin=git_synced`)** | **外部联邦架构 Git 仓**（`arch-system/`、`arch-subsys-*/`，经 PR 评审维护） | **外部联邦架构 Git 仓**（权威源，避免双向写冲突） | **Git → 平台单向拉取镜像**（平台内只读） | 跟随架构仓分支或整机 `Release Manifest` 锁定 Commit，无损复用 `ADR-10` 架构树绑定与上下文注入 |
| **文档类型模板 (`DocType`)** | 本地 `doc_types/<slug>/` 目录（与统一配置仓同步后仍以目录工作副本为解析源） | **统一文档 Git 仓**（`doc_types/<slug>/`） | 支持 Web 写回提交至 Git，或 Phase 3 **GitOps 单向拉取发布** | 随统一文档仓主干或环境分支受控变更，保留 PR 评审与秒级回滚能力 |

### 3.3 决策 D-2：统一文档 Git 仓（Central Docs Repo）设计与异步 Outbox 同步

1. **为什么业务仓多分支映射到中央文档仓「主干内子目录」，而非一对一映射到中央仓的 Git 分支？**
   - `code-archdoc` 纳管几十至上百个业务仓库，各业务仓的分支命名各不相同（如仓库 A 有 `release/2.1`，仓库 B 有 `v3-lts`）。如果把所有业务分支直接映射为统一文档仓的同名 Git 分支，会导致统一文档仓分支爆炸，且 `code-bench` 无法在一个工作树内同时浏览「服务 A 的 `main` 文档 + 服务 B 的 `release/2.1` 文档」。
   - 因此确立如下正交映射原则：
     - **业务仓的分支维度 → 映射为统一文档仓主干内的规范化目录路径**：默认主视图分支落位于 `<repo_slug>/...`，非默认受跟踪分支落位于 `<repo_slug>/branches/<sanitized_ref>/...`（避免与同级 `sub/` 命名空间冲突）。
     - **统一文档仓自身的 Branch / Tag → 承载「平台级/系统级发布基线」**：例如平台在系统发版节点为统一文档仓创建 `tag/release-2026.12` 或 `release/2026.12` 分支，即可一次性把所有仓库（各自当前跟踪分支）、跨仓 `ReferenceDoc` 与当时的 `DocType` 规格冻结在同一份 Git 快照中（满足 **`R-4`**）。

2. **统一文档 Git 仓物理目录布局草案**：
   ```text
   <central-docs-repo>/
   ├── README.md                                   # 全局总览索引
   ├── published/                                  # 全部已审批定稿的反推设计文档（供 code-bench 挂载/拉取）
   │   └── <repo_slug>/
   │       ├── README.md                           # 仓库级索引（含跟踪分支导航）
   │       ├── <doc_type>.md                       # 默认跟踪分支（如 main）整仓文档
   │       ├── sub/<subdir>/<doc_type>.md          # 默认跟踪分支模块文档
   │       └── branches/
   │           └── <sanitized_ref>/                # 其他受跟踪分支（如 release-v2.0）独立隔离目录
   │               ├── README.md
   │               └── ...
   ├── ref_docs/                                   # 架构参考文档（按作用域归档，仅含 active 状态；含 ADR-10 脱敏后文本）
   │   ├── system/<doc_slug>-<id>.md
   │   ├── subsystem/<element_id>/<doc_slug>-<id>.md
   │   ├── group/<element_id>/<doc_slug>-<id>.md
   │   └── repo/<repo_slug>/<doc_slug>-<id>.md
   └── doc_types/                                  # DocType 四文件声明式资产（GitOps 审计与多环境同步）
       └── <slug>/
           ├── meta.json
           ├── template.md
           ├── generation_prompt.md
           └── refine_prompt.md
   ```

3. **提交元数据与 Outbox 异步可靠性**：
   - 每次发布/撤回生成规范化 Commit Message（例如 `docs(order-service): publish system-architecture rev#5 [ref=release/v2.0 commit=a1b2c3d4]`，Trailer 附 `Archdoc-Doc-ID`、`Archdoc-Revision`、`Published-By`）。
   - **禁止让远端 Git 推送超时拖垮发布接口**：引入持久化同步队列（如 `archdoc_publish_outbox`）——DB 事务标记发布成功并写本地/Outbox 后立即返回成功，后台单写者/按仓串行 Worker 执行 `fetch --rebase` + `commit` + `push`（失败指数退避重试，并在管理面板暴露同步状态与手动重推入口）。

### 3.4 决策 D-3：平台多分支基线演进模型（`ADR-07` → `F-20`）

将 [`ADR-07`](./07-single-repo-branch-switch.md) 的「单仓单活跃分支」平滑升级为受控的「主视图分支 + 受管多分支并存」：

1. **数据模型最小增量演进**：
   - 保留 `archdoc_repo_module_policies.target_branch`，其语义从「唯一跟踪分支」演进为「**仓库默认主视图分支**」（兼容所有存量单分支调用方）。
   - 新增受管分支登记表（暂定名 `archdoc_repo_tracked_branches`）：记录 `(repo_id, ref_name, is_primary, auto_poll, sync_to_biz_repo, max_docs_override)`，**建议单仓同时跟踪上限默认为 3~5 条分支**（防巡检与 LLM Token 成本失控）。
   - **`archdoc_repo_modules` 补齐 `ref_name`**：将唯一索引从 `(repo_id, subdirectory)` 扩展为 `(repo_id, ref_name, subdirectory)`（存量记录回填对应当前有效 `ref_name`），避免分支 A 与分支 B 增删模块目录时相互覆盖。
   - **已有天然多分支表零改结构**：`archdoc_documents`、`archdoc_repo_snapshots`、`archdoc_gen_tasks`、`archdoc_repo_remote_heads` 的唯一索引已包含 `ref_name`，直接放开 `SubmitGenerateTask` / `RebindRepoBranch` 的单分支护栏即可支持按分支隔离生成、审校与漂移计算。

2. **跨分支派生与合并边界**：
   - **允许初始化克隆，不做自动跨分支文本合并**：当仓库新纳管 `release/v2.0` 分支时，支持从默认分支（如 `main`）一键初始化克隆文档骨架，继承 `locked` 章节内容与 `persist_for_regen=true` 审校指导后，在目标分支代码快照下增量重生成 `auto`/`hybrid` 章节；此后两条分支的文档修订与批注**独立演进**，避免引入复杂的跨分支三方 Markdown 语义合并。

3. **发布路径与巡检对齐**：
   - `BuildPublishRelPath` 扩展可选分支参数：主视图分支保持 `<repo_slug>/...`（保证现有链接零回归），非主视图分支落位 `<repo_slug>/branches/<sanitized_ref>/...`。
   - `RemoteHeadPoller` 从「每仓 1 条记录」扩展为「每 `(repo_id, ref_name)` 1 条记录」，共享有界并发信号量。

### 3.5 决策 D-4：业务代码仓单向 MR/PR 回推机制（`F-17`）与目标感知渲染

针对有强烈随码消费诉求（`R-3`）的仓库，提供**按仓显式开启**的业务仓回推模式：

1. **受管路径契约与 `Graduate to Git` 边界区分**：
   - **过渡期受管生成区**（默认 `docs/archdoc/`，可通过仓库策略配置，且强制校验禁止写入源码目录或 `.git/`）：内部结构与发布树一致（整仓 `<doc_type>.md`、模块 `sub/<subdir>/<doc_type>.md`）；写入文件顶部 YAML Frontmatter 额外写入 `managed_by: "code-archdoc"` 与提示注释 `<!-- DO NOT EDIT MANUALLY: managed by code-archdoc; edits should be made in Canvas Studio -->`，明确其为**过渡期单向生成产物**。
   - **`Graduate to Git` 活文档移交区**（对齐 [`02-docs-as-code-repo-spec.md`](../01-features/02-docs-as-code-repo-spec.md) 的 `svc-*/docs/` 与仓根 `AGENTS.md`）：当存量冷启动文档通过 `Verifier` 硬门禁并人工审校定稿后，支持以 **「移交 PR（Graduate to Git）」** 方式落位至业务仓标准路径（如 `AGENTS.md`、`docs/architecture.md`、`docs/contracts.md`、`docs/runbook.md`）并写入 YAML Frontmatter 1.0；**此类文件不写入 `DO NOT EDIT MANUALLY` 锁定注释**，一旦合入即移交 Git 成为 SSOT，后续由工程师在 IDE 通过 `/sync-doc` 与代码同 PR 演进，由 CI Indexer 回写 PG 只读索引，平台不再强行覆盖。
   - 对 `agents-context` 类型默认投影至仓库根目录 `AGENTS.md`（或 Monorepo 子目录 `<subdir>/AGENTS.md`），直接服务本地 AI Coding Agent。

2. **目标感知渲染（Target-Aware Rendering）**：
   改造 [`pkg/publisher/renderer.go`](../../pkg/publisher/renderer.go) 引入 `RenderTarget`（`code_bench` | `central_git` | `business_repo`）：

   | 渲染维度 | `code_bench`（现状） | `central_git`（统一文档仓） | `business_repo`（业务代码仓 MR） |
   | :--- | :--- | :--- | :--- |
   | **源码证据链接** | 站内 SPA 路由：`/archdoc/docs/<doc_id>/evidence?commit=...` | 完整门户 URL（若配置 `ExternalURL`）或附加门户深链脚注 | **仓内相对源码路径**（如 `[order_service.cpp:142-188](../../src/order/order_service.cpp#L142-L188)`），确保 GitLab/Gitea/IDE 原生点击直跳源码行 |
   | **跨文档相对链接** | 同仓相对路径（未发布降级纯文本） | 同上（支持跨分支索引） | 按业务仓 `docs/archdoc/` 内相对深度计算（跳过未回推目标） |
   | **YAML Frontmatter** | 完整 15+ 平台元数据键 | 完整平台元数据键 | 精简核心键（`title`, `doc_type`, `commit_sha`, `published_at`, `managed_by`），避免冗余 `doc_id` 干扰 |

3. **机器人分支幂等复用（Anti-Spam MR）**：
   - 推送分支固定为 `archdoc/sync/<sanitized_target_branch>`（例如 `archdoc/sync/main`）。
   - 若该分支已存在 `Open` 状态的未合并 MR，平台仅基于最新目标分支重新生成变更提交并更新该分支与 MR 描述，**不重复创建大量碎片化 MR**；若用户连续发布同仓多篇文档，可配置短窗口防抖（如 30~60 秒聚合为单次 MR 提交）。

### 3.6 决策 D-5：自触发代码漂移死循环（Self-Drift Loop）防护机制

若业务仓合入文档 MR，业务仓 `HEAD` 会产生一个新 `commit_sha`（记为 `C_doc`），此时已发布文档记录的 `PublishedCommitSHA` 仍是代码快照 `C_code`（`C_doc != C_code`）。若不做隔离，`F-25` 巡检会立即判定 `Code Drift`（若恰逢本地沙箱已被 LRU 回收且远端不支持 partial clone，[`services/drift_service.go`](../../services/drift_service.go#L210-L215) 还会降级标记 `repo_level` 漂移），诱导用户再次刷新并提新 MR，形成死循环。

为此确立**三层防循环护栏**：
1. **受管路径变更白名单过滤（核心）**：在 [`pkg/drift/code_drift.go`](../../pkg/drift/code_drift.go) 与 [`services/drift_service.go`](../../services/drift_service.go) 中，当 `DiffNameStatus(C_code, C_doc)` 返回的 `ChangedFiles` **全部落入该仓配置的受管文档路径**（如 `docs/archdoc/**` 与 `AGENTS.md`）时，直接判定 `HasDrift = false`（`ParsedFiles = 0`），不标记代码漂移；且若同时存在业务代码变更，仅忽略受管文档文件。
2. **双 SHA 语义分离（可选增强）**：在 `archdoc_documents` 保留 `published_commit_sha`（文档所描述的**源码基线提交**），另行记录 `last_mr_commit_sha` / `synced_doc_commit_sha`（文档 MR 合入后的提交），巡检命中 `remote_head_sha == synced_doc_commit_sha` 时可走 O(1) 快速路径直接跳过 `DiffNameStatus`。
3. **Commit 约定与业务仓 CI 配合**：平台发起的文档同步提交统一带标准 Commit 标识（如 `[archdoc-sync]` / `skip ci` 可配置开关），建议业务仓在 `.gitlab-ci.yml` 等流水线配置 `changes` 路径排除 `docs/archdoc/**`，避免文档更新触发昂贵的 C++/Java 全量编译测试。

### 3.7 决策 D-6：安全、凭据隔离、权限边界与 `Non-Goal 8` 守护

1. **写凭据与读凭据物理隔离**：严禁复用 `KA-02` 的宿主机只读 SSH Key 进行提权；业务仓/文档仓写入必须通过独立的加密凭据配置（最小权限 Bot PAT / 专用 Deploy Key），接口响应、日志与 `commonAudit` 审计快照强制脱敏，绝不落盘明文。
2. **严禁直推/强推受保护主干**：`BusinessRepoMRSink` 强制只写 `archdoc/sync/*` 前缀的机器人分支，显式禁止向默认分支或保护分支直接 `push` 或 `force-push`（机器人自身分支如需重整基线也受前缀白名单严格限制）。
3. **跨模块与既有门禁红线**：
   - `PublishDocument` 在任何 `PublishSink` 执行前必须先通过 `Verifier` 硬门禁（`CanApprove == true && BlockerCount == 0`），确保含明文凭据草稿永远无法进入 Git 仓（满足 `SC-04`）。
   - 遵循 `Non-Goal 8` 与 `ADR-01`：`code-common/backend/gitsync` 仅扩展通用 Git 读写原语（如 `CommitAndPush`、写鉴权环境注入），绝不引入 `archdoc` 业务概念；GitLab/Gitea MR API 适配封装在 `code-archdoc` 自有领域包（如 `pkg/gitprovider/`）内，遵循 `pkg/` 零 DB/Gin 依赖原则。
   - **权限对齐**：平台内子目录负责人（`ArchitectureElement.Owner`）审批发布后，由统一平台 Bot 发起 MR；最终是否合入业务仓主干，仍由业务仓自身的 Git Maintainer / CODEOWNERS 审批把关，实现平台治权与代码仓治权的清晰解耦。

### 3.8 决策 D-7：联邦上位架构 Git 仓反向接入与 Release Manifest 基线绑定

为完整承接 [`00-north-star-vision.md`](../01-features/00-north-star-vision.md) 的联邦式三层源头拓扑（`arch-system/` → `arch-subsys-<name>/` → `svc-<name>/docs/`），本 ADR 将外部架构仓接入纳入统一源头层契约，并明确只读同步语义以防双向写冲突：

1. **上位架构仓元数据契约（Frontmatter 1.0 对齐）**：
   - 顶层 `arch-system/` 维护全局 `catalog.yaml` 总索引、术语表与全局 ADR；子系统 `arch-subsys-<name>/` 维护跨服务时序图、状态机与实时性约束；
   - 核心 Markdown 文档头部声明标准 YAML Frontmatter（`id`、`layer`、`subsystem`、`owner`、`depends_on` 及可选 `sil_level`），通过全局逻辑 `id` 替代易断裂的跨仓相对路径，作为后续 `ADR-13` 自动化建图燃料。
2. **只读镜像入库语义（`origin = git_synced`）**：
   - 由只读拉取同步器（复用 `code-common/backend/gitsync`）按配置周期或事件将指定架构仓目录的纯 UTF-8 Markdown 镜像同步为受管 `ReferenceDoc`（标记来源 `git_synced`）；
   - **`git_synced` 参考文档在平台内强制只读**：拦截站内正文直编与 RefDoc Studio 改写，引导修改回归对应架构 Git 仓走 PR 评审；同时无损复用 `ADR-10` 的四级架构树绑定、`SecretRedactor` 脱敏门禁及双引擎上下文注入能力；
   - 与站内自建参考文档（`origin = manual`）清晰解耦，彻底杜绝平台与 Git 双向覆盖冲突。
3. **Release Manifest 整机基线绑定**：
   - 引入轻量发版清单（`Release Manifest`）契约，将同一整机发版版本（如 `V2.1`）对应的 `arch-system` Commit、`arch-subsys-*` Commit 与各受管业务仓 Commit/Tag 进行强绑定；
   - 平台多分支基线（`F-20`）与后续索引层（`ADR-13`）及 MCP 跨仓雷达（`ADR-14`）均可按 `release_baseline` 精确限定查询快照，确保现场固件/软件版本与 AI 检索到的架构文档严格一致，杜绝跨版本串版。

---

## 4. 风险、权衡与缓解策略矩阵 (Risks & Mitigations)

| 风险编号 | 风险描述 | 影响面 | 缓解与兜底策略 |
| :---: | :--- | :---: | :--- |
| **`RK-01`** | **远端 Git 服务或统一文档仓短暂不可用，导致发布卡死或本地与远端状态不一致** | 发布体验 / 数据一致性 | 引入 `Outbox` 异步队列：PG 与本地 `publish_dir` 原子落盘成功即完成发布，Git 推送后台重试（指数退避）；在管理界面展示同步状态与「一键重推校准」对账工具 |
| **`RK-02`** | **高敏误传与 `ADR-10` `purge` 合规冲突**：`ReferenceDoc` 误上传含敏感信息文件后，虽然管理员执行物理 `purge` 清除了 PG 与磁盘 `v1..vN.md`，但若已同步至 Git 历史则无法仅靠新 Commit 彻底抹除 | 信息安全合规 | **默认仅将脱敏校验通过的 `active` 文档同步至统一文档仓**；对于触发 `redact_and_save` 或最高密级文档可提供「禁止同步至外部 Git（仅限站内存储）」标记；若确需从 Git 历史抹除，运维侧走受控 `git filter-repo` 流程 |
| **`RK-03`** | **开发者直接在业务仓 IDE 手改 `docs/archdoc/` 下的生成文档，下次平台发布提 MR 时发生覆盖或冲突** | 团队协作冲突 | 1. 受管目录文件头部写入醒目只读提示注释；<br>2. MR 提交前检测目标文件自上次 `last_mr_commit_sha` 后是否被人工修改：如被外部修改，在 MR 描述中发出显式冲突告警并等待人工审阅合入，绝不悄悄强行覆盖本地未同步改动 |
| **`RK-04`** | **多分支基线（`F-20`）全面放开后，仓库巡检频次、沙箱磁盘与 LLM Token 消耗成倍增长** | 系统成本 / 资源配额 | 1. 默认限制单仓受跟踪分支上限（如 3~5 条）；<br>2. 同仓多分支共享同一个本地 bare/worktree Git 对象库（`git worktree` 或多 refspec fetch），避免克隆 N 份重复代码；<br>3. 结合 `scheduler.max_tokens_per_batch` 与分分支巡检开关控制批量成本 |
| **`RK-05`** | **业务仓频繁合入导致 `archdoc/sync/*` 分支出现 Merge Conflict，MR 无法自动更新** | MR 自动化可用性 | 每次更新机器人分支时直接基于**最新目标分支 `HEAD`** 重建受管目录文件提交，由于受管目录与业务代码目录隔离，只要无人修改受管目录即可天然无冲突（`clean merge`） |
| **`RK-06`** | **文档仓中的平台深链或跨仓相对链接在 `code-bench`、文档仓 Web、业务仓 IDE 三种环境表现不一致** | 阅读体验 | 统一收敛于 D-4 目标感知渲染器，并在发布测试套件中针对三种 `RenderTarget` 分别做链接格式与零死链断言 |

---

## 5. 四阶段演进路线图与 2026-12-25 最终决议 (Decided)

### 5.1 2026-12-25 架构评审拍板决议

| 决议编号 | 决议项 | 最终拍板结论 |
| :---: | :--- | :--- |
| **`DEC-1`** | **多产品四级树上位文档仓模型** | 正式对齐 `system` → `product` → `subsystem` → `group` → `module` 四级架构树。新增 `archdoc_scope_doc_repos` 按需绑定已有 Git 仓 + `doc_root_path` 子目录 + 向上自动继承（`products/<id>` / `subsystems/<id>` / `groups/<id>`）；**废弃强制独立全量中央副本仓**（仅可选作为全局兜底仓）；`repo_role='docs_only'` 纯文档仓自动排除出「未关联业务代码仓」统计。 |
| **`DEC-2`** | **`ReferenceDoc` 站内精修边界** | Git 为最终存档与 SSOT；在支持从文档仓单向拉取镜像（`origin=git_synced`）的同时，**保留「站内 `RefDoc Studio` 精修后一键提 MR 到对应文档仓（`POST /api/ref-docs/:id/submit-mr`）」闭环**；严禁 Web ↔ Git 自由双向覆盖。 |
| **`DEC-3`** | **双轨 Git 写凭据体系（对齐 `code-pipeline`）** | 平台级统一 `CodeArts` Token（`config.yaml` / `CODEARTS_TOKEN`）作为默认兜底；同时新增 `archdoc_repo_git_auths` 允许按仓库配置独立 AES-256-GCM 加密 Token（及可选 `base_url_override` / `project_id_override`）覆盖，优先使用仓库级授权。 |
| **`DEC-4`** | **落地先后顺序** | 优先落地 **Phase 1（M18）：作用域文档仓绑定 + 双轨凭据 + 参考文档 Git 拉取同步 & `RefDoc Studio` 一键提 MR 闭环**。 |

### 5.2 四阶段演进路线图

```text
Phase 1 / M18 (已冻结并实施 — 本次交付)
  ├── 新增 archdoc_scope_doc_repos（四级树按需绑定 + doc_root_path + 向上自动继承 + docs_only 排除）
  ├── 新增 archdoc_repo_git_auths（双轨 CodeArts 写凭据：AES-256-GCM 仓库覆盖 > 平台统一 Token）
  ├── 扩展 ReferenceDoc Git 溯源字段（origin=git_synced/manual、source_*、last_mr_*）
  ├── 落地 Git 文档仓单向拉取同步（含凭据硬门禁跳过与可选 ADR-13 自动增量索引）
  └── 落地 RefDoc Studio 精修后一键提 MR（POST /api/ref-docs/:id/submit-mr，幂等机器人分支防刷屏）

Phase 2 (已拍板定稿 — 由 ADR-17 承接并拆解为 M21 作战卡)
  ├── 详见：docs/05-adr/17-repo-doc-git-delivery-and-mr-workflow.md
  ├── 作战卡：docs/04-tasks/22-m21-repo-doc-git-delivery-and-mr-workflow.md
  ├── 两段式发布解耦（定稿发布门户 != 提 MR 入代码仓）+ 正交双状态机 + 三种托管模式
  ├── 仓库级聚合交付抽屉（Staging 勾选 / Pre-flight 预览 Diff / 外部手改冲突告警 / 幂等 MR）
  ├── Canvas Studio 轻量状态胶囊、四级架构树统一徽章与漂移雷达修复回流闭环
  ├── 接入 pkg/publisher/renderer.go（business_repo 相对源码路径 + Graduate to Git + proposed_design）
  └── 落地 pkg/drift/ 三层自触发漂移防护（受管目录提交过滤 + 双 SHA 分离 + MR 状态收敛）

Phase 3 (后续规划 — 放开单仓多分支基线 F-20)
  ├── 新增 archdoc_repo_tracked_branches（默认单仓上限 3~5 条分支）
  ├── archdoc_repo_modules 补齐 ref_name 并升级联合唯一索引
  └── 发布路径与 RemoteHeadPoller 按 (repo_id, ref_name) 隔离

Phase 4 (后续规划 — 产品级 Release Manifest 整机基线贯通)
  ├── archdoc_release_manifests 扩展 product_id（支持多产品独立版本）
  ├── 拉取产品文档仓自动解析 releases/<ver>/manifest.yaml 与 glossary.yaml
  └── 全景页新增「版本/基线」筛选器，实现产品 + 基线快照一键对齐
```

> **与后续北极星 ADR 的衔接规划**：本 ADR 完成后即打通北极星三层架构的**源头层底座**；后续按 SDD 流程依次推进：
> - **`ADR-13`（规划中 — 索引层）**：基于现有共享 PostgreSQL 构建自动化 CI 抽取 CLI、`pgvector` + BM25（RRF）混合检索以及 `nodes/edges` + `Recursive CTE` 轻量多跳图谱（强绑定 `Release Manifest` 基线）；
> - **`ADR-14`（规划中 — 消费层）**：建设只读 MCP Server（暴露 `search_architecture`、`trace_impact`、`read_doc`），落地标准 `/sync-doc` 反哺指令与三步走 CI MR 架构一致性门禁。

---

## 6. 待架构师评审拍板的开放议题清单 (Open Questions for Review)

请参与后续评审的架构师重点对以下 **6 个核心决策点** 给出明确结论，作为进入阶段一~三 SDD 规范修订与任务拆解的输入：

| 议题编号 | 评审议题 | 可选方案与建议默认项 | 决策影响 |
| :---: | :--- | :--- | :--- |
| **`Q1`** | **Phase 1 与 Phase 2 的优先级排序**：团队当前更迫切需要哪一项？ | - 选项 A：先落 Phase 1（统一文档 Git 仓 + 多分支基线），再做 Phase 2（业务仓 MR）**(推荐)**<br>- 选项 B：优先针对重点业务仓直落业务仓 MR（跳过统一文档仓） | 决定首个迭代的工程重心与凭据改造范围 |
| **`Q2`** | **SSOT 与业务仓文档修改权共识**：如何消除「Canvas Studio 单向发布」与北极星「IDE `/sync-doc` 同 PR 提交」之间的张力？ | - 选项 A：坚持全量单向发布至 `docs/archdoc/`，IDE 不直接修改受管目录<br>- 选项 B：允许业务仓修改后人工回填，平台 MR 前做冲突告警<br>- 选项 C：**Git-first + `Graduate to Git` 终局路线**——过渡期仅在显式声明的 `docs/archdoc/` 受管区单向输出；存量冷启动文档审校通过后以移交 PR 落位 `docs/` 与 `AGENTS.md`，合入即移交 Git 为 SSOT（允许 IDE + `/sync-doc` 同 PR 演进，平台转只读索引态）**(推荐)** | 彻底消除与北极星 `/sync-doc` 同 PR 闭环的冲突，同时避免维护三套并行版本与双向同步合并复杂度 |
| **`Q3`** | **统一文档 Git 仓中多分支与系统发版的映射方式**： | - 选项 A：业务仓多分支映射为中央仓主干子目录（`branches/<ref>/`），中央仓自身 Branch/Tag 用于全系统发版冻结 **(推荐)**<br>- 选项 B：业务仓分支一比一映射到中央仓 Git 分支 | 决定 `code-bench` 挂载展示方式与跨仓发版快照能力 |
| **`Q4`** | **内网 Git 平台类型、Bot 账号与业务仓 CI 配合度**： | 需确认：<br>1. 内网 Git 平台具体类型与版本（GitLab / Gitea / 其他）及 API 规范；<br>2. 是否允许分配统一 Bot 账号对业务仓建分支提 MR；<br>3. 业务仓 CI 能否普遍配置 `docs/archdoc/**` 路径忽略以免浪费编译资源 | 直接影响 `F-17`（`pkg/gitprovider/`）选型与落地可行性 |
| **`Q5`** | **平台多分支基线（`F-20`）的默认配额与初始化策略**： | - 默认单仓最大同时跟踪分支数（建议 **3~5 条**）；<br>- 新增跟踪分支时是否默认允许从主分支克隆初始草稿与 `locked` 章节 | 影响巡检并发调度、沙箱磁盘配额与 LLM 预算 |
| **`Q6`** | **`ReferenceDoc` 与 `DocType` 的 Git 化范围及 `purge` 合规边界**： | - 是否同意 `ReferenceDoc` 同步至统一文档仓时默认仅同步已脱敏的 `active` 文档，且支持高敏文档配置「仅站内存储不上 Git」以匹配 `ADR-10` 物理 `purge` 语义？ | 影响信息安全合规与存储同步机制 |
| **`Q7`** | **联邦上位架构 Git 仓命名、Frontmatter 1.0 与 Release Manifest 规范归属**： | - 需确认 `arch-system/` / `arch-subsys-<name>/` 仓库拓扑命名、`catalog.yaml`、YAML Frontmatter 字段集（`id`/`layer`/`subsystem`/`owner`/`depends_on`/`sil_level`）及整机 `Release Manifest` 格式由哪方（架构委员会 / 平台效率团队）率先牵头定稿 | 直接决定 `D-7` 反向同步解析器以及后续 `ADR-13` 自动建图抽取契约 |
