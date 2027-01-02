# Git 沙箱、轻量 RepoMap 与 Agent-First 生成/校验引擎设计

- **文档编号**：`02-extraction-and-generation-engine.md`
- **文档版本**：v2.0.0 (采纳 ADR-15：Agent-First 纯 Go 轻量地图、单托管常驻 OpenCode、四级证据与全通道 Gate 4)
- **编制日期**：2026-12-29
- **归属阶段**：阶段二：系统架构、领域引擎与数据模型设计 (`02-design`)
- **关联基线**：`F-02`, `F-04`, `F-05`, `F-07`, `F-14`, `F-27`, `F-29`~`F-31`, `F-35`, `F-37`, `F-39`, `SC-02`, `SC-04`, `SC-06`, `SC-09`, `SC-13`, `SC-15`~`SC-18`, `SC-22`, `SC-24`, `SC-26`, `NFR-3`~`NFR-6`, [`ADR-03`](../05-adr/03-evidence-anchor-and-publish-mount.md), [`ADR-04`](../05-adr/04-module-scope-discovery-and-hierarchical-docs.md), [`ADR-10`](../05-adr/10-arch-reference-docs-and-context-injection.md), [`ADR-15`](../05-adr/15-agent-first-generation-and-ir-simplification.md)

> **ADR-15 Clean-Slate 架构演进声明**：本版本已按 [`ADR-15`](../05-adr/15-agent-first-generation-and-ir-simplification.md) 完成一次性重构冻结：彻底移除 CGO `tree-sitter`、9 大 Code IR 分片缓存（`archdoc_code_ir_facets` / `ir_cache/`）、`SliceByModule`、Native Push 生成路径与一切业务 Token/文件/批次配额熔断；文档生成、增量刷新与 Canvas Studio 精修全部收敛至**单托管常驻 `opencode serve`**（`pkg/agent/`）；[`ADR-11`](../05-adr/11-ref-doc-refine-studio.md) 无仓参考文档精修与模型连通性探活保留极简直连客户端。

---

## 1. Git 沙箱、路径逃逸防护与三层降噪（`F-02`）

### 1.1 沙箱目录布局与路径边界防护（`SC-06`）

所有代码仓克隆工作区统一落盘于 `<data_dir>/sandbox_dir/repo_<repo_id>/`（按 `repo_id` 复用同一份 `.git` 本地副本，Monorepo 不同 `subdir` 共享该仓库的 `.git` 克隆，但分析与源码预览的逻辑根目录严格收敛至 `<repo_root>/<clean_subdir>`）。

```go
package sandbox

// NormalizeSubdir 规范化 Monorepo 子目录参数（入口参数校验，非法返回 ErrInvalidSubdir -> HTTP 400）
// 规则：
// 1. 禁止空字节 \x00、反斜杠 \、绝对路径前缀 /、以及任何 ".." 路径段；
// 2. 去除首尾空白与多余斜杠，"." 归一化为 ""（代表整仓根）。
func NormalizeSubdir(raw string) (string, error)

// SafeJoin 将用户或模型提供的相对路径安全解析至沙箱根内（越界返回 ErrPathEscape -> HTTP 403）
// 防护三步曲：
// 1. filepath.Clean(filepath.Join(sandboxRoot, relPath))
// 2. filepath.Rel(sandboxRoot, candidate)：拒绝 rel == ".." 或 strings.HasPrefix(rel, "../") 或 filepath.IsAbs(rel)
// 3. filepath.EvalSymlinks 实路径校验：解析 sandboxRoot 与目标文件（或最近存在父目录）的真实物理路径，
//    再次执行 filepath.Rel(realRoot, realTarget)，彻底阻断仓库内恶意符号链接指向 /etc/passwd 等沙箱外文件！
func SafeJoin(sandboxRoot, relPath string) (string, error)
```

> **符号链接防逃逸、只读视图隔离与共享 `code-shield` 缓存模式（ADR-15 `P0-1`）**：
> 1. 遍历代码仓文件树与提供源码证据预览时，**禁止跟随指向沙箱外的符号链接**；发现外部符号链接记录为警告并跳过，源码预览接口直接返回 `403 Forbidden`（满足 `SC-06` 与 NFR-3）。
> 2. **Monorepo 与共享模式统一只读视图隔离**：由于 `opencode v2.4.1+` `file-access.ts` 将同一 Git 仓工作树内的兄弟子模块视为内部路径，独立整仓模式可直接复用受管只读工作树快照；**子模块模式（`subdir != ""`）**及**共享 `storage.codes_dir` 模式（整仓与子模块）**均由 `SnapshotService` 基于固定提交通过 `git archive <sha> [-- <subdir>]` 导出**不含顶层 `.git` 与 `.env*` 的 `0440` 纯只读目录** `<data_dir>/sandbox_views/v2_repo_<id>_<sha12>_(root|<subdir_hash>)/`，将其作为 `POST /api/session` 的 `location.directory`，利用无 `.git` 自然收敛 OpenCode 原生工具边界，彻底阻断兄弟子模块串读、工作树竞态与路径漂移。
> 3. **复用 `code-shield` 共享 `codes_dir`（可选配置）**：同机同用户部署时，配置 `storage.codes_dir` 指向 `code-shield` 的 `codes` 目录即可复用克隆对象库并消除重复 clone；`storage.shared_write_enabled` 默认 `true`，通过 `gitsync.FetchBranchToRef` 将最新提交拉取至私有 `refs/archdoc/heads/*`（本地缺失时自动执行完整 `git clone --no-checkout`），**绝不修改 `code-shield` 工作树、index 或 `refs/remotes/origin/*`**。共享模式下 `git archive`、`ShowFileAtCommit`、`DiffNameStatus` 等秒级操作使用「进程内 `RWMutex` + 跨进程 `flock`」两层共享读锁（`LockShared`），**严禁包裹 OpenCode 执行期，严禁在 `git archive` 失败时降级拷贝工作树，也严禁 `SourcePreviewService` 回退读取物理工作树**。纯文档仓（`DocRepoService`）仍独立存放在 `<data_dir>/sandbox_dir`。

### 1.2 三层降噪规则引擎（`F-02`、`SC-09`）

在进入 L1 解析之前，文件发现器（`pkg/sandbox.FileWalker`）按严格优先级叠加三层过滤规则：

| 优先级（从低到高） | 规则来源 | 典型过滤策略 | 可覆盖性 |
| :---: | :--- | :--- | :--- |
| **Layer 1（兜底默认）** | 系统内置默认黑名单 | • 版本控制与 IDE：`.git/`、`.svn/`、`.idea/`、`.vscode/`<br>• 三方依赖：`third_party/`、`3rdparty/`、`vendor/`、`node_modules/`、`Pods/`、`target/`、`build/`、`dist/`、`__pycache__/`<br>• 自动生成代码：`*.pb.cc`、`*.pb.h`、`*.pb.go`、`*_pb2.py`、`*.generated.*`、`*.min.js`、`*.min.css`<br>• 二进制与超大文件：ELF/PE/图片/归档后缀、检测前 512 字节含 `\x00` 的二进制文件、单文件体积 > `max_file_bytes`（默认 1 MB） | 可被 Layer 2 显式 `!pattern` 局部放行（二进制与 `.git/` 硬保护除外） |
| **Layer 2（仓库级）** | 仓库根目录 `.archdocignore` | 兼容 `.gitignore` 语法（通配符、目录斜杠、`!` 取反），由代码仓负责人自定义排除特定测试夹具、压测脚本或遗留目录 | 覆盖 Layer 1 |
| **Layer 3（文档类型级）** | `DocType` 的 `meta.json` `scope_profile` | 声明式 `include_globs`、`exclude_globs`、`max_depth`、`include_tests`（如 `data-and-contract` 聚焦 `*.proto`/`**/model/**`/`**/controller/**`） | 仅作用于 L2 上下文裁剪与按需抽取，不污染仓库级完整 Code IR 缓存 |

> **关键设计区分**：L1 抽取写入快照缓存时仅应用 **Layer 1 + Layer 2**，保证同一快照的 Code IR 对所有 `DocType` 通用完备；**Layer 3 (`scope_profile`)** 在读取 Code IR 为特定 `DocType` 装配 L2 上下文时生效，从而完美实现「Extract Once, Render Many」（`SC-02`）。

---

## 2. 纯 Go 轻量仓库地图、Proto 精确契约与跨模块边界（`F-04`、`F-39`、[`ADR-15`](../05-adr/15-agent-first-generation-and-ir-simplification.md) D-1）

> **零 CGO 静态构建**：彻底删除 `pkg/codeir/treesitter/`、`pkg/codeir/slice.go`、9 大分片存储与 `archdoc_code_ir_facets` / `ir_cache/`。服务端、CLI 与 MCP 三入口全部支持 `CGO_ENABLED=0 make build-all`。

### 2.1 纯领域包 `pkg/repomap/` 与 `RepoMap` 数据模型

`pkg/repomap/` 严格零 `models`/`services`/`handlers`/`gorm`/`gin` 依赖，接收服务层经 `sandbox.FileWalker` 过滤后的文件清单与受限只读 `FileReader` 接口，输出确定性轻量 `RepoMap`：

```go
package repomap

type RepoMap struct {
    ScopePath           string               `json:"scope_path"`           // "" 或规范化 subdir
    TotalFiles          int                  `json:"total_files"`
    TotalLOC            int                  `json:"total_loc"`
    SkippedFiles        int                  `json:"skipped_files"`
    SkippedNoiseSummary map[string]int       `json:"skipped_noise_summary,omitempty"`
    LanguageStats       map[string]LangStat  `json:"language_stats"`
    Directories         []DirSummary         `json:"directories"`          // 目录层级汇总、文件数、LOC、语言分布与入口/构建标记
    EntryMarkers        []string             `json:"entry_markers"`        // CMakeLists.txt / go.mod / pom.xml / main.* 等
    ProtoContracts      []ProtoFileContract  `json:"proto_contracts"`      // 纯 Go Proto AST 精确契约
    CrossModuleBoundary *CrossModuleBoundary `json:"cross_module_boundary,omitempty"` // 轻量跨模块依赖与授权白名单
    ParseDiagnostics    []ParseDiagnostic    `json:"parse_diagnostics,omitempty"`
}
```

### 2.2 纯 Go `.proto` 解析器复用与指纹精度补强

沿用零 CGO、100% 精确率的纯 Go Proto AST 解析器（由 `pkg/repomap/` 与 [`ADR-13`](../05-adr/13-lightweight-index-and-hybrid-retrieval.md) `pkg/indexer` 共用），并在 Wave A 强制补强两项契约指纹精度：
1. **Service 指纹**：必须纳入全部有序 RPC 签名指纹（`MethodName + RequestType + ResponseType + ClientStreaming + ServerStreaming + CrosOptions`），不再仅拼接 `len(rpcs)`，彻底杜绝 RPC 改名漏检；
2. **Message 指纹**：每个字段必须纳入 `Repeated` / `Optional` / `Oneof` 属性、字段编号、类型与名称，彻底杜绝单值字段改 `repeated` 漏检；
3. **诊断隔离**：任何 `.proto` 解析失败均记录至 `ParseDiagnostics`，在证据校验与漂移比对中不得报告为「精确契约已验证」。

### 2.3 Monorepo 一层模块发现与轻量跨模块边界（替代 `slice.go`）

1. **纯函数模块发现**：沿用 `DiscoverModules` 规则，结合 `architecture_elements`、一级目录有效文件数（默认 `>= 3`）与构建标记文件派生一层模块索引；负责人仍以 `architecture_elements` 为唯一事实源。
2. **轻量跨模块边界（纯 Go，零 `tree-sitter`）**：
   - 解析仓库内构建清单（`CMakeLists.txt` 的 `add_subdirectory`/`target_link_libraries`/`include_directories`、`go.mod`、`pom.xml`、`BUILD`/`BUILD.bazel`）与 `.proto` 的 `import` 语句，结合一级目录路径边界推导出/入候选跨模块依赖；
   - 将候选依赖与当前仓库授权范围取交集，生成 `scope="repo"` 证据与源码预览白名单（`module` 路径相对子模块，`repo` 路径相对仓根）。
3. **快照复用与术语收敛**：
   - `SnapshotService` 持有仓库级可降级读写锁 `DowngradableRWMutex` 与 `singleflight` 去重，确保同仓同提交仅执行 1 次 Git 同步与轻量 `RepoMap` 构图；
   - 取消独立的 LLM Glossary 自动生成缓存（`glossary_path` / `glossary_model` 移除），术语统一复用 `archdoc_glossary_terms` 与上位 `RefDocs`；
   - 保留 `ModuleDigests`（按同分支已审批优先 → 授权草稿 → 入口/契约简述兜底）支撑整仓汇总。

---

## 3. 单常驻托管 OpenCode 引擎（`pkg/agent/`）、会话接力与超时兜底（`F-05`、`F-14`、`F-39`、[`ADR-15`](../05-adr/15-agent-first-generation-and-ir-simplification.md) D-2）

### 3.1 防腐层 `pkg/agent/` 与单托管常驻 `opencode serve`

在 `pkg/agent/` 定义极简防腐接口 `AgentRunner`，在 `pkg/agent/opencode/` 封装 `opencode v2.4.1+` HTTP/SSE 协议细节（零 `models`/`services`/`handlers`/`gorm`/`gin` 依赖）：

```go
package agent

type AgentRunner interface {
    Name() string
    HealthCheck(ctx context.Context) HealthStatus
    RunDocument(ctx context.Context, req DocGenRequest, onEvent EventHandler) (*DocGenResult, error)
    ContinueSession(ctx context.Context, req ContinueRequest, onEvent EventHandler) (*DocGenResult, error)
    SendChatTurn(ctx context.Context, req ChatTurnRequest, onEvent EventHandler) (*ChatTurnResult, error)
    Interrupt(ctx context.Context, sessionID string) error
}
```

- **单实例生命周期托管**：
  1. `code-archdoc-server` 启动时拉起单一 `opencode serve --hostname 127.0.0.1 --port <internal_port>` 子进程，注入进程级随机 `OPENCODE_SERVER_PASSWORD`（HTTP Basic Auth）、隔离的 `XDG_CONFIG_HOME`/`XDG_DATA_HOME`/`XDG_CACHE_HOME`/`XDG_STATE_HOME` 与 `0600` 权限只读配置文件（默认 Agent `archdoc-readonly-docgen` 显式禁止 `edit`/`shell`/`webfetch`/`websearch`/`subagent`/`skill`/`browser`/`question`/`external_directory` 及 `*.env`/`*.env.*`），递增记录实例代次 `instance_gen`；
  2. 定期探测 `GET /api/info` 与 `GET /api/agent`；进程异常退出时自动拉起并递增 `instance_gen`；**严禁向前端或外部暴露端口，严禁代理透传 `GET /api/config`**（会明文返回 `apiKey`）；
  3. 管理员在后台修改模型配置或轮换 API Key 时，重写 `0600` 配置并在当前活跃任务完成后优雅重启（`SIGTERM`，超时 `5s` 强杀进程组）；服务退出时同步清理子进程与临时目录；
  4. 缺失 `opencode` 运行时，清晰返回 `ENGINE_UNAVAILABLE`，不影响文档浏览、手工直编、已审批发布与 `ADR-11` 无仓参考文档精修。

### 3.2 `opencode v2.4.1+` 协议契约、SSE 分流与 `prompt_msg_id` 精确对账（`P0-2`）

| 环节 | 协议与平台契约 |
| :--- | :--- |
| 创建会话 | `POST /api/session` 请求体传 `location.directory`（整仓快照目录或子模块无 `.git` 只读导出目录）、只读 Agent 名与 `model`；校验响应位置与目标路径一致 |
| 动态切模 | 复用既有会话且模型变化时调用 `POST /api/session/{id}/model`（HTTP 204），不依赖 `/prompt` 内传 `model` |
| 发起轮次 | 先确保实例级 `GET /api/event` SSE 订阅就绪，再发 `POST /api/session/{id}/prompt`（`{"text": "..."}`）；立即记录返回的用户消息 ID `prompt_msg_id`，并与 `(run_attempt_id, base_revision_no)` 绑定 |
| 精确对账 | SSE 事件按 `(instance_gen, sessionID, prompt_msg_id)` 分流；识别 `session.execution.succeeded` / `failed` / `interrupted`，断线或取消后调 `GET /api/session/{id}/message` **仅接受源自当前 `prompt_msg_id`（或晚于该 ID）的助手消息**，严禁盲取会话末条历史消息 |
| 中断清理 | 取消/超时/卡死立即调 `POST /api/session/{id}/interrupt` 断开上游 LLM 流；超期/失效会话调 `DELETE /api/session/{id}` 释放内存 |

### 3.3 同会话逐槽位/小批生成协议（`P0-3`）

废除单次全篇大 JSON 输出，采用**同 `sessionID` 内先探查、再按单槽位（或 1~2 槽位一小批）依次 `/prompt` 生成**：
1. 同一会话复用代码理解记忆与上游 Prompt Cache，零冷启动；
2. 每批输出立即通过流式 `json.Decoder` 逐键解析并做**严格重复键检测（拒绝重复 `slot_id`）**，严禁 `map` 静默覆盖；未知槽位与 `locked` 槽位禁止覆盖既有正文；
3. 校验通过的槽位立即落盘 `GenSlotTask` 并刷新精确进度（如 `1/5`、`2/5`…）；中断或超时时完整保留已落盘槽位，续跑从缺失槽位继续，取消优先于续跑，终态仅提交一次。

### 3.4 生成 → Canvas Studio Chat 同 Session 接力

`archdoc_chat_sessions` 持久化 `instance_gen`、`agent_session_id`、`base_commit_sha` 与 `ref_docs_digest`（严禁保存 Basic Auth 密码）：
1. **优先复用**：`instance_gen` 匹配、会话存活，且操作者、主体权限、`base_commit_sha`、模板修订与 `ref_docs_digest` 均未变化时直接复用原 `agent_session_id`；
2. **手工编辑基线对齐**：以 `base_revision_no` 比对当前修订；若存在手工直编、拒绝提案或部分采纳，在当轮提示词中注入最新章节正文或差异，强制模型以最新人工内容为准；
3. **无感重建**：`opencode serve` 重启、会话被回收、分支/提交切换、参考文档解绑或版本变更、权限变化或上下文冲突时，自动新建会话并注入当前修订正文、`RepoMap` 与获准引用，对用户透明。

### 3.5 零业务配额 + `2 小时` 总超时 / `20 分钟` 无进展看门狗（`ADR-15` §5.1）

1. **彻底取消业务配额熔断**：移除单任务、整批与 `ADR-11` 全文精修的 Token/费用/步数/文件数拒单逻辑及 `max_tokens_per_task`、`max_files_per_task`、`scheduler.max_tokens_per_batch`、`TOKEN_BUDGET_EXCEEDED`、`BATCH_TOKEN_BUDGET_EXCEEDED`、`FILE_BUDGET_EXCEEDED`。
2. **兜底硬时长与卡死探测**：
   - 单任务默认总时长硬上限 **`7200s`（2 小时，可配）**；
   - 单轮默认无进展看门狗 **`1200s`（20 分钟，可配）**：该会话在阈值内未产生任何有效步骤/工具/增量事件即判定卡死，立即触发 `/interrupt` 并尽可能保存已完成并通过校验的槽位。
3. **去重用量观测（严禁双计）**：
   - `session.step.*`、`session.tool.*` 与 `session.usage.updated` 分开展示；累计读数仅覆盖会话当前值，单次运行按 `(run_attempt_id, step_key)` 去重统计已完成步骤（缺步时以起止差值核对，绝不累加两种来源）；统计写入失败不影响任务终态。
4. **精简直连客户端保留范围**：仅保留极简 OpenAI Compatible HTTP/SSE 客户端用于 `ADR-11` 无仓参考文档精修与管理员模型连通性探活（`APIKey` 在响应、日志与审计中统一脱敏为 `sk-****`）。

### 3.6 主任务与槽位子任务状态机

```mermaid
stateDiagram-v2
    direction LR
    [*] --> pending: 提交生成/刷新任务
    pending --> extracting: 调度器出队 (持沙箱租约与只读视图)
    pending --> canceled: 用户取消
    extracting --> generating: RepoMap 与只读视图就绪
    extracting --> failed: Git 失败 / 构图异常
    extracting --> canceled: 用户取消 (强杀 git 进程组)
    generating --> verifying: 逐批槽位完成 (或超时/部分失败待汇总)
    generating --> failed: 全部槽位失败 / 引擎不可用
    generating --> canceled: 用户取消 (调用 /interrupt 并保留已完成槽位)
    verifying --> ready: 四级 Verifier 完成并落库草稿 Revision
    verifying --> failed: 落库或校验内部异常
    ready --> [*]
    failed --> [*]
    canceled --> [*]
```

- 槽位子任务状态：`pending` → `running` → `completed` | `failed` | `skipped_locked` | `canceled`，同一会话严格串行，支持单槽位独立重试与全败任务恢复收敛。

---

## 4. 四级证据锚定与 Verifier 确定性质量门禁（`F-07`、`SC-04`、`ADR-15` D-4）

### 4.1 四级证据模型与 `snippet_hash`

在 [`ADR-03`](../05-adr/03-evidence-anchor-and-publish-mount.md) 稳定标识与快照坐标上建立四级证据模型（平台验证物理事实存在性，逻辑一致性由人工审阅把关）：

| 证据等级 (`evidence_level`) | 可确认事实 | 处理规则 |
| :--- | :--- | :--- |
| **`exact_contract`** | 纯 Go Proto AST 在指定提交与文件内确认完整类型、服务或 RPC | 保留全名、行区间与强化契约指纹；解析含诊断时不降级伪造为精确结论 |
| **`text_match`** | 指定文件与行区间内存在引用文本 | 优先匹配全名，唯一短名命中仅作候选；注释/调用点/同名方法不单独证明定义存在；计算归一化 `snippet_hash`（记录算法版本 `snippet_hash_algo = "sha256_lf_v1"`） |
| **`file_exists`** | 路径指向授权范围内的真实文件 | 支撑文件级陈述，按文件级规则参与漂移检测 |
| **`unverified`** | 缺失证据、多处候选歧义、不可读或无法重定位 | 明确原因，禁止自动改成首个命中；若模板设 `strict_symbol_check=true` 则阻断审批 |

- 候选锚点支持 `scope`、`file_path`、`symbol_kind`、`fq_symbol` 与可选 `line_start..line_end`（1-based 闭区间）；服务端在固定提交下读取原文计算归一化 `snippet_hash`（统一 CRLF→LF，保留缩进与空行）；`ref_doc` 按文档/版本/章节核查，`module_doc` 按模块/摘要来源/指纹核查。

### 4.2 四重确定性校验管线（零 LLM 依赖）

每次生成完成、手工直编保存、Chat 提案生成/采纳、SSE 流式输出、参考文档保存或发布落盘时，均强制执行独立校验：

| 门禁序号 | 校验器 | 确定性算法逻辑 | 违规级别与门禁动作 |
| :---: | :--- | :--- | :--- |
| **Gate 1** | **四级证据与作用域门禁** | 保留正文内联路径/符号扫描与候选锚点对齐；经 `SafeJoin` + `EvalSymlinks` 核验范围；未授权 `scope="repo"` 越权引用始终判 `error` 阻断；普通未命中按 `strict_symbol_check` 告警或阻断；已声明 `DeclaredTerms` 外部术语固定降级为 `warning` 单独标注 | 越权引用：`error` 阻断；普通未验证：默认 `warning`（严格模式 `error`） |
| **Gate 2** | **章节完整性门禁** | 检查必填槽位存在性、有效正文字符数（`>= min_chars`）与模板占位内容；自由文本 `acceptance_criteria` 随提案展示给审阅人，不伪造自动通过 | `slot_coverage_rate < 1.0` 时记录 `error` |
| **Gate 3** | **Mermaid 语法与可读性门禁** | 校验图类型白名单、括号/引号/`subgraph` 配对及节点/边复杂度上限（默认 `max_mermaid_nodes=35`、`max_mermaid_edges=60`） | 非法语法：`error`；超限：`warning` |
| **Gate 4** | **强制不可关闭全通道凭据防泄漏门禁** | 复用 `pkg/security.SecretScanner`，**移除并强制忽略模板中的 `block_on_secret_leak: false` 开关**；覆盖**文档生成、人工直编、Chat 问答、SSE 实时流式片段（跨片段滑动窗口缓冲检查）、未采纳提案、参考文档保存与发布落盘**全通道 | **硬阻断 (`blocker`)**：命中即置 `can_approve = false` / 中断或拦截输出，任何模板配置不可关闭（满足 `SC-04`、`SC-09`、`SC-13`、`SC-26`） |

> **Verifier 汇总模型**：`VerifierReport` 输出 `{ passed, can_approve, blocker_count, error_count, warning_count, slot_coverage_rate, unverified_refs[], mermaid_issues[], secret_findings[] }`，持久化至 `archdoc_document_revisions.verifier_report_json`。

---

## 5. 沙箱回收、任务优先级调度与成本观测（`F-27`，`W2`）

### 5.1 磁盘配额监控与沙箱/视图 LRU 回收器 (`ResourceReaper`，ADR-15 精简)

后台回收协程按配置周期监控 `storage.sandbox_dir` 与子模块只读导出目录 `storage.sandbox_views` 磁盘占用（**按 ADR-15 已彻底移除 `ir_cache` 与 `archdoc_code_ir_facets` 回收逻辑**）：

1. **运行中任务硬保护（Lease Lock）**：`ActiveLeaseManager` 维护 `repo_id -> refCount`、`snapshot_id -> refCount` 与视图路径租约，回收器严格跳过所有活跃租约目录。
2. **沙箱工作区与只读视图回收**：总占用超过高水位（90%）时按最后访问时间从旧到新回收至低水位（75%）；已发布快照的本地工作区回收后，源码预览按 `commit_sha` 透明重拉；`v2_repo_*` 无 `.git` 导出视图按 TTL 与活跃租约（`parseRepoIDFromSandboxName` 兼容新旧前缀及 `.tmp-*` 残留目录）自动清理。
3. **共享 `codes_dir` 硬熔断**：当启用 `storage.codes_dir` 复用 `code-shield` 仓库缓存时，`ResourceReaper` 硬熔断跳过 `reapSandboxes`，**绝不删除共享代码仓目录**，仅回收 `code-archdoc` 自身的 `sandbox_views/` 与 `ref_views/`。

### 5.2 双优先级调度队列与多维并发限流 (`TaskScheduler`)

```mermaid
flowchart LR
    InteractiveReq["交互任务入口<br/>单仓生成 / 增量刷新 / Chat 精修"] --> HighQ["High Priority Queue<br/>(Interactive)"]
    BatchReq["批量任务入口<br/>全仓巡检触发 / P1 批量触达"] --> LowQ["Low Priority Queue<br/>(Batch)"]
    HighQ --> Dispatcher["防饥饿加权调度器<br/>(High:Low = 4:1, High 非空优先)"]
    LowQ --> Dispatcher
    Dispatcher --> UserLimiter["按用户并发限流器<br/>(默认单用户 ≤ 2 并发任务)"]
    UserLimiter --> GlobalSem["全局 LLM 并发信号量<br/>(llm.max_concurrency, 默认 8)"]
    GlobalSem --> Workers["Worker Pool 执行引擎"]
```

- **交互优先与防饥饿**：当批量队列满载时，新提交的交互任务进入 `HighQ`，调度器总是优先派发 `HighQ`（每连续派发 4 个高优任务后若 `LowQ` 非空且有余量则允许 1 个低优任务防彻底饥饿），满足 `F-27` 验收指标 2。
- **排队而非拒绝**：超过全局 LLM 并发上限或单用户并发上限的请求在调度队列中有界排队（队列满时返回 `429 Too Many Requests` 并附等待建议），已入队任务不会因瞬时并发达上限而失败（满足 `F-27` 验收指标 3）。

### 5.3 调用级成本与性能观测埋点

每次 LLM API 调用（含模块摘要、槽位生成、Chat 精修）结束后，无论成功或失败，异步写入 `archdoc_llm_usage_logs` 表，完整记录：
- 归属维度：`task_id`、`document_id`、`repo_id`、`doc_type_slug`、`doc_type_revision_id`、`slot_id`、`operator_id`；
- 执行维度：`stage`（`glossary` | `slot_gen` | `slot_retry` | `chat_refine`）、`model_tier`（`fast` | `flagship`）、`model_name`、`status`（`success` | `failed` | `canceled`）；
- 成本维度：`prompt_tokens`、`cached_prompt_tokens`（记录推理服务返回的 KV Cache 命中量）、`completion_tokens`、`latency_ms`。


---

## 6. Monorepo 工作区可降级读写锁、单文档拆单与层级汇总（[`ADR-04`](../05-adr/04-module-scope-discovery-and-hierarchical-docs.md) / [`ADR-08`](../05-adr/08-dual-engine-doc-generation.md) 保留主干，ADR-15 收敛）

> **历史演进说明**：原 §6 `Code IR 1.1` / `SliceByModule` 与原 §7 `Native + OpenCode CLI` 双引擎已由 [`ADR-15`](../05-adr/15-agent-first-generation-and-ir-simplification.md) 一次性退役，保留以下核心不变量与能力：
> 1. **仓库级可降级读写锁与 `singleflight`**：`SnapshotService` 唯一持有 `repoWorktreeLocks map[uint]*DowngradableRWMutex`；`Sync` 持写锁并原子降级为读锁执行轻量 `RepoMap` 构图与只读视图导出；源码预览与漂移计算统一经 `WithRepoReadLock` 访问工作区。
> 2. **单文档任务不变量与两阶段队列预留**：严格维持 `1 GenTask = 1 Scope × 1 DocType`；多选拆单与批量生成均走 `TaskScheduler.ReserveSlots(N)` → DB 事务 `CreateTasksBatch` → 原子 `commit`（队列满返 `429 QUEUE_FULL` 且零脏数据），不再执行任何 Token/文件/批次配额熔断。
> 3. **层级汇总与单槽位重试恢复**：保留 `ModuleDigests`（已审批优先 → 授权草稿 → 入口/契约简述兜底）、`scope="repo"` 授权白名单与 `module_doc` 锚点校验；单槽位独立重试全程持租约与调度器槽位，继承兄弟槽位非内联锚点与 `RefCitationsJSON`，并在全败任务恢复时原子收敛为 `ready`。

---

## 8. 架构参考文档分层索引、OpenCode 物理隔离注入与三重 Verifier 协同 ([`ADR-10`](../05-adr/10-arch-reference-docs-and-context-injection.md) / ADR-15 对齐)

### 8.1 纯领域包 `pkg/refdoc/` 架构与零环依赖设计

1. **包结构与架构红线**：
   - `pkg/refdoc/` 下设 `types.go`、`parser.go`、`gate.go`、`excerpt.go`、`tokens.go`、`refdoc_test.go`，严守零导入 `models` / `services` / `handlers` / `gorm` / `gin` 与 `pkg/llm` 的红线（受 `make lint-arch` 守护）。
   - **单源 Token 估算 (`tokens.go`)**：将统一估算函数 `EstimateTextTokens(s string) int`（非 ASCII `1.5 char/token`，ASCII `3.5 char/token`，向上取整）沉淀于叶包 `pkg/refdoc`，`pkg/llm/budget.go` 中的 `llm.EstimateTextTokens` 直接委托调用 `refdoc.EstimateTextTokens`，彻底避免 `pkg/llm <-> pkg/refdoc` 循环导入并确保全链路度量口径 100% 一致。
2. **纯 UTF-8 Markdown 输入契约与分级凭据门禁 (`gate.go`)**：
   - **基础输入门禁**：校验有效 UTF-8（`utf8.ValidString`）、非空正文（去空白后 `len > 0`）与体积上限（`maxBytes`，默认 `524288` 字节 / `512 KB`，超限触发 `413 PAYLOAD_TOO_LARGE`）；
   - **内嵌 Base64 大图硬拦截**：扫描 Markdown 内联图片及引用中的 `data:image/[a-zA-Z0-9.+-]+;base64,[A-Za-z0-9+/=\r\n]+`，只要任意单块解码前 Base64 数据长度 `> 4096` 字节（4 KB），无条件阻断返回 `422 INLINE_BASE64_IMAGE`（提示用户移除内嵌图片并改用文字或 Mermaid 说明）；
   - **分级凭据门禁（复用 `pkg/security.SecretRedactor`）**：
     - 先将命中项拆分为 `hardFindings`（`pem_private_key`、`token_prefix`、`url_credential`）与 `softFindings`（`key_blacklist`、`high_entropy`）；
     - **硬阻断不变量**：只要 `len(hardFindings) > 0`，**即使传入 `redact_and_save = true` 仍无条件拒绝落盘**，返回 `422 SECRET_DETECTED`（附行号与脱敏掩码）；
     - 仅命中 `softFindings` 且 `redact_and_save == false` 时，返回 `422 SECRET_CONFIRM_REQUIRED`（附脱敏行号提示）；用户显式勾选 `redact_and_save = true` 后，服务端调用 `SecretRedactor.RedactText` 将命中片段替换为 `[REDACTED]` / `[REDACTED_HIGH_ENTROPY]` 并重新计算摘要与 SHA256 后安全落盘。
3. **多格式标题解析与无标题/大节兜底 (`parser.go`)**：
   - **围栏状态机**：逐行扫描时跟踪 ```` ``` ```` 与 `~~~` 围栏代码块状态，代码块内部 `#` 注释行绝不误判为章节标题；
   - **多级标题识别**：同时识别 ATX 标题（`#` ~ `######`）与 Setext 标题（`===` / `---` 下划线）；仅当全文不存在任何 ATX/Setext 标题时，自动启用顶层数字/中文章节号行识别（如 `^1\.2\s+...`、`^[一二三四五六七八九十]+、...`）；
   - **大节与无标题确定性分块兜底**：若整篇文档未识别出任何标题，或某单一章节行跨度 `> 250 行`，自动在空行边界（无空行时按固定行宽）按约 `160 行` 切分为确定性虚拟子块（`sec-chunk-1`、`sec-chunk-2`...，提取首非空文本行截断 48 字作标题），确保 `TOCJSON` 永不为空且单次 `ReadSection` 可控。
4. **L0 摘要生命周期与 `DeclaredTerms` 提取**：
   - 若用户手填 `summary_md`（非空且 `<= 300` 汉字/字符裁剪），记为 `SummarySource = "manual"`、`SummaryForVersion = CurrentVersion`、`SummaryStatus = "ready"`；后续正文升级至 `v<N+1>` 且用户未同步修改手填摘要时，保留原手填摘要但保持 `SummaryForVersion = N < CurrentVersion`，供前端提示「摘要基于旧版 vN，建议核对更新」；
   - 若未手填 `summary_md`，入库同步提取「首段正文 + 顶层标题大纲（`<= 300` 字符）」作为立即可用的确定性兜底摘要（`SummaryStatus = "ready"`、`SummarySource = "fallback"`），后台可选触发轻量 LLM 异步提炼 `<= 300` 字摘要，回写时带 `WHERE id = ? AND current_version = ? AND summary_source != 'manual'` 条件原子更新，防止覆盖期间新发布版本或手填摘要；
   - **收窄 `DeclaredTerms` 规则**：严禁从 `arch_design` 正文粗体或表格自动抓取驼峰词豁免；仅保留用户显式维护的 `declared_terms` 及 `doc_kind == "domain_glossary"` 文档列表/表格第一列纯词条（自动剔除包含 `/` 路径或 `::` 限定符的项）。

### 8.2 四层确定性继承解析、预算管控与快照语义

1. **五级作用域规范序 (`scope_rank`)**：
   - `system(1)`（`scope_key = "system"`，强制 `inherit_to_children = true`） < `subsystem(2)`（`"arch:<id>"`） < `group(3)`（`"arch:<id>"`） < `repo(4)`（`"repo:<repo_id>:<norm_subdir>"`） < `module(5)`（`"arch:<id>"`）。
2. **确定性继承解析 5 步算法（`services/ref_doc_service.go`）**：
   - **Step 1（定位关联架构节点）**：若请求显式指定有效 `arch_element_id`（优先消歧异常多模块绑定同一目录的场景），以其为唯一直接起点；否则在活跃 `architecture_elements` 中查找 `type == "module" && repo_id == target_repo_id && NormalizeSubdir(subdirectory) == norm_subdir` 的节点（按 `id ASC`）；沿 `parent_id` 向上回溯至根（visited 集合防环，最大深度 `16`），分别得到 `DirectArchIDs` 与真祖先集 `AncestorArchIDs`；
   - **Step 2（收集有效活跃绑定，`ReferenceDoc.Status == "active"`）**：
     - `scope_level == "system"`；
     - `arch_element_id ∈ AncestorArchIDs && inherit_to_children == true`；
     - `arch_element_id ∈ DirectArchIDs`（无论 `inherit_to_children` 真假均直接命中）；
     - `scope_level == "repo" && repo_id == target_repo_id`：`binding.subdirectory == norm_subdir` 时直接命中，或 `norm_subdir != "" && binding.subdirectory == "" && inherit_to_children == true` 时继承命中（保证未关联仓挂树后原 `repo` 绑定持续生效）；
   - **Step 3（先最具体覆盖归并，后过滤 `doc_type_slugs`）**：同一 `doc_id` 命中多条绑定时，优先保留 `scope_rank` 最大（同级 `id ASC`）的唯一绑定作为生效策略，再校验其 `doc_type_slugs` 是否包含目标 `doc_type_slug`（空数组表示适用全部）；
   - **Step 4（Monorepo 整仓 Roll-up 上限保护）**：当目标为整仓汇总（`norm_subdir == ""` 且存在活跃子模块）时，自动合并 `system` + 整仓 `repo` 绑定 + 活跃子模块所属 `subsystem`/`group` 级绑定（不拉取叶 `module` 细碎文档），最终生效总数硬上限 **`12 篇`**（按优先级裁剪）；
   - **Step 5（确定性排序）**：最终生效列表按 **`(scope_rank ASC, sort_order ASC, doc_id ASC)`** 排序，保障跨槽位共享前缀字节 100% 稳定。
3. **摘要内联阈值与引用上下文裁剪（ADR-15 已取消业务配额拒单）**：
   - **短文档直通阈值**：生效参考文档总计 `<= 1800 Tokens` 且单篇 `<= 1000 Tokens` 时，L0 直接内联完整脱敏正文；
   - **L0 共享前缀参考长度**：超出直通阈值时，L0 仅输出 `summary_md + toc`（`section_id`、`title`、行号范围），参考上限 **`3000 Tokens`**（Monorepo 整仓汇总 **`3600 Tokens`**）；超长时按 `scope_rank` 从低到高（`system(1) → ... → module(5)`）依次折叠 3 级以下子标题并截断低优长摘要，同时将脱敏副本挂载至受控 `RefDir` 供 OpenCode 按需查阅（**不再触发生成前配额熔断拒单**）。
4. **执行路径版本快照与 `ref_docs_digest` 契约**：
   - **全量生成 / 重新生成 / 批量拆单 / 增量刷新**：创建任务时解析生效列表（剔除 `exclude_ref_doc_ids`）并固化至 `GenTask.ReferenceDocSnapshotJSON`（含 `doc_id`、`version_no`、`content_sha256`、`summary_md`、`summary_sha256`、`declared_terms` 等）与聚合摘要 `ref_docs_digest`；执行时严格从 `<RefDocsDir>/<doc_id>/v<version_no>.md` 读取对应不可变版本文件；
   - **单槽位独立重试 (`RetrySlotTask`)**：**严格锁定读取所属 `GenTask.ReferenceDocSnapshotJSON` 中记录的文档集合与 `v<version_no>.md`**；
   - **Canvas Studio Chat 精修 / 综合精修 / Ask 问答**：每轮对话实时解析当前作用域最新生效参考文档并计算 `ref_docs_digest`，若与会话记录的 `ref_docs_digest` 不一致则触发 OpenCode 会话无感重建，同时写入 `ChatMessage.ContextRefsJSON`。

### 8.3 OpenCode 物理隔离注入（ADR-15 收敛）

1. **事实冲突仲裁铁律**：在 `pkg/agent/` 生成与精修系统指令中统一声明：**`当前源码 > module > repo > group > subsystem > system`**；参考文档仅用于补充业务目标、跨系统边界、领域术语与演进权衡；所有文件路径、符号、路由、表结构与配置键必须以真实源码为准，纯外部概念词勿包裹在反引号 `` `...` `` 中，若与当前源码不符须简短注明「设计与当前实现差异」。
2. **平级只读 `RefDir` 隔离（OpenCode v2.4.1+）**：
   - 存在未在 L0 全量内联的参考文档时，创建与常驻配置目录平级、互不包含的独立只读临时目录 `RefDir`（`0700`）并经 `filepath.EvalSymlinks` 获取规范路径 `canonicalRefDir`；
   - 将脱敏后的参考文档写入 `<canonicalRefDir>/<doc_id>_v<ver>_<slug>.md`（`0600`），并在提示词中注入目录清单与 L0 摘要/TOC；
   - 仅在只读 Agent 权限中精确放行 `<canonicalRefDir>/*`，严禁暴露含 `apiKey` 的配置文件目录或父目录；会话清理时同步回收临时目录。

### 8.4 三重入口统一 Verifier、独立 `RefCitationsJSON` 与 `DeclaredTerms` 降级

1. **三重入口统一接入**：`generation_service.go`、`chat_service.go` 与 `revision_service.go` 统一构造 `VerifyInput.ActiveRefDocs`（生成/重试取 `GenTask` 快照；Chat/手工直编取当前作用域实时生效集）与 `VerifyInput.HistoricalRefDocs`（取上一修订 `SectionEvidence.RefCitationsJSON` 中已引用的 `doc_id@vN` 集合）。
2. **`scope == "ref_doc"` 独立分流对齐**：
   - `Verifier.Verify` 在调用 `AlignCandidates` 之前，前置剥离 `scope == "ref_doc" || symbol_kind == "ref_doc"` 候选交由 `AlignRefDocCandidates`：
     - 命中 `ActiveRefDocs`（且 `section_id` 合法或为空）→ 对齐生成 `RefDocCitation{CitationKey: "ref_doc:<id>@v<ver>#<sec>", Stale: false}` 写入 `VerifyResult.SectionRefCitations[slotID]` 并持久化至独立列 `SectionEvidence.RefCitationsJSON` / `ChatProposalItem.RefCitationsJSON`；
     - 未命中 `ActiveRefDocs` 但命中 `HistoricalRefDocs`（例如参考文档事后被解绑或归档）→ 保留 `RefDocCitation` 并置 `Stale: true`，仅记为 `warning`（**绝不标为 `error`，保障已存在引用的章节在后续手工编辑/Chat 精修时仍可正常审批定稿**）；
     - 既不在 `ActiveRefDocs` 也不在 `HistoricalRefDocs` → 判定为模型伪造引用，记录 `UnverifiedRef{RefKind: "ref_doc", Severity: "error"}` 阻断 `can_approve`；
   - **源码证据零污染与兄弟章节延续**：`SectionEvidence.EvidencesJSON` 100% 保持纯源码/`module_doc` 锚点语义，`source_preview_service.go`、`pkg/publisher/renderer.go`、`pkg/drift/code_drift.go` 与 `drift_service.go` 零受影响；非重跑或未编辑章节像 `priorEvMap` 继承 `EvidencesJSON` 一样同步延续 `RefCitationsJSON`。
3. **`DeclaredTerms` 降级而不静默豁免**：
   - `RunSymbolGate` 若反引号驼峰词未命中 `CodeIR` 但命中 `VerifyInput.ActiveRefDocs` 聚合的 `DeclaredTerms`，**不静默忽略**，而是固定记录为 `UnverifiedRef{RefKind: "external_term", Severity: "warning"}`（即使 `StrictSymbolCheck == true` 仍固定降级为 `warning` 不阻断审批）；普通 `arch_design` 正文或表格中遗留的过时源码类名（如 `LegacyOrderMgr`）仍由 Gate 1 原强度精准拦截。

---

## 9. 前置交互对齐、三段式单 Session 接力与 `feature-design` 双阶段核验（[`ADR-16`](../05-adr/16-pre-generation-interactive-alignment.md) / `M20`）

### 9.1 `AgentRunner` 会话管理补强与 Bootstrap 双层拆分
1. **防腐层原语扩展**：在 `pkg/agent.AgentRunner` 与 `pkg/agent/opencode.ManagedServer` 增补 `ProbeSession(ctx, sessionID, expectedWorkDir)`（调用 `GET /api/session/{id}` 兼容裸 JSON 与 `{"data": ...}` 包装响应，核验会话存活且 `location.directory == filepath.Clean(expectedWorkDir)`，任一异常安全回退无感重建）与 `DeleteSession(ctx, sessionID)`（供主动取消与 `ResourceReaper` 空闲回收调用）。
2. **三段式单 Session 接力（`PreGenSession → GenTask → ChatSession`）**：
   - `PreGenSession` 的 `/analyze` 与 `/synthesize` 轮次直接复用 `AgentRunner.SendChatTurn`（保持 `opencode.json` 禁用原生 `question` 工具不挂起占槽）；
   - `GenTask` 通过 `DocGenRequest.WarmSessionID`/`WarmInstanceGen`/`SkipWorkspaceBootstrap`/`IntentKind`/`GenerationBriefContext` 接入温会话，严格执行 **6 项强校验**（`instance_gen`、`commit_sha`、`ref_docs_digest`、操作者及写权、`WorkDir` 路径、`ProbeSession` + `SwitchModel`）；
   - `buildSlotBatchPrompt` 拆分为 **环境导览层**（`RepoMapSummary` + `RefDocsContext`，温会话跳过）与 **正式写作契约层**（`generation_prompt.md`、`FrozenBlueprint`/`UserBrief`、`ModuleDigestsContext`、`ReviewGuidance`、`IntentKind` 规则，首槽位强制注入）；
   - `GenTask` 持久化 `InstanceGen`，`ChatService` 首次新建 `ChatSession` 时自动从关联 `GenTask`（同操作者且 `AgentSessionID != ""`）回填温会话种子，无缝衔接第三段精修。
3. **128-bit Nonce 数据栅栏与抗围栏 JSON 解析**：
   - 所有用户输入（`user_brief`、自定义回答、微调蓝图）入库与入模前强制经 `verifier.ScanChannelText` Gate 4 扫雷（命中返 `422 PREGEN_SECRET_BLOCKED`），入模时包裹于 `<untrusted_user_input nonce="{16B_hex}">...</untrusted_user_input nonce="{16B_hex}">`；
   - `pkg/agent/` 提供纯 Go 平衡 JSON 对象提取器与结构校验器，首轮解析失败支持同会话单次格式自愈重试。

### 9.2 并发防重入、零挂起占槽与 `ResourceReaper` 三项清理
- 状态跃迁统一经 `TransitionPreGenStatus(ctx, id, expectedStatuses, nextStatus, updates)` 条件乐观锁防重入（冲突返 `409 PREGEN_BUSY_CONFLICT`）；
- 仅 `analyzing` / `synthesizing` 推理期间瞬时持有 `acquireOpenCodeSlot` 与 `ActiveLeaseManager` 租约，`draft` / `awaiting_answers` / `blueprint_ready` / `failed` 人工等待态严禁占槽占锁；
- `PreGenService` 维护 `activeTurns` 取消表并接入优雅停机；SSE 断连/中断立即 `Interrupt` 并无损回退（`Round 1` 回 `draft`；`Round 2` 或 `synthesizing` 回 `awaiting_answers` 保留 `Round 1` 成果）；
- `ResourceReaper` 定期执行三项兜底：① 超时僵尸 `analyzing`/`synthesizing` 回退；② 非运行态超过 2 小时的 `agent_session_id` 调用 `DeleteSession` 释放内存（保留 DB 记录）；③ 仅对未确认草稿（`draft`/`awaiting_answers`/`blueprint_ready`/`failed`）超过 7 天标记 `expired`，**严禁过期 `confirmed` 永久血缘档案**。

### 9.3 Verifier「真实代码优先转正 + 双阶段 `proposed_design` 豁免」
- `VerifyInput` 增补 `IntentKind` 与 `ProposedItems []ProposedItemSpec`，`pkg/verifier` 新增第 5 级证据 `EvidenceLevelProposedDesign = "proposed_design"`；
- `intent_kind == "feature_design"` 下：越权跨模块/`path_escape` 仍硬阻断；对拟新增目标遵循 **先核真、后豁免**——若当前快照已真实存在对应文件/符号则自动转正为 `exact_contract`/`text_match`/`file_exists`；若尚不存在，Step 1 `scope=="proposed"` 或命中 `ProposedItems` 归为 `proposed_design`（豁免 `strict_symbol_check`），Step 2 正文反引号路径命中 `ProposedItems`/本章拟新增路径集或紧邻 `24` 字符内带 `[拟新增]`/`[PROPOSED]` 标记则同步归为 `proposed_design` 并豁免 `file_not_found`；
- `RevisionService.verifyAndAppend` 自动继承修订固化的 `(PreGenSessionID, IntentKind, ProposedItemsJSON)`，保障手工直编、Chat 采纳与单槽位重试门禁完全一致。
