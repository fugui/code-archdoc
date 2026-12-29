# M19 作战卡：Agent-First 文档生成、单常驻 OpenCode 托管与 Code IR 精简（ADR-15）

- **关联 ADR**：[`ADR-15`](../05-adr/15-agent-first-generation-and-ir-simplification.md)（`Accepted`，Clean-Slate 一次性重构）
- **上游规范**：[`01-feature-matrix.md`](../01-features/01-feature-matrix.md) (`F-39` / `SC-26`)、[`02-extraction-and-generation-engine.md`](../02-design/02-extraction-and-generation-engine.md) (v2.0.0)、[`03-doctype-drift-and-publishing.md`](../02-design/03-doctype-drift-and-publishing.md) (v2.0.0)、[`05-database-schema.md`](../02-design/05-database-schema.md) (v2.0.0)、[`01-http-api-contract.md`](../03-api/01-http-api-contract.md) (v2.0.0)、[`02-data-model-and-dto-contract.md`](../03-api/02-data-model-and-dto-contract.md) (v2.0.0)
- **日期**：2026-12-29
- **单步交付纪律**：按 **Wave A (A1→A4) → Wave B (B1→B3) → Wave C (C1→C2)** 逐子步 TDD（Red → Green → Refactor），每子步完成后独立执行自检、测试、门禁、`git status`/`git diff` 核查并按 Conventional Commits 中文提交与推送。

---

## 1. Wave A：底座与规范（纯 Go `CGO_ENABLED=0`）

### A1：`DocType` 蓝图 v2 与 5 个内置模板（含双模编译器往返与 v1→v2 升级）
- **改动范围**：`pkg/doctype/`（`schema.go`、`registry.go`、`seed.go`、内置 5 个 `builtin/*` v2 模板、单测）、`frontend/src/utils/docTypeBlueprint.ts` 及 `docTypeBlueprint.test.ts`（或同步在 A1/C1 对齐）。
- **核心要求**：
  1. `meta.json` 声明 `schema_version: 2`，彻底移除 `ir_facets`、`repo_ir_facets`、`context_inputs`、`token_budget`、`enable_source_tools`、`max_tool_rounds`；槽位将 `instruction_hint` 升级为 `instruction`，新增 `acceptance_criteria` 与 `focus_globs`（拒绝绝对路径与 `..`）；
  2. `verify_policy` 移除/忽略 `block_on_secret_leak: false`；
  3. 5 个内置模板全量切换 v2；`seed.go` 检测到已有内置目录为 v1 时，先备份原目录再原子升级至 v2，已为 v2 的目录保持幂等不覆盖；
  4. 提供 Go 与前端蓝图 v2 双模编译往返单测（含非法 `focus_globs`、重复 `slot_id`、缺失必填字段等边界校验）。
- **验收标准 (AC-A1)**：
  - `go test -v ./pkg/doctype/...` 全绿（覆盖 v2 Schema 校验、ExtraFields 保留、v1→v2 备份升级、幂等重试、聚合哈希）；
  - `node --test` 蓝图 v2 双模编译与 DSL 往返单测 100% 通过。

### A2：纯 Go `pkg/repomap/`（含 `extractor_proto.go` 复用与轻量跨模块边界）
- **改动范围**：新增 `pkg/repomap/`（`types.go`、`builder.go`、`proto.go`、`modules.go`、`boundary.go`、`repomap_test.go`），复用/迁移纯 Go Proto 解析器与 Monorepo 模块发现规则；在 `services/snapshot_service.go` 预备子模块无 `.git` 只读视图导出接口（或在 B2 串联）。
- **核心要求**：
  1. 严格零 `models`/`services`/`handlers`/`gorm`/`gin` 与零 CGO 依赖；
  2. `BuildRepoMap` 接收已过滤文件清单与受限只读 `FileReader`，产出目录层级汇总、LOC、语言分布、跳过统计、入口/构建标记文件；
  3. 复用纯 Go `.proto` AST 解析器并**补强指纹精度**：Service 指纹纳入全部有序 RPC 指纹（防 RPC 改名漏检），Message 指纹纳入 `Repeated`/`Optional`/`Oneof` 属性（防单值改 `repeated` 漏检），解析失败记录诊断且不报精确已验证；
  4. 轻量跨模块边界解析构建清单（`CMakeLists.txt`/`go.mod`/`pom.xml`/`BUILD`）+ `.proto` `import` + 路径边界，输出与仓库授权范围取交集的 `scope="repo"` 白名单。
- **验收标准 (AC-A2)**：
  - `CGO_ENABLED=0 go test -v ./pkg/repomap/...` 全绿；
  - 回归单测明确验证 RPC 改名、字段单值改 `repeated`、`oneof` 变更触发指纹变化，以及解析错误输出诊断；
  - `make lint-arch` 零违规。

### A3：四级证据 `pkg/verifier/`（Gate 1~4 含不可关闭全通道凭据阻断）
- **改动范围**：`pkg/verifier/`（`types.go`、`evidence.go`、`symbol_gate.go`、`verifier.go`、`secret_stream.go`、`verifier_test.go`）。
- **核心要求**：
  1. 建立四级证据模型：`exact_contract`（纯 Go Proto AST，含诊断时降级不报精确）、`text_match`（指定文件与 1-based 闭区间文本命中，计算归一化 `snippet_hash` + `snippet_hash_algo="sha256_lf_v1"`）、`file_exists`、`unverified`（缺失/多处歧义/不可读，绝不自动改成首个命中）；
  2. 服务端经 `SafeJoin` + `EvalSymlinks` 核验范围，未授权 `scope="repo"` 越权引用恒判 `error` 阻断；普通未验证沿用 `strict_symbol_check` 策略；已声明外部术语单独标 `warning`；
  3. Gate 2 校验必填槽位与 `min_chars`，透传 `acceptance_criteria`；Gate 3 校验 Mermaid；
  4. **Gate 4 凭据拦截强制不可关闭**：移除/忽略 `block_on_secret_leak: false`，并新增流式滑动窗口扫描器（`StreamSecretScanner`）支持跨 SSE 分片检测明文凭据。
- **验收标准 (AC-A3)**：
  - `CGO_ENABLED=0 go test -v ./pkg/verifier/...` 全绿；
  - 覆盖四级证据判定、`snippet_hash` CRLF/LF 归一化、越权阻断、模板设置 `block_on_secret_leak: false` 仍硬阻断、以及跨 SSE 分片拼接凭据命中阻断。

### A4：无 AST `pkg/drift/`（`git diff -U0` + `snippet_hash` + 规范漂移）
- **改动范围**：`pkg/drift/`（`code_drift.go`、`spec_drift.go`、`hunk_relocator.go`、`drift_test.go`）。
- **核心要求**：
  1. 代码漂移彻底脱离 CGO `tree-sitter`：按 `git diff --name-status`（含重命名）+ `git diff -U0` 累计旧/新侧行偏移，先查映射位置再查邻域/全文件唯一对应内容；
  2. 比对归一化 `snippet_hash`：唯一重定位且原文一致时，纯行号平移判为**零漂移**；内容变更、确定删除、多处歧义或读取失败均显式标记；Proto 契约走纯 Go 结构化比对；保留 `external_contract_*` 与 `module_digest_changed` / `module_scope_changed`；
  3. 规范漂移移除 `ir_facets`/`enable_source_tools`/`max_tool_rounds` 监控，覆盖 v2 槽位增删、标题、`ownership`、`required`、`instruction`、`acceptance_criteria`、`focus_globs`、全局 Prompt 与归一化静态骨架；`min_chars` 变更输出 `min_chars_reverify`（触发重验而非盲目重写）；`locked` 章节豁免自动覆盖。
- **验收标准 (AC-A4)**：
  - `CGO_ENABLED=0 go test -v ./pkg/drift/...` 全绿；
  - 单测验证：上方插空行纯行平移零漂移、实质修改触发 `snippet_modified`、删除触发 `snippet_removed`、歧义触发 `relocation_ambiguous`、仅改 `min_chars` 输出 `min_chars_reverify`。

---

## 2. Wave B：单常驻 OpenCode 托管、编排切换与 Clean-Slate 瘦身

### B1：`pkg/agent/` 防腐层与单托管常驻 `opencode serve` 客户端
- **改动范围**：新增 `pkg/agent/`（`types.go`、`runner.go`、`slot_parser.go`）与 `pkg/agent/opencode/`（`manager.go`、`client.go`、`sse.go`、`config.go`、`opencode_test.go`）。
- **核心要求**：
  1. 定义 `AgentRunner` 接口（`Name`、`HealthCheck`、`RunDocument`、`ContinueSession`、`SendChatTurn`、`Interrupt`），严守零 DB/Gin 耦合；
  2. 单托管常驻 `opencode serve` 生命周期管理：`127.0.0.1` + 随机 `OPENCODE_SERVER_PASSWORD`（Basic Auth）+ 隔离 `XDG_*` + `0600` 只读配置（`archdoc-readonly-docgen`，禁写/Shell/外网/`.env*`）+ 递增 `instance_gen` + 定期 `/api/info` 探活与异常自拉起 + 配置变更优雅重启（`SIGTERM` + `5s` 强杀进程组）；严禁暴露 `/api/config`；
  3. 实现 `opencode v2.4.1+` 协议客户端：`POST /api/session`（正文传 `location.directory` 与 `model`）、`POST /api/session/{id}/model`、`POST /api/session/{id}/prompt`（记录 `prompt_msg_id`）、`GET /api/event` 实例级 SSE 按 `(instance_gen, sessionID, prompt_msg_id)` 严格分流、`GET /api/session/{id}/message` 仅按当前 `prompt_msg_id` 对账（防第二轮取消误取第一轮答案）、`POST /api/session/{id}/interrupt`、`DELETE /api/session/{id}`；
  4. 实现同会话逐槽位/小批生成与流式 `json.Decoder` 严格键重复检测（拒绝重复 `slot_id`，忽略未知/`locked` 槽位）；
  5. 实现默认 `2h (7200s)` 总时长硬上限与 `20m (1200s)` 无进展看门狗，以及按 `(run_attempt_id, step_key)` 去重的用量归集（严禁双计）。
- **验收标准 (AC-B1)**：
  - `CGO_ENABLED=0 go test -v ./pkg/agent/...` 全绿（基于 `httptest` 模拟 `opencode serve` HTTP + SSE 端点，覆盖多目录会话、切模、取消后对账不误取旧轮、重复 `slot_id` 拒收、总超时/无进展看门狗触发 `/interrupt`、用量去重、断线重连与优雅重启）；
  - `make lint-arch` 零违规。

### B2：生成、增量刷新与 Canvas Studio 精修统一收归 OpenCode 并移除配额熔断
- **改动范围**：`config/`、`models/`、`services/`（`snapshot_service.go`、`generation_service.go`、`batch_generation.go`、`chat_service.go`、`revision_service.go`、`drift_service.go`、`ref_doc_refine_service.go`、`llm_config_service.go`、`reaper_service.go`）、`handlers/`、`main.go`。
- **核心要求**：
  1. `SnapshotService` 切换至 `pkg/repomap`，并实现 Monorepo 子模块无 `.git` 只读视图导出（`git archive` / 受限只读导出），移除 LLM Glossary 缓存；
  2. `GenerationOrchestrator` 与 `BatchGenerate` 统一经 `pkg/agent.AgentRunner` 执行逐槽位/小批生成、即时落盘 `GenSlotTask` 与进度更新、推送实时任务事件流（SSE + Gate 4 过滤），中断/超时保留已完成槽位；彻底移除全部业务 Token/文件/批次配额熔断（含 `ADR-11` `full` 精修按章节分块替代 `422 TOKEN_BUDGET_EXCEEDED`）；
  3. `ChatService` 收归 OpenCode，持久化 `instance_gen`/`agent_session_id`/`base_commit_sha`/`ref_docs_digest`/`prompt_msg_id`，实现同条件 Session 复用、手工直编基线对齐、以及重启/切分支/参考文档解绑/权限变更无感重建；
  4. 全通道（生成、直编、Chat 问答、SSE 流式片段、未采纳提案、参考文档保存、发布落盘）强制执行不可关闭的 Gate 4 凭据阻断；
  5. 模型配置更新联动 `opencode serve` 优雅重启；缺少 `opencode` 运行时文档浏览、手工直编、已审批发布与 `ADR-11` 参考文档精修均正常工作。
- **验收标准 (AC-B2)**：
  - 物理隔离库全量后端单测（`TEST_DB_DSN=... go test ./models/... ./services/... ./handlers/...`）全绿，覆盖 RBAC 越权（`401`/`403`）、非法入参（`400`）、全通道 Gate 4 阻断、超越旧配额阈值正常执行、同 Session 接力与无感重建、无 `opencode` 降级路径。

### B3：Clean-Slate 一次性清理废弃表与代码
- **改动范围**：删除 `models.CodeIRFacet`（`archdoc_code_ir_facets` 启动幂等 `DROP TABLE IF EXISTS`）、`ir_cache/` 相关代码、CGO `pkg/codeir/treesitter/`、`pkg/codeir/slice.go`、`pkg/opencode/` 旧 CLI 包、以及 `pkg/llm/` 中废弃的生成/预算/工具循环/Canvas 精修代码（仅保留 `ADR-11` 参考文档精修与模型探活所需极简直连客户端）；清理 `go.mod`/`go.sum` 中 `tree-sitter` 依赖。
- **验收标准 (AC-B3)**：
  - 仓库内零 `tree-sitter`、零 `archdoc_code_ir_facets`、零 `TOKEN_BUDGET_EXCEEDED`/`FILE_BUDGET_EXCEEDED`/`BATCH_TOKEN_BUDGET_EXCEEDED` 残留；
  - `CGO_ENABLED=0 make test` 与 `make lint-arch` 全部零警告通过。

---

## 3. Wave C：极简前端重构、文档退役与构建收敛

### C1：极简前端重构（DocType v2 / 生成弹窗 / 任务中心 / Canvas Studio）
- **改动范围**：`frontend/src/types/`、`frontend/src/utils/docTypeBlueprint.ts`、`frontend/src/components/DocTypeEditorDrawer.tsx`、`frontend/src/components/GenerateTaskModal.tsx`、`frontend/src/pages/TaskCenterPage.tsx`、`frontend/src/pages/CanvasStudioPage.tsx`、`frontend/src/pages/AdminLLMConfigPage.tsx` 及对应 CSS / 纯函数单测。
- **核心要求**：
  1. `DocTypeEditorDrawer` 移除 `ir_facets`/`repo_ir_facets`/`context_inputs`/`token_budget`/`enable_source_tools`/`max_tool_rounds` 与 `block_on_secret_leak` 开关，一级区域展示标题/所有权/必填/`instruction`/`acceptance_criteria`，折叠高级区展示 `slot_id`/`focus_globs`/`min_chars`；
  2. `GenerateTaskModal` 移除引擎选择器与 Token/文件预算提示；`AdminLLMConfigPage` 移除 `max_tokens_per_task`/`max_files_per_task`；
  3. `TaskCenterPage` 与 `Canvas Studio Chat` 接入实时进度/步骤/工具/槽位事件流，展示四级证据等级与 `acceptance_criteria` 审阅清单；
  4. 严格遵循双模 Theme Token（零硬编码色值）、`@code/common` 弹层规范与零 `any`。
- **验收标准 (AC-C1)**：
  - `cd frontend && npm test` 与 `make lint`（`tsc --noEmit` + `eslint` + `lint-arch` + `overlay-guard` + `select-guard`）零警告通过。

### C2：运维文档退役、`Makefile` 解除 CGO 限制与最终全量验收
- **改动范围**：退役 `docs/06-ops/02-code-ir-facets-subscription-guide.md`（归档/删除并同步更新 `docs/README.md` 与 `docs/06-ops/01-verification-and-deployment-guide.md`）；更新 `Makefile` 与 `AGENTS.md` 移除 `check-cgo` 与服务端 `CGO_ENABLED=1` 强制限制、`lint-arch` 移除旧 `tree-sitter` 特例并新增纯 Go 守卫。
- **最终总验收标准 (AC-Final)**：
  1. `TEST_DB_DSN="host=127.0.0.1 port=5432 user=postgres password=<PWD> dbname=postgres sslmode=disable" make test` 全绿；
  2. `make lint`、`make lint-arch` 零警告通过；
  3. **`CGO_ENABLED=0 make build-all`** 成功静态编译 `code-archdoc-server`、`code-archdoc-cli`、`code-archdoc-mcp` 全部 3 个入口并经 `make clean-bin` 清理二进制；
  4. 停止临时后台进程释放端口，确认 `git status` 干净并推送远端。
