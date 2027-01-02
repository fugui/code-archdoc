# 代码设计文档反推 (`code-archdoc`) 工程实施路线图与 TDD 任务拆解总纲 (Roadmap)

- **文档编号**：`01-roadmap.md`
- **文档版本**：v2.0.0 (采纳 ADR-15：新增 M19 Agent-First 一次性重构与 Code IR 精简作战卡)
- **编制日期**：2026-12-29
- **归属阶段**：阶段三：契约冻结与 TDD 里程碑任务分解 (`04-tasks`)
- **上游基线**：[`docs/01-features/01-feature-matrix.md`](../01-features/01-feature-matrix.md) (v0.12.0)、[`docs/02-design/02-extraction-and-generation-engine.md`](../02-design/02-extraction-and-generation-engine.md) (v2.0.0)、[`03-doctype-drift-and-publishing.md`](../02-design/03-doctype-drift-and-publishing.md) (v2.0.0)、[`05-database-schema.md`](../02-design/05-database-schema.md) (v2.0.0)、[`docs/03-api/01-http-api-contract.md`](../03-api/01-http-api-contract.md) (v2.0.0)、[`docs/03-api/02-data-model-and-dto-contract.md`](../03-api/02-data-model-and-dto-contract.md) (v2.0.0)、[`ADR-04`](../05-adr/04-module-scope-discovery-and-hierarchical-docs.md) ~ [`ADR-15`](../05-adr/15-agent-first-generation-and-ir-simplification.md)

---

## 1. 工程递进策略与波次依赖拓扑 (Milestone DAG)

严格遵循阶段一冻结的「**`W1` 最小可用纵向闭环 100% 验收通过后，方可启动 `W2` 补齐**」策略，将 P0 全部工程任务拆解为 **7 个正交递进的 Milestone（`M1`~`M7`）**。每个 Milestone 严格遵守 **TDD（先写测试 Red -> 编写实现 Green -> 重构门禁 Refactor）** 研发纪律。

```mermaid
flowchart TB
    subgraph W1["波次 W1：最小可用纵向闭环 (单仓 -> C/C++/Proto IR -> 生成/校验 -> 手工直编/锁定 -> 发布与 code-bench 挂载)"]
        direction LR
        M1["M1: 跨模块 gitsync 底座、<br/>16 张领域模型、安全沙箱与 RBAC API"]
        M2["M2: Golden Sample、L1 C/C++/Proto IR、<br/>DocType 种子、L2 生成与 Verifier"]
        M3["M3: 手工直编、锁定/孤立保护、<br/>原子发布导出与 code-bench D-01~D-03"]
        M4["M4: W1 微前端工作台<br/>(覆盖视图 / Studio W1 / LLM 配置)"]
        W1Gate{"W1 Exit Gate<br/>纵向闭环全绿验收"}
        M1 ==> M2
        M2 ==> M3
        M1 -.->|"API 契约冻结可提前并行"| M4
        M3 ==> M4
        M4 ==> W1Gate
    end

    subgraph W2["波次 W2：P0 全量能力补齐与生产交付 (仅在 W1 Exit Gate 通过后启动)"]
        direction LR
        M5["M5: Java/Python 解析、<br/>DocType Web CRUD 与 SSE Chat 精修"]
        M6["M6: F-25 远端巡检、F-12 双维漂移雷达、<br/>F-26 质量看板与 F-27 资源治理"]
        M7["M7: CodeBench 门户联调、<br/>SC-01~SC-13 全量回归与单二进制交付"]
        M5 ==> M7
        M6 ==> M7
    end

    W1Gate ==> M5
    W1Gate ==> M6
```

> **并行加速说明**：
> - `W1` 内部：`M1` 冻结后端模型与核心 API 后，`M4` 前端骨架、TypeScript 类型与 `RepoCoveragePage`/`AdminLLMConfigPage` 可与 `M2`/`M3` 并行开发（依赖冻结的 `03-api` 契约与 Mock）；
> - `W2` 内部：`W1 Exit Gate` 通过后，`M5`（Java/Python + DocType Web + Chat 精修）与 `M6`（巡检 + 双维漂移 + 质量看板 + 资源调度）文件边界高度正交，可双线并行推进，最后在 `M7` 汇合联调交付。

---

## 2. Milestone 全景任务矩阵

| 里程碑 | 波次 | 作战卡文档 | 覆盖特性 / 协同项 | 核心验收场景 (`SC`) | 核心交付边界 | 状态 |
| :---: | :-: | :--- | :--- | :--- | :--- | :-: |
| **M1** | **W1** | [`02-m1-domain-model-and-api.md`](./02-m1-domain-model-and-api.md) | `D-04`, `F-01`, `F-02`(沙箱), `F-13`, `F-14`, `NFR-1` | `SC-01`, `SC-06`(部分), `SC-12` | `code-common/backend/gitsync` + `code-shield` 切换；`lint-arch`；16 张 `archdoc_*` 表与仓储；`pkg/security`、`pkg/sandbox`；仓库覆盖/RBAC/LLM 配置 API | ✅ 已完成 |
| **M2** | **W1** | [`03-m2-codeir-doctype-and-generation.md`](./03-m2-codeir-doctype-and-generation.md) | `F-26`(W1), `F-04`(W1), `F-03`(W1), `F-05`, `F-07` | `SC-02`, `SC-04`, `SC-09`, `SC-13` | `testdata/golden/` 夹具与 5 类标准样例；`pkg/codeir`(+CGO `treesitter` C/C++ & `.proto`)；`pkg/doctype` 内置 5 类与只读 API；`pkg/llm` 预算熔断防注入；`pkg/verifier` 四重门禁；生成任务编排 API | ✅ 已完成 |
| **M3** | **W1** | [`04-m3-revision-publish-and-bench-sync.md`](./04-m3-revision-publish-and-bench-sync.md) | `F-08`(后端), `F-09`(W1), `F-10`, `F-11`, `D-01`~`D-03` | `SC-06`, `SC-07`(W1), `SC-10` | `services.RevisionService` 手工直编/回滚/锁定/孤立保护；只读源码抽屉 API；`pkg/publisher` 原子落盘/撤回/ZIP；`code-bench` Frontmatter 隐藏与模块前缀深链路由 | ✅ 已完成 |
| **M4** | **W1** | [`05-m4-w1-frontend-workbench.md`](./05-m4-w1-frontend-workbench.md) | `F-01`, `F-08`(W1), `F-09`(W1), `F-10`, `F-11`, `F-14`, `NFR-7` | W1 端到端纵向闭环 | `./menu` & `./App` 联邦路由（含深链入口）；`RepoCoveragePage`、`CanvasStudioPage`(W1)、`AdminLLMConfigPage`；双模主题与 **W1 Exit Gate** | ✅ 已完成 |
| **M5** | **W2** | [`06-m5-w2-java-python-doctype-and-chat.md`](./06-m5-w2-java-python-doctype-and-chat.md) | `F-04`(W2), `F-03`(W2), `F-09`(W2) | `SC-05`, `SC-08` | `tree-sitter-java`/`python` 提取器；`DocType` 原子写盘 Web CRUD API + `AdminDocTypesPage`；SSE Chat 精修后端 + `ChatRefineTab` 前端 | ✅ 已完成 |
| **M6** | **W2** | [`07-m6-w2-drift-metrics-and-governance.md`](./07-m6-w2-drift-metrics-and-governance.md) | `F-25`, `F-12`, `F-26`(W2), `F-27` | `SC-07`(W2), `SC-08`(漂移), `SC-11` | `RemoteHeadPoller` 轻量巡检与退避；`pkg/drift` 双维定位与增量刷新；`QualityMetricsService`；`ResourceReaper` LRU 与双优先级队列；`DriftRadarPage` & `QualityMetricsPage` | ✅ 已完成 |
| **M7** | **交付** | [`08-m7-portal-integration-and-delivery.md`](./08-m7-portal-integration-and-delivery.md) | `D-01`~`D-04`, 全量 P0 收口 | `SC-01`~`SC-13` (除 P1 `SC-03`) | `code-bench` 网关与符号链接挂载联调；全量隔离回归测试与 `make eval-baseline`；运维部署手册更新与单二进制交付 | ✅ 已完成 |
| **M8** | **ADR-04** | [`09-m8-module-discovery-batch-and-worktree-lock.md`](./09-m8-module-discovery-batch-and-worktree-lock.md) | `F-28`, `F-29` | `SC-14`, `SC-15`, `SC-16`(锁) | 18 张表与 2 列演进；一层模块发现、孤儿可见与原子迁移；可降级工作区读写锁（P-5）；`generate-batch` 批次编排与预算熔断 | ✅ 已完成 |
| **M9** | **ADR-04** | [`10-m9-base-slice-module-context-and-repo-anchors.md`](./10-m9-base-slice-module-context-and-repo-anchors.md) | `F-30` | `SC-16`(切片), `SC-17` | Code IR Schema `1.1` 整仓抽取与纯函数 `SliceByModule`；超大仓降级；`module_context` 分片、`scope=repo` 锚点、白名单校验与外部契约漂移 | ✅ 已完成 |
| **M10** | **ADR-04** | [`11-m10-hierarchical-rollup-drift-and-navigation.md`](./11-m10-hierarchical-rollup-drift-and-navigation.md) | `F-31` | `SC-18` | 仓库级共享术语表；`module_digests` 声明式汇总与 `module_doc` 锚点；双源合并漂移联动；模块导航与动态 `parent_doc`；前端闭环 | ✅ 已完成 |
| **M11** | **ADR-05** | [`12-m11-doctype-blueprint-editor.md`](./12-m11-doctype-blueprint-editor.md) | `F-03`, `F-12`, `F-32` | `SC-08`, `SC-19` | **M11-A**：`docTypeBlueprint.ts` 纯函数（`decompile`/`compile` + `DSL v1` 解析/序列化）、`Spec Drift` 静态骨架归一化、`SlotDefinition` 源码工具字段映射与 `CreateDocTypeRequest` 补齐（`T-ADR05-01`~`12`）；<br>**M11-B**：`DocTypeEditorDrawer` 三 Tab 融合蓝图重构（可视化编排 + 参数化源码 + 顶层 `ir_facets` 自动并集 + 高级策略面板 + 跨模式 `persistedSlotIds` 防误改门禁 + 宽屏切换） | ✅ 已完成 |
| **M12** | **ADR-06** | [`13-m12-review-and-refine-studio.md`](./13-m12-review-and-refine-studio.md) | `F-08`, `F-09`, `F-15`, `F-33` | `SC-05`, `SC-20` | **M12-A**：20 张表建模、批注篮 CRUD API、前端零依赖锚定纯函数、`StreamSplitFilter`、`Ask` 查证与多模块工具对齐；<br>**M12-B**：两阶段 `Plan -> Scoped Slot Refine`、多槽位提案组与 `ApplyMultiSectionChanges` 证据无损原子采纳、审校精修双视图与画布原地审阅；<br>**M12-C**：`persist_for_regen` 三路径 L2 尾部回流、快捷切 `hybrid` 与全量质量门禁收口（`T-ADR06-01`~`15`） | ✅ 已完成 |
| **M13** | **ADR-07** | [`14-m13-single-repo-branch-switch.md`](./14-m13-single-repo-branch-switch.md) | `KA-07`, `F-34` | `SC-21` | `code-common/gitsync` 分支白名单校验、`ListRemoteBranches` 与浅克隆显式 refspec 切换修复；`archdoc_repo_module_policies.target_branch`、`BranchService` 无损重绑与漂移即时同步；全链路有效分支对齐；前端 `RepoBranchSelector` 接入弹窗与覆盖视图（`T-ADR07-01`~`12`） | ✅ 已完成 |
| **M14** | **ADR-08** | [`15-m14-dual-engine-doc-generation.md`](./15-m14-dual-engine-doc-generation.md) | `F-05`, `F-07`, `F-09`, `F-12`, `F-14`, `F-27`, `F-31`, `F-35` | `SC-02`, `SC-04`, `SC-09`, `SC-13`, `SC-18`, `SC-22` | **M14-A**：Native 超时零重试/0..10上限/三层流式看门狗/单文档 `scope_profile` 预算校准/三级合法 JSON 裁剪、`1 Task = 1 Scope × 1 DocType` 两阶段无竞态拆单与 `executeSingleSlotRetry` 全链路加固；<br>**M14-B**：零增表 3 列扩展+1 列扩容、`pkg/opencode/` 只读双模式桥接+进程组治理+8MB JSONL+`--session` 续跑、`opencodeSem` 编排与 `GET /api/engines`；<br>**M14-C**：前端引擎选择器、多文档拆单增量轮询监控队列、`TaskCenterPage` 筛选与 `opencode_model` 配置（`T-ADR08-01`~`16`） | ✅ 已完成 |
| **M15** | **ADR-09** | [`16-m15-arch-tree-primary-view.md`](./16-m15-arch-tree-primary-view.md) | `F-01`, `F-26`, `F-36` | `SC-12`, `SC-23` | **M15-A**：`GetArchTree` 非功能模块去挂仓与功能模块三态（`bound`/`unbound`/`repo_inactive` + `ignored`/未扫描目录实时兜底、先剪枝后聚合、`ArchTreeSummaryVO`）及 `GET /api/repos?arch_binding=unbound_repo` 仓库级 MECE 判定（`T-ADR09-01`~`07`）；<br>**M15-B**：`archTreeUtils.ts` 纯函数单测与 `/arch-tree` 单一 4 列树形表格重构（受控展开、`module:${id}` Key、`--tree-depth` Token 样式、噪声裁剪与关键状态保留、`buildArchTreeMicroPills`）（`T-ADR09-08`~`11`）；<br>**M15-C**：`/repos` 收敛为「未关联代码仓」（默认 `unbound_repo` / `arch_binding=all` 写 URL、防筛选陷阱）、导航排序、`/overview` 分区 1 迁徙 `getArchTree`、Studio 安全来源返回与全仓门禁（`T-ADR09-12`） | ✅ 已完成 |
| **M16** | **ADR-10** | [`17-m16-arch-reference-docs-and-context-injection.md`](./17-m16-arch-reference-docs-and-context-injection.md) | `F-37` | `SC-24` | **M16-A**：22 表（`ReferenceDoc`/`ReferenceDocBinding`）与 3 列扩展、`pkg/refdoc/` 纯领域切片/分级凭据门禁/单源 `EstimateTextTokens`、`CheckArchScopeWritePermission` + 归属单点写权防互锁 + 乐观锁原子落盘、`9` 新接口与 `GetArchTree` O(N) 计数（`T-ADR10-01`~`06`）；<br>**M16-B**：Native L0 KV Cache 前缀/非工具尾部 `<=1500T` 摘录/工具扩展、OpenCode v2 平级 `RefDir`+`EvalSymlinks`+`external_directory` 精确放行与 v1 `8000T` 内联、生成/Chat 注入与单槽位锁版、三重 Verifier 独立 `RefCitationsJSON` 与 `DeclaredTerms` 降级 `warning`（`T-ADR10-07`~`14`）；<br>**M16-C**：`refDocUtils.ts` 纯函数单测、`/arch-tree` 顶部与行内角标 + `RefDocDrawer`、`GenerateTaskModal` 预览与排除、`CanvasStudioPage` 独立引用溯源与全仓门禁（`T-ADR10-15`~`18`） | ✅ 已完成 |
| **M17** | **ADR-11** | [`18-m17-ref-doc-refine-studio.md`](./18-m17-ref-doc-refine-studio.md) | `F-38` | `SC-25` | **M17-A**：零新表（复用 `archdoc_llm_usage_logs`）、`pkg/refdoc` 导出 `ParseTOC` 与叶包 `refine.go`、`RefDocService` 无状态 `/refine` 与 `/versions` & `/diff`；<br>**M17-B**：`refDocStudioUtils.ts` 纯函数单测、独立 `/ref-docs/:docId/studio` 三栏精修台、`RefDocSplitEditor`、`RefDocConflictMergeModal` 与前滚恢复；<br>**M17-C**：`refDocs.ts` 契约对齐核验与全仓门禁收口 | ✅ 已完成 |
| **M18** | **ADR-12** | [`19-m18-scope-doc-repos-and-refdoc-git-sync.md`](./19-m18-scope-doc-repos-and-refdoc-git-sync.md) | `ADR-12` Phase 1 | `ADR-12` 验收 | 多产品四级树作用域文档仓绑定与向上继承、`docs_only` 排除、双轨 CodeArts AES-256-GCM 凭据、`ReferenceDoc` Git 拉取同步与 `submit-mr` 闭环 | ✅ 已完成 |
| **M19** | **ADR-15** | [`20-m19-agent-first-generation-and-ir-simplification.md`](./20-m19-agent-first-generation-and-ir-simplification.md) | `F-03`~`F-05`, `F-07`, `F-09`, `F-12`, `F-14`, `F-27`, `F-29`~`F-32`, `F-35`, `F-38`, `F-39` | `SC-02`, `SC-04`, `SC-09`, `SC-11`, `SC-15`~`SC-19`, `SC-22`, `SC-25`, `SC-26` | **Wave A (A1~A4)**：`DocType` v2 与 5 套内置模板及 v1→v2 升级、纯 Go `pkg/repomap/` 与强化 `.proto` 指纹、四级证据 `pkg/verifier/`（不可关闭全通道 Gate 4）、无 AST `pkg/drift/`（`git diff -U0` + `snippet_hash` + v2 `Spec Drift`）；<br>**Wave B (B1~B3)**：`pkg/agent/` 防腐层与单常驻 `opencode serve` 客户端（`location.directory`、`/model`、`/event` SSE、`prompt_msg_id` 对账、逐槽位严格去重、`2h`/`20m` 看门狗）、生成/刷新/Canvas Studio 统一收归 OpenCode 并移除全部业务配额、一次性清理 `archdoc_code_ir_facets`/CGO `treesitter`/`slice.go`/废弃 `pkg/llm/`；<br>**Wave C (C1~C2)**：极简前端重构、退役分片订阅指南、解除 `Makefile` 服务端 CGO 限制并全量通过 `CGO_ENABLED=0 make build-all` | ✅ 已完成 |
| **M20** | **ADR-16** | [`21-m20-pre-generation-interactive-alignment.md`](./21-m20-pre-generation-interactive-alignment.md) | `F-40` | `SC-27` | **Wave 1**：弹窗双模式外壳（`ModeSwitchCards`）+ `user_brief`（128-bit Nonce 栅栏 + Gate 4）全链路透传与重试继承；<br>**Wave 2**：第 24 张表 `archdoc_pregen_sessions`、`AgentRunner.ProbeSession`/`DeleteSession`、Bootstrap 双层拆分、`GenTask.InstanceGen` → `ChatSession` 温会话回填、`PreGenService`（乐观锁 + `activeTurns` 断连回退 + 零挂起占槽）、8 个 `/api/pregen-sessions` 接口、`ResourceReaper` 三项清理与前端三步向导；<br>**Wave 3**：第 6 个内置模板 `feature-design`、Verifier 真实代码优先转正 + 双阶段 `proposed_design` 豁免、`DocumentRevision` 血缘继承、`PublishService` 防死链 + `doc_kind: "proposal"`、`pkg/drift/` 双循环跳过与 Studio 立项回溯抽屉 | ✅ 已完成 |

---

## 3. 需求特性与验收场景 100% 覆盖追踪表

| 阶段一编号 | 波次 | 归属 Milestone | 关键验证方式 |
| :--- | :-: | :-: | :--- |
| **`D-04`** (`gitsync` 公共包) | W1 | **M1** (`T-M1-01`) | `code-common/backend/gitsync` 单测 + `code-shield` 全量 `go test ./...` 零回归 |
| **`D-01`~`D-03`** (`code-bench` 协同) | W1 | **M3** (`T-M3-05`) + **M7** | `code-bench` 前端 Frontmatter/路由单测 + 符号链接挂载联调 |
| **`F-01`** (仓库与子目录视图) | W1 | **M1** + **M4** | `handlers/repo_test.go` + URL 分页默认 25 条/页前端验收 |
| **`F-02`** (只读 Git 沙箱与降噪) | W1 | **M1** | `pkg/sandbox/*_test.go` + 并发锁与进程组强杀单测 |
| **`F-03`** (`DocType` 注册表) | W1/W2 | **M2** (Seed/只读) + **M5** (Web CRUD) | `pkg/doctype/*_test.go` + `handlers/doctype_test.go` (`400`/`403`/`409`) |
| **`F-04`** (Code IR 抽取与脱敏) | W1/W2 | **M2** (C/C++/Proto) + **M5** (Java/Py) | `make eval-baseline` 量化准确率断言（100% / ≥95% / ≥98% / ≥90% / 0 密钥） |
| **`F-05`** (L2 分层摘要与预算熔断) | W1 | **M2** | `httptest` Mock LLM + 首次调用前熔断（0 HTTP 请求）+ 取消与单槽位重试单测 |
| **`F-07`** (证据锚定与 Verifier 四重门禁) | W1 | **M2** | `pkg/verifier/*_test.go` 覆盖伪造符号、非法/超限 Mermaid、明文凭据 `blocker` |
| **`F-08`** (Canvas Studio 工作台) | W1/W2 | **M3**(源码API) + **M4**(W1) + **M5**(Chat) | 亮/暗双模主题验收 + 源码越权 `403` 单测 |
| **`F-09`** (手工直编 + SSE Chat 双轨修订) | W1/W2 | **M3** + **M4** + **M5** | 非目标章节 SHA256 字节级不变断言 + 乐观锁 `409` + SSE Diff `Accept`/`Reject` |
| **`F-10`** (章节所有权与锁定/孤立保护) | W1 | **M3** + **M4** | 重生成 `locked` 字节保留 + 模板删槽位转 `is_orphan=true` 单测 |
| **`F-11`** (定稿发布、`code-bench` 挂载与导出) | W1 | **M3** + **M4** | `.staging` 原子落盘、Frontmatter/深链、撤回清空目录、防 Zip-Slip 单测 |
| **`F-12`** (章节级双维漂移雷达与增量刷新) | W2 | **M6** | 仅改单一函数不误报其他章节（`SC-11`）、模板变更标 `Spec Drift`、增量刷新跳过 `locked` |
| **`F-13`** (三层 RBAC 与字段级审计) | W1 | **M1** | `SC-01` + `SC-12` 子目录负责人越权拦截 + `audit_logs` Diff 断言 |
| **`F-14`** (OpenAI Compatible 分层模型配置) | W1 | **M1** + **M4** | AES-256-GCM 加解密 + 接口/审计脱敏 `sk-****` + `httptest` 探活单测 |
| **`F-25`** (远端变更巡检调度) | W2 | **M6** | 仅巡检活跃已发布仓 + 失败指数退避不阻塞健康仓单测 |
| **`F-26`** (质量评测基线与度量看板) | W1/W2 | **M2**(Golden Sample) + **M6**(度量看板) | 5 类内置标准样例回归 + 按 `DocTypeRevision` 聚合修改率/采纳率单测 |
| **`F-27`** (沙箱与任务资源治理) | W2 | **M6** | 活跃租约免回收 + LRU 配额清理 + 交互优先于批量队列 + 全局并发排队单测 |
| **`F-28`~`F-31`** (ADR-04 模块发现/批次/切片/汇总) | ADR-04 | **M8** ~ **M10** | `T-ADR04-01`~`12` 全量物理隔离单测与 `SC-14`~`SC-18` 回归 |
| **`F-32`** (ADR-05 蓝图双模融合编辑器与 `Spec Drift` 精化) | ADR-05 | **M11** (`M11-A` + `M11-B`) | `T-ADR05-01`~`12`（`node --test` 纯函数 8 项 + Go `pkg/drift`/`handlers` 4 项）与 `SC-19` |
| **`F-33`** (ADR-06 审阅批注篮、多槽位精修与持久记忆) | ADR-06 | **M12** (`M12-A` + `M12-B` + `M12-C`) | `T-ADR06-01`~`15`（前端纯函数 3 项 + Go `pkg/llm`/`models`/`services`/`handlers` 10 项 + 门禁 2 项）与 `SC-20` |
| **`F-34`** (ADR-07 单仓目标分支切换与远端分支发现) | ADR-07 | **M13** | `T-ADR07-01`~`12`（`gitsync` 3 项 + `code-archdoc` 隔离库 8 项 + 前端纯函数 1 项）与 `SC-21` |
| **`F-35`** (ADR-08 单文档拆单、Native 加固与 OpenCode 双引擎) | ADR-08 | **M14** (`M14-A` + `M14-B` + `M14-C`) | `T-ADR08-01`~`16`（`pkg/llm` 3 项 + `pkg/opencode` Fake CLI 5 项 + 隔离库端到端 5 项 + 前端纯函数/构建 2 项 + 全局架构门禁 1 项）与 `SC-22` |
| **`F-36`** (ADR-09 架构文档全景单树表与未关联代码仓收敛) | ADR-09 | **M15** (`M15-A` + `M15-B` + `M15-C`) | `T-ADR09-01`~`12`（隔离库后端树聚合/三态兜底/仓库级 MECE 7 项 + `node --test` 前端纯函数 4 项 + 全仓质量门禁 1 项）与 `SC-23` |
| **`F-37`** (ADR-10 架构参考文档组织与双引擎上下文引用) | ADR-10 | **M16** (`M16-A` + `M16-B` + `M16-C`) | `T-ADR10-01`~`18`（`pkg/refdoc` + `pkg/llm` + `pkg/opencode` + `pkg/verifier` 纯 Go 6 项 + 隔离库 API/集成 8 项 + `node --test` 前端纯函数 1 项 + 全仓质量门禁 3 项）与 `SC-24` |
| **`F-38`** (ADR-11 架构参考文档精修工作台一期轻量方案) | ADR-11 | **M17** (`M17-A` + `M17-B` + `M17-C`) | `T-ADR11-01`~`10` 与 `SC-25`（M19 移除 `full` 预算拒单） |
| **`F-39`** (ADR-15 Agent-First 纯 OpenCode 与 Code IR 精简) | ADR-15 | **M19** (`Wave A` + `Wave B` + `Wave C`) | `AC-A1`~`AC-A4`、`AC-B1`~`AC-B3`、`AC-C1`~`AC-C2`、`SC-26` 与 `CGO_ENABLED=0 make build-all` |
| **`F-40`** (ADR-16 前置交互对齐、三步向导与 `feature-design` 闭环) | ADR-16 | **M20** (`Wave 1` + `Wave 2` + `Wave 3`) | `AC-W1`、`AC-W2`、`AC-W3`、`SC-27`、隔离库全量单测、`node --test` 与 `CGO_ENABLED=0 make build-all` |

---

## 4. 全局强制质量门禁 (Mandatory Quality Gates)

每一个 Milestone 合并前必须 **100% 通过**以下全部门禁，任何一项未通过均禁止进入下一个 Milestone：

1. **架构防腐零违规 (`make lint-arch`)**：
   - `pkg/*` 零导入 `models`/`services`/`handlers`/`gorm`/`gin`；
   - `pkg/` 与 `services/` 零直接访问全局 `models.DB`；
   - 零 `tree-sitter` CGO 依赖（M19 Wave B3 清理后三入口全量纯 Go）；
   - 自有 GORM 模型全部返回 `archdoc_` 表前缀。
2. **后端静态检查与物理隔离全量单测**：
   - `make test`（`go fmt` + `go vet` + 全部纯单测）零警告通过；
   - `TEST_DB_DSN="host=127.0.0.1 port=5432 user=postgres password=<PWD> dbname=postgres sslmode=disable" make test` 全绿，所有 DB 单测强制通过 `testdb.SetupIsolatedDB(t)` 隔离并自动清理。
3. **前端类型与规范门禁 (`make lint`)**：
   - `tsc --noEmit` 零错误、零 `any` 滥用；
   - `eslint` 零报错；
   - 样式严格使用 `--color-*` Token 与 `.code-archdoc-*` Flat BEM，亮/暗双主题完整适配，无静态内联 `style` 与硬编码颜色。
4. **纯 Go 静态单二进制与端口卫生**：
   - `CGO_ENABLED=0 make build-all`（M19 完成后）成功产出 `code-archdoc-server`、`code-archdoc-cli`、`code-archdoc-mcp` 全部 3 个静态二进制；
   - 验证结束后立即清理测试二进制与所有占用 `:8100` / `:5182` 的后台进程。
5. **W1 Exit Gate（波次硬隔离闸门）**：
   - 必须在 `M1`~`M4` 全部验收清单勾选完成，且端到端验证通过「`cpp_order_service` 夹具仓 → Git 同步 → C/C++/Proto Code IR → 5 类内置 `DocType` 生成 → Verifier 校验 → 手工直编与锁定 → 审批发布至 `publish_dir` → `code-bench` 符号链接浏览与深链回跳」完整纵向闭环后，方可启动 `M5`/`M6`。
