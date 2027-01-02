# 代码设计文档反推 (`code-archdoc`) 文档知识库 (Docs Hub)

本项目严格采用 **SDD (Spec-Driven Development，规范驱动开发) + TDD (Test-Driven Development，测试驱动开发)** 模式，所有提示词资产、需求边界、系统架构、数据表模型、API 契约、TDD 任务拆解与运维验证手册均在此目录中进行统一版本化管理。

---

## 目录分层架构

```text
docs/
├── 00-prompt/       # 提示词库：记录各阶段 SDD/TDD Prompt 资产与上下文演进指令
│   ├── 01-init-features-prompt.md         # 阶段一：特性矩阵 (Feature Matrix) 与需求边界生成提示词
│   ├── 02-design-prompt.md                # 阶段二：系统架构、GORM 模型与微前端交互设计提示词
│   ├── 03-api-and-tasks-prompt.md         # 阶段三：API 契约冻结与 TDD Milestone 任务拆解提示词
│   └── 04-tdd-implementation-prompt.md    # 阶段四：TDD 红-绿-重构编码实施与全链路交付验证提示词
├── 01-features/     # 北极星愿景宪章、特性边界与 v2 Docs-as-Code 规范：长期战略定位、特性清单矩阵、P0~P2 优先级、Non-Goals 与联邦仓库规范
│   ├── 00-north-star-vision.md            # 【北极星宪章】AI 时代动态架构护栏三层演进蓝图、SSOT 分层治理与现状映射
│   ├── 01-feature-matrix.md               # 阶段一：v1 需求范围、核心特性矩阵与验收场景定义
│   └── 02-docs-as-code-repo-spec.md       # [Draft/草案] 联邦三层代码仓拓扑、YAML Frontmatter 1.0、资产进仓红黑榜与 AGENTS.md 模板
├── 02-design/       # 系统技术架构 (SDD)：v1 五专篇系统架构与 v2 Git-first 演进蓝图
│   ├── 01-system-architecture.md               # 【总览篇】双模拓扑、运行时五层架构、跨模块协同(D-01~D-04)与包分层防腐
│   ├── 02-extraction-and-generation-engine.md  # 【核心引擎篇】Git 沙箱降噪、纯 Go RepoMap、单常驻 OpenCode 引擎、四级证据 Verifier 与资源调度 (v2.0)
│   ├── 03-doctype-drift-and-publishing.md      # 【领域治理篇】DocType v2 目录 SSOT、章节锁定、publish_dir 落盘、无 AST 双维漂移与质量度量 (v2.0)
│   ├── 04-workbench-and-security.md            # 【应用与安全篇】Canvas Studio & RefDoc Studio 组件树、双轨/无状态精修协议、三层/归属 RBAC 与审计
│   ├── 05-database-schema.md                   # 【数据模型篇】共享只读契约、全局 ER 图与 ADR-15 精简后的 archdoc_* GORM 建模字典 (v2.0)
│   └── 06-v2-git-first-evolution-blueprint.md  # [Draft/草案] v2 Git-first 演进研判（复用不重写）、PG 三类职责收敛、多入口改造与分级矩阵
├── 03-api/          # 接口与数据契约：RESTful & SSE API 签名、JSONB Schema、仓储接口与 TS 类型字典
│   ├── 01-http-api-contract.md            # 【API 契约】HTTP/SSE 接口字典（含 ADR-04 ~ ADR-15 增量）、RBAC 守卫、错误码与审计规范 (v2.0)
│   └── 02-data-model-and-dto-contract.md  # 【数据契约】物理表索引不变量、JSONB Schema、状态机、仓储接口与 TS 类型 (v2.0)
├── 04-tasks/        # TDD 实施规划与验收：Milestone 拆解、W1/W2 任务作战卡与自动化验收测试标准 (AC)
│   ├── 01-roadmap.md                           # 【工程路线图】W1(M1~M4) + W2(M5~M6) + 交付(M7) + ADR-04~ADR-15 (M8~M19) DAG 与质量门禁
│   ├── 02-m1-domain-model-and-api.md           # 【M1 作战卡】D-04 gitsync 底座、16 张领域模型、安全沙箱与 RBAC 基础 API
│   ├── 03-m2-codeir-doctype-and-generation.md  # 【M2 作战卡】Golden Sample、L1 C/C++/Proto IR、DocType 种子与 L2/Verifier 引擎
│   ├── 04-m3-revision-publish-and-bench-sync.md # 【M3 作战卡】手工直编、锁定/孤立保护、原子发布导出与 code-bench D-01~D-03
│   ├── 05-m4-w1-frontend-workbench.md          # 【M4 作战卡】W1 微前端核心工作台与 W1 Exit Gate 纵向闭环验收
│   ├── 06-m5-w2-java-python-doctype-and-chat.md# 【M5 作战卡】Java/Python 解析、DocType Web CRUD 与 SSE Chat 局部精修
│   ├── 07-m6-w2-drift-metrics-and-governance.md # 【M6 作战卡】F-25 巡检、F-12 双维漂移雷达、F-26 质量看板与 F-27 资源治理
│   ├── 08-m7-portal-integration-and-delivery.md# 【M7 作战卡】CodeBench 门户联调、SC-01~SC-13 全量回归与单二进制交付
│   ├── 09-m8-module-discovery-batch-and-worktree-lock.md # 【M8 作战卡】一层模块自动发现、范围迁移、批量生成与可降级工作区读写锁
│   ├── 10-m9-base-slice-module-context-and-repo-anchors.md # 【M9 作战卡】整仓基线切片、module_context 分片、仓库级证据锚点与外部契约漂移
│   ├── 11-m10-hierarchical-rollup-drift-and-navigation.md  # 【M10 作战卡】仓库级共享术语表、层级汇总 (module_digests)、双源漂移与模块导航
│   ├── 12-m11-doctype-blueprint-editor.md                  # 【M11 作战卡】DocType 蓝图化双模融合编辑器与 Spec Drift 模板判定精化
│   ├── 13-m12-review-and-refine-studio.md                  # 【M12 作战卡】Canvas Studio 审阅批注篮、多槽位综合精修与文档级审校记忆
│   ├── 14-m13-single-repo-branch-switch.md                 # 【M13 作战卡】单仓目标分支切换与远端分支发现 (ADR-07)
│   ├── 15-m14-dual-engine-doc-generation.md                # 【M14 作战卡】单文档粒度拆单、Native 加固与 OpenCode 双引擎文档反推 (ADR-08)
│   ├── 16-m15-arch-tree-primary-view.md                    # 【M15 作战卡】架构文档全景主视图树表化重构与未关联代码仓定位收敛 (ADR-09)
│   ├── 17-m16-arch-reference-docs-and-context-injection.md # 【M16 作战卡】基于架构树层级的 Markdown 参考文档组织与双引擎上下文引用 (ADR-10)
│   ├── 18-m17-ref-doc-refine-studio.md                     # 【M17 作战卡】架构参考文档精修工作台（一期轻量方案）(ADR-11)
│   ├── 19-m18-scope-doc-repos-and-refdoc-git-sync.md       # 【M18 作战卡】多产品四级树作用域文档仓、双轨 Git 凭据与 RefDoc 提 MR 闭环 (ADR-12)
│   ├── 20-m19-agent-first-generation-and-ir-simplification.md # 【M19 作战卡】Agent-First 文档生成、单常驻 OpenCode 托管与 Code IR 精简 (ADR-15 Wave A/B/C)
│   ├── 21-m20-pre-generation-interactive-alignment.md      # 【M20 作战卡】文档生成前置交互对齐、三步引导共创与 feature-design 闭环 (ADR-16 Wave 1/2/3)
│   └── 22-m21-repo-doc-git-delivery-and-mr-workflow.md     # 【M21 作战卡】业务代码仓文档交付、两段式发布与仓库级聚合提 MR (ADR-17 Wave 1~4)
├── 05-adr/          # 架构决策记录 (ADR)：重大技术选型与权衡记录 (Architecture Decision Records)
│   ├── 01-microfrontend-and-table-prefix-isolation.md # ADR-01：微前端集成、共享库表前缀隔离与 TDD 测试策略
│   ├── 02-cpp-parser-and-code-ir-storage.md           # ADR-02：C/C++ tree-sitter 容错解析与 Code IR 压缩分片存储选型
│   ├── 03-evidence-anchor-and-publish-mount.md        # ADR-03：跨提交稳定证据锚点与 code-bench 符号链接挂载发布契约
│   ├── 04-module-scope-discovery-and-hierarchical-docs.md # ADR-04：Monorepo 一层模块发现、整仓抽取按模块切片与层级文档汇总
│   ├── 05-doctype-blueprint-dual-mode-editor.md       # ADR-05：文档类型蓝图化双模融合编辑器与 Spec Drift 模板判定精化
│   ├── 06-document-review-and-refine-studio.md        # ADR-06：Canvas Studio 审阅批注篮、多槽位综合精修与文档级审校工作台架构
│   ├── 07-single-repo-branch-switch.md                # ADR-07：单仓目标分支切换与远端分支发现架构
│   ├── 08-dual-engine-doc-generation.md               # ADR-08：单文档粒度任务编排、Native 引擎加固与 OpenCode 双引擎文档反推架构
│   ├── 09-arch-tree-primary-view-and-unassigned-repos.md # ADR-09：架构文档全景主视图树表化重构与未关联代码仓定位收敛
│   ├── 10-arch-reference-docs-and-context-injection.md  # ADR-10：基于架构树层级的 Markdown 参考文档组织与双引擎上下文引用架构
│   ├── 11-ref-doc-refine-studio.md                      # ADR-11：架构参考文档精修工作台（一期轻量方案）架构设计
│   ├── 12-git-backed-document-versioning-and-branching.md # ADR-12 [Accepted]：多产品四级树作用域文档仓、双轨凭据与 RefDoc 提 MR 闭环（Phase 1/M18 已冻结实施）
│   ├── 13-index-layer-and-lightweight-graph.md         # ADR-13 [Accepted]：PG 只读索引 7 表、qwen-embedding / pgvector RRF 混合检索、Recursive CTE 图谱与无状态 CLI
│   ├── 14-mcp-server-and-codearts-mr-gate.md           # ADR-14 [Accepted]：只读 MCP Server (3 核心工具)、CodeArts GitLab v4 适配与三步走 MR 门禁
│   ├── 15-agent-first-generation-and-ir-simplification.md # ADR-15 [Accepted]：Agent-First 一次性重构、单托管 OpenCode Serve、极简内网读码与 2h 超时兜底
│   ├── 16-pre-generation-interactive-alignment.md       # ADR-16 [Accepted]：前置交互对齐、双模式三步向导、feature-design 模板、8 接口与三段式单 Session 接力
│   └── 17-repo-doc-git-delivery-and-mr-workflow.md      # ADR-17 [Accepted]：业务代码仓文档交付、两段式发布、仓库级聚合交付抽屉与防漂移 MR 闭环
└── 06-ops/          # 交付、运维与使用指南：双模联调、隔离测试、生产部署与宣讲底稿归档
    ├── 01-verification-and-deployment-guide.md  # 联调验证、自动化回归测试与生产部署操作指南
    └── 03-ai-era-vision-presentation.md         # AI 时代架构文档体系演进 PPT 大纲与演讲词归档（管理层/架构师宣讲底稿）
```

---

## 目录治理规则

1. **全链路双位编号递进**：
   - 一级子目录采用阶段双位数字前缀（`00-` ~ `06-`）；
   - 各阶段目录下的**所有 Markdown 文档必须带双位数字编号前缀**（如 `01-feature-matrix.md`、`01-system-architecture.md`、`01-http-api-contract.md`、`01-roadmap.md`），保证在文件树、IDE 及文档中心中保持严格时序与逻辑有序性。
2. **规范先行与测试驱动 (SDD + TDD)**：
   - 任何业务代码实施前，必须先在 `01-features/`、`02-design/`、`03-api/` 与 `04-tasks/` 中冻结设计契约与验收标准 (AC)；
   - 实施阶段遵循 **TDD（先写测试 -> 运行失败 Red -> 编写实现通过 Green -> 重构优化 Refactor）**，所有数据库单测必须通过 `testdb.SetupIsolatedDB` 实现物理隔离。
3. **决策可溯**：凡涉及关键架构选型、数据模型拆分、跨模块交互或性能权衡，须在 `05-adr/` 中以标准 ADR 模板记录背景与决策理由。
