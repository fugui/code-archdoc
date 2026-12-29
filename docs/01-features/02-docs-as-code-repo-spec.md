# 联邦代码仓拓扑与 Docs-as-Code 规范基线（v1.0 草案）

- **文档编号**：`02-docs-as-code-repo-spec.md`
- **文档版本**：v1.0.0-draft
- **编制日期**：2026-12-20
- **所属模块**：`archdoc`（服务名 `Code-Archdoc` / `code-archdoc-server`）
- **文档状态**：规范草案（供架构委员会评审与第一阶段试点基线，**不替代已冻结的 v1 [`01-feature-matrix.md`](./01-feature-matrix.md) 契约**）
- **关联文档**：
  - [`00-north-star-vision.md`](./00-north-star-vision.md)（AI 时代架构文档北极星愿景与工程宪章）
  - [`06-v2-git-first-evolution-blueprint.md`](../02-design/06-v2-git-first-evolution-blueprint.md)（v2 Git-first 架构演进评估与改造蓝图）
  - [`ADR-12`](../05-adr/12-git-backed-document-versioning-and-branching.md)（文档 Git 化托管、多分支基线与 `Graduate to Git` 演进提案）
  - [`ADR-04`](../05-adr/04-module-scope-discovery-and-hierarchical-docs.md)（Monorepo 一层模块发现与层级文档汇总）

---

## 1. 规范目标与 3 条顶层规划原则

面向 **800 人研发规模、100+ 独立服务仓、整机 / 子系统 / 模块三级工控架构**，本规范定义联邦 Git 仓库与文档之间的物理归属、目录约定、机器可读元数据契约及资产进仓红黑榜，作为第一阶段试点（10–15 个核心服务仓）和后续 `ADR-13`（CI 抽取与 PG 索引图谱）/ `ADR-14`（MCP Server 与 MR 门禁）的统一输入基线。

### 三条顶层规划原则

1. **按「评审权 + 变更频率」三层分治，不按行政组织树乱建仓**
   - 谁改代码、谁审 PR，文档就放在谁的仓库里；跨仓低频但影响全局的规范、约束与发版基线，上收到上位架构仓。
   - 子系统架构仓必须按**技术 / 物理子系统边界**划分（如运动控制、安全联锁、通信总线、HMI 上位机，全公司通常控制为 **5–10 个**），严禁按行政小组拆分出几十个低频空仓。
   - 若某子系统本身已是 Monorepo，直接复用该仓内的 `docs/subsystem/` 目录，无需强行拆分独立架构仓。
2. **明确「公共契约」与「服务实现文档」的边界**
   - 跨服务共享的 `.proto`、总线点表、全局错误码字典等强 Schema 资产，严禁在各个业务仓互相复制粘贴。
   - 公共契约由顶层或子系统契约仓作为唯一事实源（SSOT）；业务服务仓文档仅声明**引用 / 实现了哪些契约逻辑 ID**，字段明细由 CI 抽取器自动索引与渲染。
3. **严格区分「长期活文档（Living Docs）」与「一次性设计提案 / 决策档」**
   - 大规模团队 `docs/` 目录半年沦为「文档坟场」的头号原因，是把「某次需求评审的临时设计稿」与「系统当前真实架构」混放在同一目录。
   - **活文档**（`architecture.md`、`contracts.md`、`runbook.md`、`AGENTS.md`）永远代表**当前代码分支的真实状态**，随代码 PR 持续修订；
   - **决策与时效性文档**（`adr/`、`proposals/`）记录**历史权衡与一次性方案**，合入后标记 `status: accepted | implemented | superseded`，原则上只追加、不篡改历史，最终落地的稳定结论回收到活文档中。

---

## 2. 联邦三层仓库拓扑与标准目录结构

### 2.1 L1 整机顶层架构仓：`arch-system/`（全公司 1 个，总架构师强管控）

职责：**全局索引注册表 + 跨子系统安全/实时硬约束 + 整机发版基线（Release Manifest）**。

```text
arch-system/
├── AGENTS.md                        # 全局 AI 铁律（<=100 行：全局禁忌、命名/安全红线、MCP 使用指引）
├── catalog.yaml                     # 全局逻辑注册表（所有子系统/服务仓清单、逻辑 ID 前缀、Owner、仓库地址）
├── glossary.yaml                    # 全局工控术语同义词典（如 急停 = E-Stop = STO，供混合检索消除语义鸿沟）
├── architecture/
│   ├── system-overview.md           # 整机顶层架构、硬件拓扑与子系统边界（Mermaid / C4）
│   ├── safety-interlock.md          # 整机安全联锁、SIL 等级划分与故障降级红线
│   └── realtime-budget.md           # 整机实时性 / 总线周期预算约束
├── adr/
│   └── 0001-global-cros-protocol.md # 全局不可触碰的架构决策记录
├── contracts/                       # 跨子系统全局公共契约索引（或直接承载公共 .proto / 总线点表）
└── releases/
    ├── v2.1.0/
    │   └── manifest.yaml            # 整机发版基线：锁定 arch-system / arch-subsys-* / 各 svc-* 的精确 Commit/Tag
    └── v2.2.0/
        └── manifest.yaml
```

### 2.2 L2 子系统架构仓：`arch-subsys-<name>/`（5–10 个核心子系统仓，子系统架构师 + 服务 TL 共治）

职责：**承载单个服务仓看不全的跨服务协同视图**。

```text
arch-subsys-motion/
├── AGENTS.md                        # 本子系统 AI 导航（<=100 行：子系统职责、实时性红线、联调禁忌）
├── subsystem.yaml                   # 本子系统下辖服务清单与外部依赖声明
├── docs/
│   ├── overview.md                  # 子系统模块划分与外部交互边界
│   ├── state-machines.md            # 跨服务顶层状态机（Mermaid stateDiagram）
│   ├── sequences/                   # 跨服务核心调用时序图（如上电自检、急停响应链路）
│   ├── realtime-and-safety.md       # 子系统级周期约束、内存/锁禁忌、安全联锁逻辑
│   └── runbooks/                    # 跨服务联合排障手册（供 MCP 排障场景一键串联）
└── adr/
    └── 0001-servo-cycle-1ms.md      # 子系统级 ADR
```

### 2.3 L3 业务服务代码仓：`svc-<name>/`（100+ 现有代码仓，服务团队维护，与 `src/` 同分支同 PR）

职责：**维护最贴近源码的活文档，克制数量、追求极高信噪比**。

> [!IMPORTANT]
> **切忌把平台研发用的 `00-prompt ~ 06-ops` 双位阶段编号照搬进业务服务仓。** 业务服务仓结构越扁平、越克制，工程师与编程 Agent 越愿意在同一个 PR 中持续维护。

```text
svc-motion-planner/
├── AGENTS.md                        # 百仓标配（<=100 行）：职责边界、构建/测试命令、目录地图、绝对禁忌
├── src/                             # 业务源码
├── proto/                           # 本服务对外契约（若由公共契约仓托管，则此处仅作引用 / submodule）
└── docs/
    ├── architecture.md              # [活文档] 本服务内部架构、核心数据流、状态机与关键约束（Mermaid）
    ├── contracts.md                 # [活文档] 提供/消费的契约 ID、超时/幂等/错误码约定（引用不抄写字段）
    ├── runbook.md                   # [活文档] 关键配置项、监控指标、典型故障与应急处置步骤
    ├── adr/                         # [决策档] 本服务内部重要技术权衡与踩坑红线
    │   └── 0001-lockfree-ringbuf.md
    └── proposals/                   # [时效档] Step 1 Spec-First 设计稿（合入后标 implemented，结论沉淀回 architecture.md）
        └── 2026-12-jerk-limit.md
```

### 2.4 Monorepo 场景扩展规则（对齐 `ADR-04`）

若单一代码仓包含多个独立业务子模块，采用 **「仓根总览 + 模块就近内聚」**：
- **仓根**：`AGENTS.md` + `docs/architecture.md`，描述整仓构建方式、模块边界与跨模块编排；
- **子模块**：每个核心独立模块就近放置 `modules/<mod>/AGENTS.md`（建议 **≤50 行**）与 `modules/<mod>/docs/architecture.md`（仅对核心模块强制，小工具库或辅助模块不强建）。开发者与 Agent 在子模块目录工作时零跳转即可获得最精准上下文。

---

## 3. 代码仓与文档的 4 层精确绑定契约

### 3.1 YAML Frontmatter 1.0 规范

每篇核心 Markdown 文档头部必须声明标准 YAML Frontmatter（由 CI Linter 硬校验），作为文档与代码路径、跨仓图谱及安全治理之间的机器可读胶水：

| 字段名 | 必填 | 取值示例 / 类型 | 用途与消费方 |
| :--- | :---: | :--- | :--- |
| `id` | 是 | `"doc://motion/planner/architecture"` | 全局唯一逻辑 ID（替代跨仓相对路径，永不断链），作为图谱节点主键与 MCP `read_doc` 入参 |
| `layer` | 是 | `system` \| `subsystem` \| `service` \| `module` \| `group` | 标识架构层级，支持检索过滤与门户聚合；`group` 对齐四级树功能组层 |
| `subsystem` | 是 | `"motion"` | 所属子系统标识，须与 `catalog.yaml` 注册一致 |
| `service` | 条件 | `"svc-motion-planner"` | `service`/`module` 层必填，对应代码仓标识 |
| `doc_kind` | 是 | `architecture` \| `contract` \| `runbook` \| `adr` \| `proposal` \| `standard` | 区分活文档与决策/提案档，指导 CI 与门禁策略；`standard` 为规范类治理文档 |
| `status` | 是 | `draft` \| `imported` \| `active` \| `implemented` \| `deprecated` \| `superseded` | 生命周期状态；`imported` 为文档批量转换件初始态（已转换未精修，不得标 `active`）；`deprecated`/`superseded` 默认降权检索 |
| `owner` | 是 | `"team-motion-core"` | 负责团队/架构角色（与门户或责任矩阵对齐） |
| `sil_level` | 否 | `"SIL-2"` / `"none"` | 工控专属安全完整性等级（可选，供红线门禁加权） |
| `depends_on` | 否 | `string[]`（逻辑 ID 列表） | **CI 自动抽取为 PG 轻量图谱 `edges`**，直接驱动 MCP `trace_impact` 3–5 跳追踪 |
| `code_paths` | 条件 | `string[]`（仓内 glob 列表） | 活文档强烈建议必填：**绑定本仓核心源码路径**，PR 改了匹配文件时精准触发 MR 门禁与 `/sync-doc` |

标准工控服务文档示例：

```yaml
---
id: "doc://motion/planner/architecture"
layer: "service"
subsystem: "motion"
service: "svc-motion-planner"
doc_kind: "architecture"
status: "active"
owner: "team-motion-core"
sil_level: "SIL-2"
depends_on:
  - "doc://sys/safety/interlock"
  - "doc://motion/subsys/state-machines"
  - "contract://cros/bus.v1.EtherCATService"
code_paths:
  - "src/planner/**"
  - "src/safety_guard/**"
  - "proto/**"
---
```

> **为什么 `code_paths` 是低噪音门禁的关键？**
> 当工程师提交 PR 修改 `src/safety_guard/estop.cpp` 时，CI 门禁与 `/sync-doc` 不必盲扫全仓或全公司文档，只需按 `code_paths` 精准反查出关联文档 `doc://motion/planner/architecture`，再沿 `depends_on` 追溯上游 `doc://sys/safety/interlock`，大幅提升 AI 审查信噪比与采纳率（对齐北极星硬指标：采纳率低于 50% 即暂停扩展调优）。

### 3.2 仓内引用 vs 跨仓引用：双轨链接规范

| 引用范围 | 规范写法 | 校验与消费机制 |
| :--- | :--- | :--- |
| **仓内文档 → 仓内源码 / 文档** | 标准相对路径（如 `[estop.cpp](../src/safety_guard/estop.cpp#L42-L90)`） | GitLab / Gitea 网页与本地 IDE 原生可点击，零外部门户依赖 |
| **跨仓文档 → 他仓文档 / 契约** | **严禁写跨仓相对路径或硬编码 URL**；统一使用全局逻辑 ID（如 `doc://sys/safety/interlock`、`contract://cros/bus.v1.EtherCATService`），并同步写入 `depends_on` | CI Linter 校验逻辑 ID 存在性；统一门户与 MCP 自动按当前 `Release Manifest` 解析到对应版本的精确文档 |

### 3.3 全局元数据与发版清单格式示例

#### `arch-system/catalog.yaml`（全局注册表）
```yaml
version: "1.0"
subsystems:
  - id: "motion"
    name: "运动控制子系统"
    arch_repo: "git@internal:arch/arch-subsys-motion.git"
    owner: "team-motion-arch"
    services:
      - name: "svc-motion-planner"
        repo: "git@internal:motion/svc-motion-planner.git"
        id_prefix: "doc://motion/planner/"
        owner: "team-motion-core"
        sil_level: "SIL-2"
```

#### `arch-system/glossary.yaml`（工控术语同义词典）
```yaml
version: "1.0"
terms:
  - canonical: "急停"
    aliases: ["E-Stop", "Emergency Stop", "STO", "Safe Torque Off"]
    domain: "safety"
    description: "安全转矩关断与整机紧急停止联锁机制"
  - canonical: "总线周期"
    aliases: ["Cycle Time", "EtherCAT Cycle", "PDO Period"]
    domain: "realtime"
```

#### `arch-system/releases/v2.1.0/manifest.yaml`（整机发版基线清单）
```yaml
release: "V2.1.0"
frozen_at: "2026-12-20"
arch_repos:
  arch-system: "a1b2c3d4"
  arch-subsys-motion: "e5f6g7h8"
  arch-subsys-safety: "11223344"
service_repos:
  svc-motion-planner: "99aabbcc"
  svc-ethercat-bus: "ddeeff00"
```

> **零串版多版本索引原理**：PG 索引层只需要按 `(repo, commit_sha)` 增量抽取并存储文档切片与依赖边；查询时关联指定 `release` 的 `manifest.yaml` 做视图过滤，即可实现跨百仓 **100% 严格版本隔离、零串版**，且无需为每个历史发版重复拷贝存储全量文档正文。

### 3.4 同 PR 原子提交与 CI Linter 基础校验项

所有规范文档随代码分支 **同 PR 原子提交**，CI Linter（规划由 `cmd/archdoc-cli` 承接）执行以下确定性检查：
1. Frontmatter 必填字段完整性、枚举合法性与全局 `id` 唯一性（防重复冲突）；
2. `depends_on` 逻辑 ID 与 `catalog.yaml` 登记的一致性（可先告警再阻断）；
3. `code_paths` glob 语法有效性（防悬空路径长期失效）；
4. `AGENTS.md` 行数软上限提醒（服务仓建议 ≤100 行，Monorepo 子模块建议 ≤50 行）；
5. 复用 `code-archdoc` 既有 `pkg/security/` 与 `pkg/verifier/` 对明文凭据 / 高熵字符串与 Mermaid 语法错误执行确定性拦截。

**受管文档路径（`archdoc-cli lint` / `gate` / `index` 共用）**：`AGENTS.md`、`docs/**`、`architecture/**`、`adr/**`、`modules/<mod>/docs/**`，以及 ADR-12 四级树文档仓扩展目录 `groups/**`、`standards/**`、`contracts/**`、`subsystems/**`、`products/**`、`glossary/**`、`releases/**`。`templates/**` 为标准模板（含占位 Frontmatter）不纳入；各目录下的 `README.md` 为导航索引，允许无 Frontmatter。

**`archdoc-cli lint` Mermaid 门禁白名单**：`flowchart` / `graph` / `sequenceDiagram` / `stateDiagram-v2` / `stateDiagram` / `classDiagram` / `erDiagram` / `C4Context` / `C4Container` / `gantt` / `xychart-beta`；花括号块（`class X { … }`、`state X { … }`）允许跨行书写并以 `}` 闭合；序列图 `break … end` 计入块深度；`erDiagram` 基数记法、序列图消息文本中的 `{lotId}` 等字面量不做括号配对。

---

## 4. 资产进仓红黑榜（与 `code-archdoc` 现有 5 类 `DocType` 映射）

并非所有文档或平台产物都适合长期保存在业务代码仓 Git 中，按信噪比与变更频率严格划分：

| 现有 `DocType` / 资产类型 | 是否进业务仓 Git | 推荐落位与终局 SSOT 归属 | 核心理由 |
| :--- | :---: | :--- | :--- |
| **`agents-context`** | **必进** | 仓根 `AGENTS.md`（Git SSOT） | 百仓 AI 导航标配，≤100 行，必须与代码构建/禁忌严格随分支演进 |
| **`system-architecture`** | **必进** | `docs/architecture.md`（Git SSOT） | 核心活文档；存量老仓先由 `code-archdoc` 冷启动反推生成 PR 合入，移交 Git 后由 `/sync-doc` 持续演进 |
| **`data-and-contract`** | **精简后进** | `docs/contracts.md`（Git SSOT） | 仅记录契约 ID、调用约束、超时幂等与错误码语义；**字段明细严禁手工抄写**，由 `.proto` 自动索引 |
| **`ops-and-config`** | **必进** | `docs/runbook.md`（Git SSOT） | 关键配置、监控与排障手册，是跨团队排障 MCP 的核心语料 |
| **`code-walkthrough`** | **不建议长期进 Git** | 保留在平台按需反推 / PG 临时参考 | 与类/函数实现耦合过深、变动极频繁，进 Git 会制造大量无效 Diff 噪音与过期文本；本地 Agent 读代码本身比读导读更准 |
| **新增：`ADR`** | **必进** | `docs/adr/NNNN-*.md`（Git SSOT） | 补齐代码无法表达的「意图与不可触碰红线」，是 AI 架构审查最核心语料 |
| **Word / PPT / Visio / PDF / 周报 / 会议纪要 / 大截图** | **严禁进业务仓** | 留在现有 Wiki / 文档管理系统 | 二进制撑爆 Git 体积，低信噪比文本严重污染混合检索与 Agent 上下文 |

---

## 5. `AGENTS.md` 百行编写规范与标准模板

服务仓根 `AGENTS.md` 必须克制在 **100 行以内**，只写 Agent 盲目扫仓容易出错或消耗大量 Token 的关键信息：

```markdown
# AGENTS.md - <service-name>

> 所属子系统：`<subsystem>` | 架构逻辑 ID：`doc://<subsystem>/<service>/architecture` | 安全等级：`<SIL-X>`

## 1. 职责边界
- 本服务负责：...（1-2 句）
- 本服务**不负责**：...（明确越界红线，避免 Agent 改错服务）

## 2. 常用构建与验证命令
- 构建：`...`
- 单测：`...`
- 静态检查：`...`

## 3. 核心目录地图
- `src/...`：...
- `proto/...`：...
- `docs/architecture.md`：服务活架构设计
- `docs/contracts.md`：对外/消费契约约定
- `docs/runbook.md`：故障排查与配置手册
- `docs/adr/`：历史架构决策与红线

## 4. 绝对禁忌（红线）
- 严禁在实时线程（...）内执行堆内存分配或阻塞 IO。
- 修改 `proto/` 或安全联锁逻辑前，必须先通过 MCP `trace_impact` 评估跨仓影响面。
- 严禁提交明文密钥/调试后门；代码变更须与 `docs/` 关联活文档同 PR 提交。

## 5. 跨仓查询指引
- 仓内代码与实现细节优先使用本地 `grep`；
- 跨服务依赖、上游约束与历史发版基线统一调用 MCP（`search_architecture` / `trace_impact` / `read_doc`）。
```

---

## 6. 第一阶段试点最小落地集（避免一刀切）

切勿一次性要求全公司 100+ 仓库同时铺满上述全部目录。第一阶段（0–3 个月）严格限定为：
1. **试点规模**：**1 个精简版 `arch-system/`** + **1 个试点 `arch-subsys-<pilot>/`** + **10–15 个核心业务服务仓 `svc-*/`**；
2. **单服务仓 3 个最小必需文件**：
   - 仓根 `AGENTS.md`（≤100 行）；
   - `docs/architecture.md`（含 Frontmatter 1.0）；
   - 至少 1 篇真实历史踩坑 `docs/adr/0001-*.md`；
3. **存量冷启动路径**：存量老服务优先利用现有 `code-archdoc` 引擎反推出 `AGENTS.md` 与 `docs/architecture.md` 初稿，经负责人审校与 `Verifier` 门禁校验后提 MR 合入业务仓，完成向 Git SSOT 的平滑移交（`Graduate to Git`），详见 [`06-v2-git-first-evolution-blueprint.md`](../02-design/06-v2-git-first-evolution-blueprint.md)；
4. **推广门槛**：待 CI Linter + PG 只读索引/轻量图谱 + MCP 3 个工具在这 10–15 个仓稳定跑通并拿到一线正反馈后，再冻结《Docs-as-Code 规范 1.0》正式向其余子系统推广。
