# `DocType` 注册表、双维漂移雷达、发布挂载与质量度量设计

- **文档编号**：`03-doctype-drift-and-publishing.md`
- **文档版本**：v2.0.0 (采纳 ADR-15：`DocType` 蓝图 v2、无 AST 代码/规范漂移与零 CGO 评测基线)
- **编制日期**：2026-12-29
- **归属阶段**：阶段二：系统架构、领域引擎与数据模型设计 (`02-design`)
- **关联基线**：`F-03`, `F-10`, `F-11`, `F-12`, `F-25`, `F-26`, `F-30`, `F-31`, `F-32`, `F-39`, `SC-05`, `SC-07`, `SC-08`, `SC-10`, `SC-11`, `SC-17`, `SC-18`, `SC-19`, `SC-26`, `Non-Goal 7`, [`ADR-03`](../05-adr/03-evidence-anchor-and-publish-mount.md), [`ADR-04`](../05-adr/04-module-scope-discovery-and-hierarchical-docs.md), [`ADR-05`](../05-adr/05-doctype-blueprint-dual-mode-editor.md), [`ADR-15`](../05-adr/15-agent-first-generation-and-ir-simplification.md)

---

## 1. `DocType` 目录即唯一事实源注册表（`F-03`）

对标 `code-shield/tasks` 架构模式，服务端受控目录 `<data_dir>/doc_types/<slug>/` 是所有文档类型资产的**唯一真实源（SSOT）**；PostgreSQL 仅存储元数据索引（`archdoc_doc_types`）与不可变修订快照（`archdoc_doc_type_revisions`），绝不维护与目录脱离的可编辑副本。遵循 `Non-Goal 7`，`DocType` 全量采用声明式配置，严禁嵌入任何可执行脚本。

### 1.1 目录资产规范与 `slug` 白名单校验

```text
<data_dir>/doc_types/
└── <slug>/                          # 强制匹配白名单正则: ^[a-z0-9][a-z0-9_-]{1,62}$
    ├── meta.json                    # 声明式元数据、范围裁剪、槽位定义与校验策略
    ├── template.md                  # 带 <!-- slot:<slot_id> --> 标记的 Markdown 骨架模板
    ├── generation_prompt.md         # 系统级生成指令与风格约束
    └── refine_prompt.md             # (可选) Chat 局部精修附加约束指令
```

- **路径安全校验**：所有 `slug` 入参必须通过正则 `^[a-z0-9][a-z0-9_-]{1,62}$` 校验（并额外通过 `sandbox.SafeJoin(docTypesRoot, slug)` 二次确认）；包含 `../`、`/`、大写字母、空格或非白名单字符的请求直接返回 `400 Bad Request`（满足 `SC-08`）。

### 1.2 `meta.json` v2 完整 JSON Schema（ADR-15 彻底去 IR 化）

> **ADR-15 D-3 蓝图 v2 冻结约定**：顶层强制声明 `schema_version: 2`，**移除** `ir_facets`、`repo_ir_facets`、`context_inputs`；槽位 `SlotSpec` 将 `instruction_hint` 升级为 `instruction`，**移除** `ir_facets`、`token_budget`、`enable_source_tools`、`max_tool_rounds`，新增 `acceptance_criteria`（面向人工审阅人的验收清单）与 `focus_globs`（可选相对路径提示，严格拒绝绝对路径与 `..`）。`verify_policy` 移除/忽略 `block_on_secret_leak: false`（Gate 4 强制不可关闭）。

```json
{
  "$schema": "https://json-schema.org/draft/2020-12/schema",
  "title": "ArchdocDocTypeMetaV2",
  "type": "object",
  "required": ["schema_version", "name", "display_name", "is_active", "slots"],
  "additionalProperties": true,
  "properties": {
    "schema_version": { "type": "integer", "const": 2 },
    "name": {
      "type": "string",
      "pattern": "^[a-z0-9][a-z0-9_-]{1,62}$",
      "description": "必须与所在目录名 slug 严格一致"
    },
    "display_name": { "type": "string", "minLength": 1, "maxLength": 120 },
    "description": { "type": "string", "maxLength": 1000 },
    "is_active": { "type": "boolean" },
    "is_builtin": { "type": "boolean", "default": false },
    "preferred_model": { "type": "string", "maxLength": 80, "default": "" },
    "timeout_seconds": { "type": "integer", "minimum": 60, "maximum": 14400, "default": 7200 },
    "scope_profile": {
      "type": "object",
      "properties": {
        "include_globs": { "type": "array", "items": { "type": "string" } },
        "exclude_globs": { "type": "array", "items": { "type": "string" } },
        "max_depth": { "type": "integer", "minimum": 1, "maximum": 32, "default": 12 },
        "include_tests": { "type": "boolean", "default": false }
      }
    },
    "module_digest_source": {
      "type": "object",
      "properties": {
        "doc_type_slug": { "type": "string" },
        "slot_id": { "type": "string" },
        "max_chars": { "type": "integer", "minimum": 100, "maximum": 4000, "default": 600 },
        "fallback_order": { "type": "array", "items": { "type": "string" } }
      }
    },
    "slots": {
      "type": "array",
      "minItems": 1,
      "items": {
        "type": "object",
        "required": ["slot_id", "title", "ownership", "required"],
        "properties": {
          "slot_id": {
            "type": "string",
            "pattern": "^[a-z][a-z0-9_]{1,48}$",
            "description": "跨修订保持稳定的章节槽位唯一标识"
          },
          "title": { "type": "string", "minLength": 1, "maxLength": 120 },
          "ownership": { "type": "string", "enum": ["auto", "hybrid", "locked"] },
          "required": { "type": "boolean" },
          "min_chars": { "type": "integer", "minimum": 0, "default": 40 },
          "instruction": { "type": "string", "maxLength": 4000, "description": "写作指令（升级自 v1 instruction_hint）" },
          "acceptance_criteria": {
            "type": "array",
            "items": { "type": "string", "maxLength": 500 },
            "description": "面向人工审阅人的验收清单（随提案展示，不伪造自动通过）"
          },
          "focus_globs": {
            "type": "array",
            "items": { "type": "string", "maxLength": 200 },
            "description": "可选相对路径关注提示（引导 Agent 首轮关注范围，严禁绝对路径或含 ..）"
          }
        }
      }
    },
    "verify_policy": {
      "type": "object",
      "properties": {
        "strict_symbol_check": { "type": "boolean", "default": false },
        "require_mermaid": { "type": "boolean", "default": false },
        "allowed_mermaid_types": {
          "type": "array",
          "items": { "type": "string" },
          "default": ["flowchart", "graph", "sequenceDiagram", "stateDiagram-v2", "classDiagram", "erDiagram"]
        },
        "max_mermaid_nodes": { "type": "integer", "minimum": 5, "maximum": 100, "default": 35 },
        "max_mermaid_edges": { "type": "integer", "minimum": 5, "maximum": 200, "default": 60 }
      }
    }
  }
}
```

**未知扩展字段无损保留机制**：
- Go 解析 `meta.json` 时采用「强类型结构体 + `ExtraFields map[string]json.RawMessage`」双轨编解码，确保非核心扩展字段无损保留；反序列化 v1 历史资产时自动丢弃已废弃的 `ir_facets`/`repo_ir_facets`/`context_inputs`/`token_budget`/`enable_source_tools`/`max_tool_rounds` 并将 `instruction_hint` 平滑映射至 `instruction`。

### 1.3 内置 5 类 `DocType` v2 标准槽位规划与 v1→v2 升级策略

服务启动时将编译期 `//go:embed` 内置的 5 类 v2 模板释放至 `<data_dir>/doc_types/`：
- **新建目录**：目标 `<slug>/` 不存在时直接原子写入 v2 资产；
- **v1 → v2 内置模板备份升级（ADR-15 D-3）**：检测到内置模板目录已存在但 `meta.json` 缺少 `schema_version: 2`（仍为 v1）时，**先将原目录完整备份至 `<data_dir>/doc_types/.backup_v1/<slug>-<timestamp>/`，再通过临时目录 + `fsync` + 原子 `rename` 升级为 v2 内置资产**，防止已有开发/试点环境静默停留在旧模板（用户已手动升级为 v2 的目录绝不覆盖）。

| `DocType` (`slug`) | 槽位 `slot_id` | 章节标题 | 默认所有权 | 必填 | 默认 `focus_globs` |
| :--- | :--- | :--- | :---: | :---: | :--- |
| **`system-architecture`**<br>系统架构与核心链路 | `overview_boundaries` | 1. 系统定位与模块分层边界 | `auto` | ✅ | `["README*", "CMakeLists.txt", "go.mod", "pom.xml", "src/**"]` |
| | `runtime_concurrency` | 2. 运行时并发、进程/线程、锁与共享内存模型 | `auto` | ✅ | `["src/**", "internal/**", "pkg/**"]` |
| | `core_request_flows` | 3. 端到端核心业务链路与时序图 | `hybrid` | ✅ | `["handlers/**", "proto/**", "src/**", "services/**"]` |
| | `fault_tolerance_deps` | 4. 外部依赖拓扑、容错机制与故障影响面矩阵 | `auto` | ✅ | `["proto/**", "config*", "src/**"]` |
| | `adr_constraints_debt` | 5. 架构约束、关键 ADR 与已知技术债 | **`locked`** | ❌ | `["docs/**", "README*"]` |
| **`data-and-contract`**<br>数据模型与接口契约 | `service_interfaces` | 1. 对外接口契约（RPC / Proto / HTTP 签名） | `auto` | ✅ | `["proto/**", "handlers/**", "api/**"]` |
| | `data_storage_models` | 2. 核心数据实体与存储/消息模型 | `auto` | ✅ | `["models/**", "proto/**", "migrations/**", "sql/**"]` |
| | `protocol_error_codes` | 3. 协议边界、版本兼容性与错误码体系 | `auto` | ✅ | `["proto/**", "errors/**", "src/**"]` |
| | `contract_invariants` | 4. 契约演进约定与人工补充说明 | **`locked`** | ❌ | `["proto/**", "docs/**"]` |
| **`ops-and-config`**<br>配置、部署与研发上手 | `config_inventory` | 1. 脱敏配置项全量清单与环境变量映射 | `auto` | ✅ | `["config/**", "*.yaml", "*.yml", "*.toml", "*.ini"]` |
| | `deploy_topology` | 2. 部署拓扑、运行依赖与端口/资源清单 | `hybrid` | ✅ | `["Dockerfile*", "deploy/**", "Makefile", "config/**"]` |
| | `local_build_dev` | 3. 本地构建、编译开关、单测与调试指南 | `auto` | ✅ | `["Makefile", "CMakeLists.txt", "go.mod", "README*"]` |
| | `troubleshooting_logs` | 4. 关键日志、错误码与高频故障排障手册 | `hybrid` | ✅ | `["src/**", "services/**", "config/**"]` |
| **`code-walkthrough`**<br>代码导读与改码指南 | `directory_map` | 1. 仓库目录职责与核心模块地图 | `auto` | ✅ | `["README*", "cmd/**", "src/**", "pkg/**"]` |
| | `call_chain_guide` | 2. 核心请求逐跳源码导航 | `auto` | ✅ | `["handlers/**", "services/**", "src/**", "proto/**"]` |
| | `modification_recipes` | 3. 典型二次开发修改清单（新增接口/字段/配置） | `hybrid` | ✅ | `["handlers/**", "models/**", "proto/**", "Makefile"]` |
| **`agents-context`**<br>AI Coding Agent 上下文包 | `agent_module_summary` | 1. 模块边界与核心目录速览 | `auto` | ✅ | `["README*", "Makefile", "CMakeLists.txt", "go.mod"]` |
| | `agent_hard_constraints` | 2. 不可违背的架构红线与构建测试命令 | **`locked`** | ✅ | `["AGENTS.md", "Makefile", "config/**"]` |
| | `agent_change_checklist` | 3. 高频改码入口、关键符号与常见坑点 | `auto` | ✅ | `["handlers/**", "services/**", "proto/**", "src/**"]` |

### 1.4 确定性有序聚合哈希与目录 → DB 同步流水线

启动或管理写操作完成后触发 `DocTypeRegistry.SyncAll(ctx)`：
1. 扫描 `<data_dir>/doc_types/` 下所有合法 `<slug>/` 子目录；
2. 对单个 `<slug>/` 按**固定有序文件清单**计算 `aggregate_hash`：
   ```text
   ordered_files = ["meta.json", "template.md", "generation_prompt.md", "refine_prompt.md"]
   h = sha256.New()
   for name in ordered_files:
       if file exists:
           content = normalizeCRLFToLF(readFile(name))
           h.Write(name + "\x00" + sha256hex(content) + "\n")
   aggregate_hash = hex.EncodeToString(h.Sum(nil))
   ```
3. 比对 `archdoc_doc_types` 中当前 `latest_aggregate_hash`：
   - **完全一致**：不创建新修订，保持幂等（满足 `F-03` 验收指标 1 & 2）；
   - **不一致（新建或任一文件变动）**：在数据库事务内插入一条不可变 `archdoc_doc_type_revisions`（`revision_no = prev + 1`，快照保存 `meta_json`、`template_md`、`generation_prompt_md`、`refine_prompt_md`、`slots_snapshot_json` 与 `aggregate_hash`），并更新 `archdoc_doc_types.latest_revision_id` 与 `latest_aggregate_hash`。
4. **槽位稳定校验**：对比新旧修订的 `slots[]`，未修改的 `slot_id` 保持原标识不变，变更集合用于后续 `Spec Drift` 精确计算。

### 1.5 `W2` Web 在线 CRUD 安全写路径（`SC-08`）

管理员通过 Web 界面新建、克隆、修改、启停或删除 `DocType` 时，严格遵守「**先原子写目录、再重同步 DB**」单一事实源顺序：
1. **同 `slug` 写互斥锁**：进程内 `sync.Map` 维护 `slug -> *sync.Mutex`，串行化同一 `DocType` 的目录读写操作。
2. **新建/克隆重名拦截**：检查目录与 DB，若 `slug` 已存在直接返回 `409 Conflict`；自动写入合法默认骨架文件。
3. **原子落盘写回**：编辑任一资产文件时，先经 JSON Schema 与模板 `slot_id` 一致性校验，写入 `<doc_types>/<slug>/.tmp-<filename>-<uuid>` → `fsync` → 原子 `os.Rename` 覆盖目标文件，随后触发 `SyncOne(slug)` 刷新数据库索引与新 `DocTypeRevision`。
4. **引用删除保护**：执行物理删除前查询 `archdoc_documents` 是否存在 `doc_type_slug = ? AND status = 'approved'` 的已发布文档；若计数 > 0，拒绝物理删除并返回 **`409 Conflict`**（提示管理员改用「停用 `is_active = false`」替代，满足 `SC-08`）。

---

## 2. 章节所有权、人工锁定与模板升级保护（`F-10`）

### 2.1 三种章节所有权合并规则矩阵

每个文档的章节均绑定稳定 `slot_id`（存放在 `archdoc_section_evidences` 及修订快照 `sections_json` 中），支持三种所有权模式：

| 所有权模式 | 手工直编 / Chat 精修 | 整篇重新生成（新提交 / 新模板） | 漂移触发单章节增量刷新 |
| :--- | :--- | :--- | :--- |
| **`auto`**（代码托管） | 允许编辑；编辑后自动提示用户是否升级为 `hybrid` 或 `locked` | **覆盖重生成**为最新代码事实 | 若该章节受漂移影响则重生成；未受影响则**字节级不变** |
| **`hybrid`**（人机混合） | 允许编辑，保留人工补充段落 | 将旧章节中人工修改段落作为隔离参考上下文传给 L2 进行融合重生成，并标注「已融合待复核」 | 若该章节受漂移影响则融合重生成；未受影响则**字节级不变** |
| **`locked`**（人工锁定） | 仅负责人可手工直编或主动解锁后精修 | **严格豁免覆盖（字节级保留原内容）**；若检测到关联证据变化，仅附加 `needs_review_drift = true` 提示徽标 | **严格豁免覆盖（字节级不变）**，仅更新待核对提示 |

### 2.2 模板升级与「孤立章节（Orphan Sections）」保护机制

当管理员发布新的 `DocTypeRevision` 并移除了某个旧 `slot_id`（例如删除旧槽位 `legacy_notes`），而既有文档中该槽位处于 `locked`（或含人工编辑的 `hybrid`）状态时：
1. 重生成编排器在按新模板 `slots[]` 组装新修订章节后，扫描上一修订中**未出现在新模板中且 `ownership == "locked"` 或 `manually_edited == true`** 的章节；
2. 严禁丢弃此类章节！编排器将其以原 `slot_id`、`is_orphan = true` 标记挂载到文档末尾的专属区块 `## [孤立章节 - 待人工处置]`（对应数据库 `archdoc_section_evidences.is_orphan = true`）；
3. Canvas Studio 在画布底部高亮展示「孤立章节待处置区」，提供负责人三种显式动作：**① 复制/合并内容到其他有效章节、② 保留为自定义锁定章节、③ 确认人工删除**（满足 `F-10` 验收指标 2）。

---

## 3. 定稿发布、`publish_dir` 原子落盘、撤回与导出（`F-11`、[`ADR-03`](../05-adr/03-evidence-anchor-and-publish-mount.md)）

### 3.1 发布前强制门禁与渲染管线

负责人对草稿触发 `POST /api/documents/:id/publish` 时，服务端依次执行：
1. **Verifier 硬门禁复查**：验证目标修订的 `VerifierReport.CanApprove == true`（`blocker_count == 0`，即零明文凭据泄漏且无阻断性错误）；未通过直接返回 `422 Unprocessable Entity`（满足 `SC-04`）。
2. **YAML Frontmatter 注入（对齐 `D-02`）**：由 `pkg/publisher.RenderMarkdown` 在文档顶部写入标准 YAML Frontmatter（`title`、`repo`、`subdir`、`doc_type`、`doc_type_name`、`doc_type_revision`、`doc_id`、`revision_no`、`ref_name`、`commit_sha`、`published_at`、`published_by`、`source_module: "archdoc"`）。
3. **证据锚点转平台深链（对齐 `D-03`）**：将所有已验证的证据引用统一渲染为可点击 Markdown 链接：
   `[src/order/order_service.cpp:142-188](/archdoc/docs/<doc_id>/evidence?commit=<commit_sha>&file=src%2Forder%2Forder_service.cpp&symbol=order%3A%3AOrderService%3A%3APay&lines=142-188)`。
4. **跨文档相对链接校验器**：扫描文中指向同仓其他 `DocType` 的相对链接（如 `./data-and-contract.md`），若目标 `DocType` 尚未发布，自动降级为纯文本引用并附注「（尚未发布）」，杜绝 `code-bench` 中产生死链。

### 3.2 `publish_dir` 原子落盘与双向撤回流程（`SC-07`、`SC-10`）

- **原子落盘（Publish / Re-publish）**：
  1. 获取目标仓库发布路径互斥锁；
  2. 将渲染后的完整字节流写入 `<publish_dir>/.staging/tmp-<uuid>.md`，调用 `file.Sync()`；
  3. 确保目标目录 `<publish_dir>/<repo_slug>/[sub/<subdir>/]` 存在，执行同盘原子 `os.Rename(stagingPath, targetPath)`；
  4. 若历史 `published_rel_path` 非空且与新路径不同（仓库曾改名），删除旧路径文件；
  5. 原子重建该仓库 `README.md` 与根级 `<publish_dir>/README.md` 索引；
  6. 在 DB 事务中将 `archdoc_documents.status` 更新为 `approved`、回写 `published_revision_id`、`published_rel_path`、`published_at` 与 `published_by`。
- **一键撤回（Unpublish）**：
  1. 持锁删除 `<publish_dir>/<published_rel_path>`；
  2. 重建该范围的 `README.md`（若该范围下已无任何已发布文档，则删除 `README.md` 并自底向上删除空目录，确保 `code-bench` 侧边栏干净无残留）；
  3. DB 事务将文档 `status` 退回 `draft`、清空 `published_revision_id` 与 `published_rel_path`，记录 `commonAudit` 审计日志（满足 `SC-10`）。

### 3.3 单篇 Markdown 与多文档 ZIP 打包导出

- **单篇导出**：直接流式返回带 Frontmatter 的 Markdown 文件（`Content-Disposition: attachment; filename="<repo>-<doctype>.md"`）；普通用户仅允许下载 `status == "approved"` 的文档。
- **多文档 ZIP 导出**：支持按仓库/筛选集打包下载；服务端在内存中流式构建 ZIP，包含顶部 `INDEX.md`（目录索引与相对链接）及全部所选已发布文档。每个 ZIP 条目名强制经 `SanitizeZipEntryPath` 校验（禁止绝对路径、`..` 与控制字符），彻底防 Zip-Slip（满足 `F-11` 验收指标 3）。

---

## 4. 远端变更巡检与章节级双维漂移雷达（`F-25`、`F-12`）

### 4.1 远端变更巡检调度器（`F-25`，`W2`）

- **巡检对象收敛**：仅查询存在至少 1 篇 `status == "approved"` 已发布文档的活跃仓库（`repositories.is_active = true`），避免对未纳入文档治理的仓库浪费资源。
- **轻量 `git ls-remote` 协议**：后台 Ticker 按可配置周期（`drift.poll_interval_minutes`，默认 **15 分钟**）触发一轮巡检，工作池受限于独立有界并发信号量（默认并发 `4`，与交互任务隔离互不影响）。每个仓库仅调用 `gitsync.LsRemoteHead(ctx, repo.URL, repo.Branch)`（超时 20 秒，**零对象克隆**）。
- **指数退避自愈**：在 `archdoc_repo_remote_heads` 表中维护 `consecutive_failures` 与 `next_retry_at`。某仓库远端不可达或 SSH 超时时，退避间隔按 `15m -> 30m -> 1h -> 2h -> 4h`（上限 6 小时）指数增长，绝不阻塞同批次其他健康仓库巡检（满足 `F-25` 验收指标 2）。

### 4.2 章节级无 AST `Code Drift` 重定位算法（`F-12`、`SC-07`、`SC-11`、`ADR-15` D-5）

当 `F-25` 发现某仓库 `remote_head_sha != last_checked_sha` 且与某篇已发布文档的 `published_commit_sha` 不一致时，触发**零 CGO、无 AST 依赖**的章节级代码漂移定位：

```text
Algorithm DetectCodeDrift(doc, publishedCommitSHA, remoteHeadSHA):
  1. 快速路径：若 publishedCommitSHA == remoteHeadSHA -> 返回 无 Code Drift。
  2. 文件变更初筛：
     - 使用 git diff --name-status -M 识别新增(A)、修改(M)、删除(D)与重命名(R，同时追踪 old_path 与 new_path)；
     - 缺提交或读取失败时，保守标记 drift_precision="repo_level" 待人工复核。
  3. 逐章节逐锚点精确判定：
     for each section in doc.PublishedSections:
       for each anchor in section.Evidences:
         cf, touched = changedMap[anchor.FilePath]
         if !touched:
           continue   // 未触及该证据文件 -> 零开销跳过
         if cf.Status == "D":
           mark(section, anchor, reason="file_removed")
         else if anchor.EvidenceLevel == "exact_contract" (Proto 契约):
           // 纯 Go Proto AST 结构化比对（含 Service 有序 RPC 指纹与 Message 字段属性指纹）
           compareProtoContract(oldCommit, newCommit, cf.NewPath, anchor)
         else if anchor.EvidenceLevel == "file_exists" || anchor.LineStart == 0:
           // 仅有文件级证据时按文件级提示复核
           mark(section, anchor, reason="file_modified")
         else (文本锚点，含 LineStart..LineEnd 与归一化 snippet_hash):
           // 1) 解析 git diff -U0 <old> <new> -- <path> 累计旧/新侧行号偏移 (Hunk Offset)
           // 2) 计算锚点映射后的新行区间 [mappedStart..mappedEnd]
           // 3) 优先检查映射位置原文 snippet_hash（统一 CRLF->LF，保留缩进与空行）：
           //    - 完全一致 -> 判为「纯行号移动、零漂移」！
           // 4) 若映射位置未命中或落入变更窗口，在邻域(±20行)及全文件查找唯一匹配原文：
           //    - 唯一命中且 snippet_hash 一致 -> 判为零漂移；
           //    - 内容变更 -> 标 reason="snippet_modified"；
           //    - 确定删除 -> 标 reason="snippet_removed"；
           //    - 多处歧义或读取失败 -> 标 reason="relocation_ambiguous" 保守提示待复核。
  4. 合并外部契约漂移（scope="repo"）与模块摘要/范围漂移（module_digest_changed / module_scope_changed）。
  5. 落库 archdoc_document_drifts (drift_type="code", affected_slots_json, remote_head_sha)。
```

> **精准满足 `SC-11` 与 `SC-26`**：在目标证据上方插入空行或无关函数时，经 `git diff -U0` 行偏移映射与 `snippet_hash` 核对后，原文未变则判为**零漂移**；仅当引用范围内容实质变更、删除或无法唯一重定位时才标记 `Code Drift`。

### 4.3 槽位级 `Spec Drift` 定位算法（`F-12`、`F-32`、`SC-08`、`SC-19`、`ADR-15` D-5）

每轮巡检周期（及管理员更新 `DocType` 完成目录同步后立即异步触发），对所有绑定该 `doc_type_slug` 的已发布文档执行零网络开销的 `Spec Drift` 比对：

1. 比对 `PublishedRevision.DocTypeRevisionID` 与 `docType.LatestRevisionID`：相等则 `Spec Drift = 0`。
2. 不等时，加载两份不可变 `DocTypeRevision` 的 v2 `slots_snapshot_json`、`prompt_hash`（由 `generation_prompt.md` + `refine_prompt.md` 计算）与 `template_md`：
   - **保留模板静态骨架归一化 (`normalizeTemplateStaticSkeleton(templateMD, slots)`)**：剥离 `<!-- slot:<id> -->` 与紧邻的 `##~####` 绑定标题行，仅当剩余静态骨架或 `prompt_hash` 变更时判定 `globalPromptChanged = true`（影响所有相关非锁定槽位）；
   - **按 `slot_id` 集合差运算（移除 `ir_facets`/`enable_source_tools`/`max_tool_rounds` 监控）**：
     - `added_slots[]`（`reason = "slot_added"`）：新修订新增槽位；
     - `removed_slots[]`（`reason = "slot_removed"`）：新修订移除槽位（锁定章节转孤立章节）；
     - `modified_slots[]`：
       - **实质规格变更（`reason = "slot_modified"`）**：`title`、`ownership`、`required`、`instruction`、`acceptance_criteria`、`focus_globs` 任一变化；
       - **仅 `min_chars` 变更（`reason = "min_chars_reverify"`）**：不盲目触发整章重写，仅标记触发重验（若当前正文已满足新阈值则无需重写）；
       - **全局指令/静态骨架变更（`reason = "prompt_changed"`）**：槽位自身实质规格未变但 `globalPromptChanged == true` 且 `ownership != "locked"`（`locked` 章节仅提示复核，绝不自动覆盖）。
3. 写入 `archdoc_document_drifts`（`drift_type = "spec"`），驱动增量刷新或重验。

### 4.4 单篇文档章节级增量刷新编排

用户在漂移雷达点击「增量刷新受影响章节」时：
1. 取该文档 `Code Drift` 与 `Spec Drift` 受影响 `slot_id` 的并集 `TargetSlotIDs`；
2. 过滤掉其中 `ownership == "locked"` 的槽位（保持原字节不变，仅标记待人工核对）；
3. 若存在 `Code Drift`，执行 `gitsync.Sync` + `EnsureSnapshotIR`（更新至最新 `commit_sha`）；
4. 仅针对 `TargetSlotIDs \ LockedSlots` 创建 `archdoc_gen_slot_tasks` 并发起 L2 局部生成；
5. 将新生成的章节与旧修订中**未受影响的章节（字节级原样拷贝）**、**`locked` 章节（字节级保留）** 及必要的 **孤立章节** 合并，重跑 Verifier 并产出新的不可变 `Revision`（满足 `SC-11`）。

---

## 5. 生成质量评测基线与度量闭环（`F-26`）

### 5.1 Golden Sample 标准样例与自动化回归评测（`W1` 落地）

在仓库内建立标准化评测资产目录 `testdata/golden/`（不打入生产二进制）：

```text
testdata/golden/
├── fixtures/                         # 脱敏后的代表性 C/C++/Proto/Java/Python 夹具仓库（或子模块快照）
│   ├── cpp_order_service/            # 含 .proto/CROS、多线程锁、错误码、third_party/、*.pb.cc、模拟密钥
│   └── ...
├── samples/                          # 资深架构师针对 5 类内置 DocType 人工编写的标准文档
│   ├── system-architecture.golden.md
│   ├── data-and-contract.golden.md
│   ├── ops-and-config.golden.md
│   ├── code-walkthrough.golden.md
│   └── agents-context.golden.md
└── expectations/                     # 每个夹具的人工标注真值清单 (ground_truth.json)
    └── cpp_order_service.truth.json  # 标注预期符号、.proto RPC、并发原语、应过滤噪音与应脱敏密钥
```

**自动化回归评测脚本（`make eval-baseline`，纯 Go `CGO_ENABLED=0`）**：
- **纯 Go 轻量底座评测（零 CGO、零 LLM，纳入 CI）**：对 `fixtures/` 运行 `pkg/repomap`（含强化指纹的 `.proto` AST）、四级证据 `pkg/verifier`（含不可关闭 Gate 4 凭据阻断）与无 AST `pkg/drift` 回归断言。
- **端到端槽位与门禁评测**：校验 5 类内置 v2 `DocType` 的必填槽位覆盖率严格为 **100%**、Verifier 零阻断错误、以及与 Golden Sample 的结构化章节覆盖重合度。

### 5.2 在线质量度量指标模型（`W2` 落地）

所有指标持久化于 `archdoc_quality_metrics` 并结合 `archdoc_llm_usage_logs` 聚合，**全部支持按 `(doc_type_slug, doc_type_revision_id)` 纵向对比**，量化评估每次模板/Prompt 调优的真实收益：

| 指标名称 | 采集时机 | 精确计算公式 |
| :--- | :--- | :--- |
| **草稿→定稿章节级修改比例 (`edit_diff_ratio`)** | 文档首次审批发布（`draft -> approved`）时计算 | 基于首版 AI 生成修订（`source = 'ai_generate'`）与审批定稿修订的逐章节字符级编辑距离（Levenshtein / 行级 Myers Diff）：`changed_chars / max(draft_chars, approved_chars, 1)`，同时记录每个 `slot_id` 的分项修改率 |
| **Chat 修订采纳率 (`chat_accept_rate`)** | 每次 Chat Diff 被 `Accept` 或 `Reject` / 过期时更新 | `accepted_proposals / total_proposals`（按 `doc_type_revision_id` 聚合） |
| **Verifier 首次拦截率 (`verifier_block_rate`)** | 每次 AI 生成完成执行 Verifier 时记录 | `blocked_or_error_runs / total_ai_runs`（拆分符号未验证、Mermaid 错误、凭据拦截三类明细） |
| **必填槽位完备度 (`slot_coverage_rate`)** | 每次 Verifier 校验记录 | `completed_required_slots / total_required_slots` |
| **单篇平均 Token 成本 (`avg_tokens_per_doc`)** | 关联 `archdoc_llm_usage_logs` 聚合 | `SUM(prompt_tokens + completion_tokens) / COUNT(DISTINCT document_id)`，并附带 `avg_cache_hit_ratio = SUM(cached_prompt_tokens) / SUM(prompt_tokens)` |

---

## 6. ADR-04 声明式汇总配置、双源漂移合并与层级导航发布扩展

### 6.1 `meta.json` v2 范围感知汇总配置（ADR-15 精简）

在 `meta.json` v2 顶层**移除**已废弃的 `context_inputs` 与 `repo_ir_facets`，仅保留声明式 `module_digest_source`（`{ "doc_type_slug", "slot_id", "max_chars", "fallback_order" }`）及 `scope_profile`：整仓模式存在活跃子模块时自动消费 `module_digests`（已审批优先 → 授权草稿 → 入口/契约简述兜底）。

### 6.2 外部契约漂移与模块摘要双源合并漂移

1. **外部契约漂移（`scope = "repo"` 锚点）**：`pkg/drift.DetectCodeDrift` 对 `scope == "repo"` 的锚点直接以 `file_path` 作为仓库相对路径匹配 `ChangedFiles`，命中删除/重命名/符号消失记 `external_contract_removed`，修改记 `external_contract_modified`；优先级严格低于模块内原因（`file_removed_or_renamed > symbol_removed > symbol_modified > file_modified > external_contract_removed > external_contract_modified`）。
2. **层级模块摘要漂移（`symbol_kind = "module_doc"` 锚点）**：
   - 模块文档发布/撤回或模块索引变化时，`DriftOrchestrator` 重算同仓整仓文档（`subdirectory == ""`）的 `module_doc` 锚点指纹变化（`module_digest_changed`）与模块增删变化（`module_scope_changed`）；
   - 与 Git Diff 产生的 `DriftTypeCode` 槽位**按槽位合并写入**，`EvaluateRepoCodeDrift` 与 `OnDocumentPublished`/`OnRepoModulesChanged` 互不覆盖。

### 6.3 层级发布导航与 Frontmatter 扩展

- **Frontmatter 追加通用键**：整仓文档写入 `scope_type: "repo"`；模块文档写入 `scope_type: "module"`、`module: "<subdir>"`、`parent_doc: "<relative_path>"`（根据 `sanitized_subdir` 段数 `N` 动态拼接 `N+1` 个 `../` + `<doc_type>.md`）。
- **整仓文末自动追加 `## 模块导航`**：由 `pkg/publisher` 确定性渲染同仓全部已发布模块文档的相对链接（`./sub/<sanitized_subdir>/<doc_type>.md`）与短提交徽标。
- **两级仓库 `README.md`**：仓库根目录 `README.md` 分为 `## 整仓文档` 与 `## 模块文档`（按模块分组）两级导航结构。

---

## 7. ADR-05 / ADR-15 蓝图 v2 双模融合编解码架构（`F-32`、`F-39`）

在不改变服务端 `<data_dir>/doc_types/<slug>/` 四文件 SSOT 与 `ExtraFields` 双轨编解码的前提下，前端纯函数模块 `frontend/src/utils/docTypeBlueprint.ts` 升级为 **蓝图 v2** 编解码：

1. **`DocBlueprint` 双向幂等转换**：
   - `decompileToBlueprint(templateMD, slots)` 与 `compileFromBlueprint(blueprint)` 沿用自由排版无损往返规则，100% 同步 `slots[]` 顺序、章节标题与 `<!-- slot:<slot_id> -->` 标记；
   - 编辑器一级区域仅展示**标题、所有权、是否必填、写作指令（`instruction`）与审阅清单（`acceptance_criteria`）**；`slot_id`、`focus_globs`、`min_chars` 收纳进折叠高级区；彻底移除 `ir_facets`/`repo_ir_facets`/`context_inputs`/`token_budget`/`enable_source_tools`/`max_tool_rounds` 配置项。
2. **参数化源码 `Blueprint Source DSL v2`**：
   - 以标准 Markdown 承载静态骨架与 `## 章节标题`，以 ```` ```slot <slot_id> ```` 围栏块内联声明 `ownership`、`required`、`min_chars`、`focus_globs`、`instruction`（支持多行 `|` 块）与 `acceptance_criteria`（支持 YAML 风格列表项 `- ...`）；
   - 严格校验未知键、越界值、非法 `focus_globs`（含 `/` 绝对路径或 `..`）与未闭合围栏，输出精确到 `line` 的 `BlueprintDiagnostic`，存在任何 `error` 时阻断视图切换与保存。

---

## 8. ADR-16 第 6 个内置模板 `feature-design`、发布防死链与 Drift 豁免（`M20`）

1. **`Meta` 扩展与 `knownMetaKeys` 全栈穿透**：
   - `pkg/doctype/schema.go` 在 `Meta` 与 `knownMetaKeys` 白名单增量 3 个向后兼容字段：`default_intent_kind`（`reverse_focus` | `feature_design`）、`default_interaction_mode`（`direct` | `guided`）、`exclude_from_baseline_coverage`（`bool`）；同步穿透至 `models.DocType`、`DocTypeService.syncBundle`、`DocTypeSummaryVO` 与前端 `docTypeUtils.ts`；
   - 新增第 6 个内置 v2 模板 `feature-design`（`category: "方案设计"`、`short_name: "特性设计"`、`default_intent_kind: "feature_design"`、`default_interaction_mode: "guided"`、`exclude_from_baseline_coverage: true`、`require_mermaid: true`，5 个槽位：`background_and_goals` / `current_state_and_impact` / `design_and_contracts` / `risks_and_boundaries` / `verification_and_rollout`）；
   - 凡 `exclude_from_baseline_coverage == true` 的模板不计入基线 5 类覆盖率分母且批量生成默认排除。
2. **发布防 404 死链与 Frontmatter 1.0 `doc_kind` 映射**：
   - `PublishService`（`pkg/publisher`）在渲染源码预览深链时**跳过 `EvidenceLevel == "proposed_design" || Scope == "proposed"`** 的锚点，保留反引号文本原样，杜绝指向未落地文件的 404 死链；
   - Docs-as-Code 导出/发布 Frontmatter 1.0 时，`feature-design`（或 `intent_kind == "feature_design"`）映射为标准合法枚举 `doc_kind: "proposal"`。
3. **无 AST 代码漂移双循环豁免**：
   - `pkg/drift/code_drift.go` 在 `symbolCoveredFiles` 预扫描循环与主锚点比对循环两处统一跳过 `EvidenceLevel == "proposed_design" || Scope == "proposed"`，避免未落地契约误报 `file_removed`。
