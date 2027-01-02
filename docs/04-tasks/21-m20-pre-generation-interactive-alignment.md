# M20 作战卡：文档生成前置交互对齐与引导式设计起草（ADR-16）

- **关联 ADR**：[`ADR-16`](../05-adr/16-pre-generation-interactive-alignment.md)（`Accepted`，代码基线 `fa178e4`）
- **上游规范**：[`01-feature-matrix.md`](../01-features/01-feature-matrix.md) (`F-40` / `SC-27`)、[`02-extraction-and-generation-engine.md`](../02-design/02-extraction-and-generation-engine.md) (§9)、[`03-doctype-drift-and-publishing.md`](../02-design/03-doctype-drift-and-publishing.md) (§8)、[`04-workbench-and-security.md`](../02-design/04-workbench-and-security.md) (§4.3/§4.4)、[`05-database-schema.md`](../02-design/05-database-schema.md) (§5)、[`01-http-api-contract.md`](../03-api/01-http-api-contract.md) (§13)、[`02-data-model-and-dto-contract.md`](../03-api/02-data-model-and-dto-contract.md) (§16)
- **日期**：2027-01-02
- **分波交付纪律**：严格按 **Wave 1 → Wave 2 → Wave 3** 推进，每波遵循 TDD（Red → Green → Refactor），完成后必须全部通过 `make lint-arch`、`make lint`、`make test`（含物理隔离库 `TEST_DB_DSN` 全量单测）、前端纯函数 `npm test` 与 `CGO_ENABLED=0 make build-all && make clean-bin`，零警告通过后独立提交并推送，再推进下一波。

---

## 1. Wave 1：双模式外壳拆分 + 快捷轨 `user_brief` 全链路透传与重试继承

### 1.1 改动范围
- **后端**：`models/task.go`（增量 `IntentKind`、`GenerationBriefJSON`）、`pkg/agent/types.go` & `pkg/agent/pregen.go`（纯 Go `UserBrief` 校验、`WrapUntrustedUserInput` 128-bit Nonce 数据栅栏与格式化上下文）、`pkg/agent/opencode/client.go`（写入正式写作契约头）、`services/generation_service.go` / `services/batch_generation.go` / `services/agent_generation.go`（`GenerateTaskRequest`/`BatchGenerateRequest` 可选 `user_brief` + `intent_kind`、Gate 4 `verifier.ScanChannelText` 阻断、`RetryTask`/`RetrySlotTask` 继承）、`handlers/task.go`（入参绑定与 `400`/`422` 错误映射）。
- **前端**：`frontend/src/types/`、`frontend/src/api/`、`frontend/src/utils/errorMessages.ts`、新增 `frontend/src/components/pregen/ModeSwitchCards.tsx`、更新 `frontend/src/components/GenerateTaskModal.tsx`（保持 `GenerateTaskModalProps` 对 4 个页面调用方 100% 兼容，新增顶层双模式切换卡与快捷轨「补充关注点 / 写作说明（可选）」折叠区）。

### 1.2 验收标准 (AC-W1)
1. 直出与批量模式默认行为零回归；
2. 快捷轨/批量接口携带 `user_brief` 正常落库 `GenTask.GenerationBriefJSON`，以 128-bit Nonce 栅栏注入 Prompt 正式写作契约头，且 `RetryTask` / `RetrySlotTask` 完整继承；
3. 多选 `DocType` 传入 `intent_kind="feature_design"` 返回 `400 INVALID_TASK_PARAM`；`user_brief` 含非法路径穿越返回 `400 INVALID_PREGEN_PARAM`；含明文凭据返回 `422 PREGEN_SECRET_BLOCKED`；
4. `make lint-arch`、`make lint`、`TEST_DB_DSN=... make test`、`cd frontend && npm test` 与 `CGO_ENABLED=0 make build-all && make clean-bin` 全绿。

---

## 2. Wave 2：第 24 张表 `archdoc_pregen_sessions`、三段式单 Session 接力、8 接口与三步向导

### 2.1 改动范围
- **数据模型与仓储**：新增 `models/pregen.go`（第 24 张自有表 `archdoc_pregen_sessions` + `PreGenSessionRepository` + 数据库乐观锁 `TransitionPreGenStatus`）；`models/db.go` 注册模型；`models/task.go` 增补 `InstanceGen`、`PreGenSessionID`；同步更新 `models/models_test.go` 自有表数量契约断言至 `24`。
- **引擎防腐层**：`pkg/agent/types.go`、`pkg/agent/pregen.go`、`pkg/agent/opencode/client.go`、`pkg/agent/opencode/manager.go`：
  - 新增 `AgentRunner.ProbeSession(ctx, sessionID, expectedWorkDir)`（兼容裸 JSON 与 `{"data": ...}` 包装响应，任何探测失败均安全回退为无感新建）与 `DeleteSession(ctx, sessionID)`；
  - `DocGenRequest` 增补 `WarmSessionID`/`WarmInstanceGen`/`SkipWorkspaceBootstrap`；
  - `buildSlotBatchPrompt` 拆分为 **环境导览层**（温会话跳过）与 **正式写作契约层**（首槽位强制注入）；
  - 纯 Go 平衡 JSON 对象提取器与预分析/蓝图 Schema 校验器。
- **领域编排与后台回收**：
  - `services/agent_generation.go`：落库 `GenTask.InstanceGen`，6 项校验温会话接力；
  - `services/chat_service.go`：首次创建 `ChatSession` 时从同操作者 `GenTask` 自动回填温会话种子；
  - 新增 `services/pregen_service.go`：`activeTurns` 取消表 + 优雅停机钩子、SSE 断连/中断即时回退、`Round 2`/`synthesizing` 失败保留 `Round 1` 成果、人工等待态零占槽/零租约、单次 JSON 格式自愈重试、`LLMUsageLog(pregen_analyze/pregen_synthesize)`、`/confirm` 强幂等与 `429 QUEUE_FULL` 保草稿；
  - `services/reaper_service.go`：新增三项保底清理（僵尸轮次兜底、2h 空闲 `DeleteSession` 回收、7 天未确认草稿标 `expired` 且**严禁过期 `confirmed`**）。
- **HTTP/SSE 接口与路由**：新增 `handlers/pregen.go`、挂载 `/api/pregen-sessions` 8 个路由于 `handlers/router.go`（`PATCH` 免写 `commonAudit`；`GET /:id` 双态权限切分；SSE 心跳与 5 类事件帧）；`main.go` 接线与优雅停机。
- **前端**：新增 `frontend/src/api/pregen.ts`、`frontend/src/utils/pregenUtils.ts` + `pregenUtils.test.ts`、`frontend/src/components/pregen/{PreGenStepBrief,PreGenStepQA,PreGenStepBlueprint}.tsx`；升级 `ModeSwitchCards.tsx` 与 `GenerateTaskModal.tsx` 承接草稿恢复横幅、基线漂移横幅与三步引导共创完整流转。

### 2.2 验收标准 (AC-W2)
1. `TestAll24TablesPrefixAndAutoMigrate` 隔离库全绿；
2. 人工等待态 `opencodeSem` 与 `ActiveLeaseManager` 租约计数严格为 `0`；
3. `ProbeSession` 单测覆盖裸 JSON、`{"data":...}` 包装、目录不匹配与 404 失败降级；默认模型下无假阳性；
4. 并发双击触发乐观锁返回 `409 PREGEN_BUSY_CONFLICT`；`Round 2` 或 `synthesizing` 异常/中断无损回退 `awaiting_answers` 保留 `Round 1`；`confirmed` 态 7 天后不被 Reaper 误标 `expired`；`PATCH` 不产生 `audit_logs` 记录；
5. `PreGenSession → GenTask → ChatSession` 三段接力与回退重建全覆盖单测通过；
6. 前端 `pregenUtils.test.ts` 纳入 `npm test` 且全仓 lint/test/build-all 全绿。

---

## 3. Wave 3：第 6 个内置模板 `feature-design`、拟新增契约全链路与 Studio 回溯抽屉

### 3.1 改动范围
- **模板与元数据穿透**：
  - `pkg/doctype/schema.go`（`Meta` + `knownMetaKeys` + `builtinShortNames`/`builtinCategories`）、`pkg/doctype/seed.go`（`BuiltinSlugs` 扩至 6）与新增 `pkg/doctype/builtin/feature-design/{meta.json,template.md,generation_prompt.md,refine_prompt.md}`；同步更新模板单测至 6；
  - `models/doctype.go`、`services/doctype_service.go`、`handlers/doctype.go`、`frontend/src/types/`、`frontend/src/utils/docTypeUtils.ts`（`exclude_from_baseline_coverage` 过滤基线覆盖分母与批量默认排除，`DOC_TYPE_CATEGORY_PRESETS` 补充 `'方案设计'`）。
- **Verifier、修订血缘、发布与漂移**：
  - `pkg/verifier/`：`EvidenceLevelProposedDesign = "proposed_design"`、`VerifyInput.IntentKind`/`ProposedItems`、真实代码优先转正 + 双阶段 `proposed_design` 豁免（越权/`path_escape` 仍硬阻断）；
  - `models/document.go`：`DocumentRevision` 增量 `PreGenSessionID`/`IntentKind`/`ProposedItemsJSON`；
  - `services/generation_service.go` / `services/agent_generation.go` / `services/revision_service.go`：生成与二次直编/Chat 采纳/回滚/孤立处置/增量刷新全链路继承血缘与 `ProposedItems`；
  - `pkg/publisher/` & `services/publish_service.go`：跳过 `proposed_design` 源码预览深链改写，Docs-as-Code Frontmatter `doc_kind` 映射为 `"proposal"`；
  - `pkg/drift/code_drift.go`：`symbolCoveredFiles` 预扫描循环与主循环两处均跳过 `proposed_design`。
- **Canvas Studio 溯源联动**：
  - 新增 `frontend/src/components/studio/PreGenDecisionDrawer.tsx`；
  - `frontend/src/pages/CanvasStudioPage.tsx`：修订含 `pregen_session_id` 时顶部渲染「立项与问答决策」按钮并打开只读抽屉；右侧独立聚合展示《拟新增契约清单》（`proposed_design`）。

### 3.2 验收标准 (AC-W3)
1. 内置模板单测（`pkg/doctype` 与 `frontend/src/utils/docTypeBlueprint.test.ts`）覆盖 6 类模板且全绿；`feature-design` 不计入基线必齐 5 类分母且批量默认排除；
2. Verifier 单测覆盖：`feature_design` 下未落地拟新增符号/反引号路径归为 `proposed_design` 豁免阻断、代码真实创建后优先转正为 `file_exists`/`text_match`/`exact_contract`、越权/`path_escape` 仍硬阻断；
3. `RevisionService` 手工直编 / Chat 采纳自动继承血缘与 `ProposedItems` 且不误报 `file_not_found`；
4. `PublishService` 对 `proposed_design` 不生成死链且导出 `doc_kind: "proposal"`；`pkg/drift/code_drift.go` 双循环零误报；
5. 全仓 `make lint-arch`、`make lint`、`TEST_DB_DSN=... make test`、`cd frontend && npm test` 与 `CGO_ENABLED=0 make build-all && make clean-bin` 全部零警告通过。
