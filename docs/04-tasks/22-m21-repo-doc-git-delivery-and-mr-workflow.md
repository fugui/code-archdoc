# M21 作战卡：业务代码仓文档交付、两段式发布与仓库级聚合提 MR（ADR-17）

- **关联 ADR**：[`ADR-17`](../05-adr/17-repo-doc-git-delivery-and-mr-workflow.md)（`Accepted`，代码基线 `108e0a9`）、[`ADR-12`](../05-adr/12-git-backed-document-versioning-and-branching.md)（Phase 2）
- **上游规范**：[`02-docs-as-code-repo-spec.md`](../01-features/02-docs-as-code-repo-spec.md)、[`06-v2-git-first-evolution-blueprint.md`](../02-design/06-v2-git-first-evolution-blueprint.md)、[`ADR-03`](../05-adr/03-evidence-anchor-and-publish-mount.md)、[`ADR-06`](../05-adr/06-document-review-and-refine-studio.md)、[`ADR-07`](../05-adr/07-single-repo-branch-switch.md)、[`ADR-15`](../05-adr/15-agent-first-generation-and-ir-simplification.md)、[`ADR-16`](../05-adr/16-pre-generation-interactive-alignment.md)
- **已拍板约束（`OQ-1` ~ `OQ-5`）**：
  1. `OQ-1`：未显式配置策略时默认 `managed_sync`（仅显式触发提交 MR，零自动推送侵入）；
  2. `OQ-2`：`graduate_to_git` 移交后保留仓库负责人/管理员「重新接管回平台」逃生口（`POST /api/documents/:id/reclaim-from-git`，二次确认 `confirm: true` + `reason` + `commonAudit`）；
  3. `OQ-3`：`AGENTS.md` 入仓默认省略 YAML Frontmatter（`omit_agents_frontmatter=true`），守住百行预算；
  4. `OQ-4`：Commit Message 默认附加 `[skip ci]`（`append_skip_ci=true`），提交前允许单次取消；
  5. `OQ-5`：严禁 `draft` 跳过定稿直接提 MR（强制 `status == approved` + Verifier `CanApprove == true && BlockerCount == 0` + Gate 4 终检）。
- **日期**：2027-01-02
- **分波交付纪律**：严格按 **Wave 1 → Wave 2 → Wave 3 → Wave 4** 推进，每波遵循 TDD（Red → Green → Refactor），完成后必须全部通过 `make lint-arch`、`make lint`、物理隔离库 `TEST_DB_DSN=... make test`、`cd frontend && npm test` 与 `CGO_ENABLED=0 make build-all && make clean-bin`，零警告通过后独立提交并推送，再推进下一波。

---

## 1. Wave 1：数据模型、GitProvider 收敛原语、渲染适配与漂移护栏

### 1.1 改动范围
- **数据模型与仓储（24 → 26 张自有 `archdoc_*` 表，零共享表 DDL）**：
  - 新增 `models/repo_git_delivery.go`：第 25 张 `archdoc_repo_git_delivery_policies`（`RepoGitDeliveryPolicy`，默认值 `delivery_mode='managed_sync'`、`managed_root_dir='docs/archdoc'`、`branch_prefix='archdoc/sync'`、`append_skip_ci=true`、`auto_index_on_merge=true`、`omit_agents_frontmatter=true`）、第 26 张 `archdoc_doc_git_deliveries`（`DocGitDelivery`）及对应仓储方法；
  - `models/db.go`：将两个新模型注册至 `AllOwnModels()`；
  - `models/document.go`：`Document` 增补向后兼容同步冗余列（`GitTargetPath`、`GitSyncStatus`、`SyncedRevisionNo`、`SyncedDocCommitSHA`、`SyncedContentSHA256`、`ActiveMRIID`、`ActiveMRURL`、`GraduatedAt`）；
  - `models/models_test.go`：表数量契约断言从 `24` 更新为 `26`（`TestAll26TablesPrefixAndAutoMigrate`）。
- **Git 平台 API 扩展**：
  - `pkg/gitprovider/types.go`、`pkg/gitprovider/codearts.go`、`pkg/gitprovider/codearts_test.go`：扩展 `Provider.GetMergeRequest(ctx, projectID, mrIID int64) (*MergeRequest, error)` 并补充单测（覆盖 `opened` / `merged` / `closed` / `404` / 包装响应）。
- **目标感知渲染适配**：
  - `pkg/publisher/renderer.go`、`pkg/publisher/publisher_test.go`：在 `RenderTargetBusinessRepo` 模式下支持 `proposed_design` 拟新增锚点（不输出 404 相对路径链接，保留纯文本 `[拟新增]` 语义标注）与 `OmitFrontmatter bool`（支撑 `AGENTS.md` 默认省略 YAML Frontmatter，仅保留顶部单行引用元信息）。
- **防自触发漂移护栏**：
  - `pkg/drift/code_drift.go`、`services/drift_service.go` 及漂移单测：扩展 `CodeDriftInput.IgnoredPaths` / `IgnoredPrefixes`（结合 `pkg/frontmatter.IsManagedDocPath` 与仓库策略 `managed_root_dir`）与 `SyncedDocCommitSHA` 双 SHA 快速跳过路径；全部变更均落入受管文档路径时直接判定 `HasDrift = false`（`ParsedFiles = 0`）。

### 1.2 验收标准 (AC-W1)
1. `TestAll26TablesPrefixAndAutoMigrate` 隔离库全绿，存量 `Document` 迁移后默认 `git_sync_status='not_applicable'`、`graduated_at IS NULL`；
2. `GetMergeRequest` 单测覆盖正常、合入、关闭、鉴权失败与包装 JSON；
3. `RenderMarkdown` 在 `RenderTargetBusinessRepo` 下：`proposed_design` 不产生 404 相对链接且带 `[拟新增]`、`OmitFrontmatter=true` 时省略 YAML Frontmatter、`feature-design` 映射为 `doc_kind: "proposal"`；
4. `DetectCodeDrift` 与 `DriftOrchestrator` 单测覆盖：纯受管文档变更零误报、混合变更仅检测源码、命中 `SyncedDocCommitSHA` 快速跳过；
5. `make lint-arch`、`make lint`、`TEST_DB_DSN=... make test`、`cd frontend && npm test` 与 `CGO_ENABLED=0 make build-all && make clean-bin` 全绿。

---

## 2. Wave 2：业务仓交付编排服务与 7 个 REST API（隔离库 TDD）

### 2.1 改动范围
- **领域编排服务**：
  - 新增 `services/repo_git_delivery_service.go`（直接复用 `DocRepoService.ResolveCodeArtsClient` 双轨凭据解析，绝不重复造轮子）：
    - 内置 6 类 `DocType` 默认入仓开关与路径映射表（`agents-context`、`system-architecture`、`data-and-contract`、`ops-and-config`、`feature-design`、`code-walkthrough` 默认跳过；支持 `managed_sync` 与 `graduate_to_git` 前缀及单仓覆盖，路径经 `sandbox.NormalizeSubdir` 防穿越）；
    - 未建策略行时默认生效 `delivery_mode='managed_sync'`、`append_skip_ci=true`、`omit_agents_frontmatter=true`；
    - `GetDeliveryPlan`：按「待提交 / 评审中 / 已同步 / 已移交 / 按策略跳过」分组输出 Staging 清单，结合本地只读沙箱与远端文件哈希计算外部手改冲突四态（`create` / `clean_update` / `unmanaged_exists` / `external_modified`）；
    - `PreviewDelivery`：调用 `RenderTargetBusinessRepo` 渲染目标 Markdown 并与仓内现存文件生成 Unified Diff；
    - `SubmitRepoDeliveryMR`（聚合与单篇统一入口）：强校验全部选中文档 `status == approved`（`OQ-5`）且 Verifier `CanApprove == true && BlockerCount == 0`；对最终渲染文本执行 Gate 4 `security.NewSecretRedactor()` 硬阻断；校验冲突条目必须显式 `overwrite_confirmed=true`（否则 `409`）；按 `(repo_id, ref_name)` 串行互斥推送固定前缀机器人分支 `archdoc/sync/<sanitized_ref>`，多文件原子 `CommitFiles` 并幂等创建/更新 Open MR；
    - `RefreshMRStatuses`：调用 `GetMergeRequest` 将 `merged` 收敛为 `synced` / `graduated`（写 `graduated_at` 与 `synced_doc_commit_sha` / `merge_commit_sha`）、`closed` 收敛回 `pending_sync`；
    - `ReclaimDocumentFromGit`（`OQ-2` 逃生口）：仅仓库负责人/管理员可用，强校验 `confirm: true` 与非空 `reason`，清空 `graduated_at` 并将 `git_sync_status` 置为 `pending_sync`。
- **既有服务联动**：
  - `services/publish_service.go`：`PublishDocument` 成功后按仓库策略自动更新 `git_sync_status`（`pending_sync` 或 `not_applicable`），绝不因远程 Git 不可用阻塞门户定稿；`UnpublishDocument` 同步复位状态；
  - `services/revision_service.go` & `services/chat_service.go`：对 `graduated_at != nil` 的文档拦截常规编辑/精修，返回 `409 DOC_GRADUATED_READONLY`。
- **HTTP 接口、路由与审计**：
  - 新增 `handlers/repo_git_delivery.go`，挂载全部 7 个受保护路由于 `handlers/router.go` 与 `main.go` 接线：
    1. `GET /api/repos/:repo_id/git-delivery-policy`
    2. `PUT /api/repos/:repo_id/git-delivery-policy`
    3. `GET /api/repos/:repo_id/git-delivery-plan`
    4. `POST /api/repos/:repo_id/git-delivery/preview`
    5. `POST /api/repos/:repo_id/git-delivery/submit-mr`
    6. `POST /api/repos/:repo_id/git-delivery/refresh-mr-status`
    7. `POST /api/documents/:id/reclaim-from-git`
  - 全部写操作接入 `commonAudit` 审计，响应与审计快照严禁泄露明文 Token；RBAC 统一复用 `RBACService.CheckScopeWritePermission(ctx, user, repoID, "")`。
- **测试**：新增 `services/repo_git_delivery_service_test.go` 与 `handlers/repo_git_delivery_test.go`（隔离库 `testdb.SetupIsolatedDB`）。

### 2.2 验收标准 (AC-W2)
1. 7 个接口端到端全覆盖：正常 CRUD、路径穿越 `400`、越权 `403`、未定稿 `draft` 提 MR `422`、Gate 4 凭据阻断 `422 VERIFIER_BLOCKED`、未配置写凭据 `422`、未确认外部冲突 `409`、幂等复用同一 Open MR 不重复建单、`reclaim-from-git` 缺确认 `400` 与非 `graduated` `409`；
2. 响应、日志与 `audit_logs` 中零明文 Token 泄露；
3. `graduated` 文档被直编/Chat 拦截并返回 `409 DOC_GRADUATED_READONLY`，`reclaim-from-git` 后恢复可编辑并记录审计；
4. `make lint-arch`、`make lint`、`TEST_DB_DSN=... make test`、`cd frontend && npm test` 与 `CGO_ENABLED=0 make build-all && make clean-bin` 全绿。

---

## 3. Wave 3：全系统前端交付 UI 与四级架构树 / 漂移雷达联动

### 3.1 改动范围
- **类型、API 与纯函数工具**：
  - `frontend/src/types/` 增量定义交付策略、Staging 计划、冲突四态、预览 Diff、MR 批次与 `Document` 同步字段；
  - 新增 `frontend/src/api/repoGitDelivery.ts` 与 `frontend/src/utils/errorMessages.ts` 错误码映射；
  - 新增 `frontend/src/utils/gitDeliveryUtils.ts` + `frontend/src/utils/gitDeliveryUtils.test.ts`（并注册进 `frontend/package.json` 的 `test` 脚本）。
- **核心交付组件（严守 `@code/common` `<Modal>`/`<Drawer>`/`useConfirm`/`StatusTag` 与 `--color-*`/`--z-index-*` 静态门禁）**：
  - `frontend/src/components/delivery/RepoGitDeliveryPolicyModal.tsx`（托管模式、受管根目录、6 类 DocType 覆写、`[skip ci]` 默认开关、`omit_agents_frontmatter` 开关、生效双轨凭据状态及跳转 `AdminOpsPage` 引导）；
  - `frontend/src/components/delivery/RepoGitDeliveryDrawer.tsx`（顶部目标/授权/活跃 MR 条 + 中段分组 Staging 勾选 + Pre-flight 渲染/Unified Diff 预览 + 冲突条目默认取消勾选与显式覆写确认 + 底部幂等分支/`[skip ci]` 开关/聚合提交 MR）；
  - `frontend/src/components/delivery/SingleDocSubmitMRModal.tsx`（Canvas Studio 单篇快捷提 MR 确认弹窗，复用 `submit-mr` 接口）。
- **四大界面触点接入**：
  - `ArchTreeCoveragePage.tsx` & `RepoCoveragePage.tsx`：仓库行接入状态感知触发按钮（`同步到代码仓 (N)` / `MR !iid 评审中 ↗` / `代码仓已同步`）与策略配置入口；与 M18 上位文档仓状态徽章保持一致；
  - `CanvasStudioPage.tsx` & `StudioTopBar.tsx`：「发布」文案升级为「定稿发布」；紧邻展示状态驱动的 Git 同步胶囊（`待入代码仓` 下拉：单篇快捷提 MR / 打开本仓交付抽屉；`MR !iid 评审中 ↗`；`vN 待更新至 MR !iid`；`已移交 Git`）；定稿后 Toast 附带非阻塞快捷链接；
  - `DriftRadarPage.tsx`：漂移修复定稿后透出「已更新，待同步代码仓」徽章与快捷打开本仓交付抽屉入口。

### 3.2 验收标准 (AC-W3)
1. `gitDeliveryUtils.test.ts` 纳入 `frontend/package.json` `test` 脚本且 `cd frontend && npm test` 全绿；
2. 亮/暗双模主题零硬编码色值、无手写 `position: fixed` 遮罩，`make lint`（含 `check-overlay-guard.mjs`、`check-select-guard.mjs`）零警告通过；
3. 端到端交互逻辑完备：单仓零配置默认 `managed_sync` 可直接打开抽屉预览渲染并聚合提 MR；冲突项默认取消勾选且未确认不可提交；`draft` 态不开放提 MR；
4. `make lint-arch`、`make lint`、`TEST_DB_DSN=... make test` 与 `CGO_ENABLED=0 make build-all && make clean-bin` 全绿。

---

## 4. Wave 4：`Graduate to Git` 只读锁、重新接管逃生口与后台 MR 状态自动收敛

### 4.1 改动范围
- **`CanvasStudioPage.tsx` 只读锁与逃生口**：`graduated` 状态渲染顶部信息横幅并锁定常规编辑/精修/发布按钮；仅仓库负责人/管理员可见「重新接管回平台」按钮，弹出带必填理由与二次确认勾选的弹窗，调用 `POST /api/documents/:id/reclaim-from-git` 成功后解除锁定并刷新状态。
- **后台 MR 状态自动收敛**：在 `services/poller_service.go`（或巡检定时钩子）中复用 `RefreshMRStatuses`，定期收敛处于 `mr_open` 的活跃 MR（合入 → `synced`/`graduated` 并回写 `SyncedDocCommitSHA` 防漂移误报；关闭 → `pending_sync`），单仓异常隔离不拖垮全局巡检。
- **全量回归与文档收口**：补充巡检收敛单测与端到端场景回归，更新 `docs/04-tasks/01-roadmap.md`（若需）与完成状态标注。

### 4.2 验收标准 (AC-W4)
1. `graduated` 文档在前端完整呈现只读横幅与锁定态；非负责人/非管理员无「重新接管」入口，负责人填写理由确认后可正常接管恢复编辑；
2. 后台巡检单测覆盖：MR 已合并收敛为 `synced`/`graduated` 且下次漂移巡检零误报、MR 已关闭回退 `pending_sync`、单仓 API 故障不影响其它仓库巡检；
3. 全仓 `make lint-arch`、`make lint`、`TEST_DB_DSN=... make test`、`cd frontend && npm test`、`CGO_ENABLED=0 make build-all && make clean-bin` 全部零警告通过。
