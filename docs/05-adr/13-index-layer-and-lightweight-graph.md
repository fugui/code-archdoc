# ADR-13: 索引层、轻量图谱、混合检索与无状态 CI CLI 架构

- **文档编号**：`13-index-layer-and-lightweight-graph.md`
- **日期**：2026-12-20
- **状态**：已采纳 (`Accepted` — Wave 1 实施基线)
- **关联文档**：[`00-north-star-vision.md`](../01-features/00-north-star-vision.md)；[`02-docs-as-code-repo-spec.md`](../01-features/02-docs-as-code-repo-spec.md)；[`06-v2-git-first-evolution-blueprint.md`](../02-design/06-v2-git-first-evolution-blueprint.md)；[`ADR-12`](./12-git-backed-document-versioning-and-branching.md)；[`ADR-14`](./14-mcp-server-and-codearts-mr-gate.md)

---

## 1. 背景与决策目标

面向 800 人研发规模、100+ 独立服务仓与整机/子系统/模块三级工控架构，需要建立可随时从联邦 Git 仓库全量重建的**只读索引与轻量图谱层**，而不引入 Neo4j 或独立向量数据库组件，同时复用现有 PostgreSQL 实例及零 DB 耦合的 `pkg/codeir`（纯 Go `.proto` AST）、`pkg/refdoc`、`pkg/verifier` 与 `pkg/security` 引擎。

---

## 2. 核心架构决策

### 2.1 7 张独立 `archdoc_*` 索引表（`models.IndexModels()`，与 v1 22 张业务表解耦）

严禁改动 `models.AllOwnModels()` 的 22 张 v1 业务表清单；索引层表通过独立的 `models.IndexModels()` 与 `models.SetupIndexSchema(db)` 幂等迁移，可随时清空重建：

| 表名 | 核心列与职责 |
| :--- | :--- |
| `archdoc_index_documents` | `repo_slug`, `commit_sha`, `logical_id`, `file_path`, `layer`, `subsystem`, `service`, `doc_kind`, `status`, `owner`, `sil_level`, `title`, `content_md`, `content_sha256`, `frontmatter_json`, `code_paths_json`, `depends_on_json`, `updated_at` — 唯一键 `(repo_slug, commit_sha, logical_id)` |
| `archdoc_index_chunks` | `document_id`, `repo_slug`, `commit_sha`, `logical_id`, `section_id`, `heading_path`, `chunk_index`, `content`, `token_count`, `embedding_dim`, `embedding_json`；启用 `pgvector` 时幂等维护 `embedding_vec vector(N)` 列；建立 `to_tsvector('simple', heading_path \|\| ' ' \|\| content)` GIN 全文索引 |
| `archdoc_graph_nodes` | `repo_slug`, `commit_sha`, `node_id`, `node_type`（`doc` \| `contract` \| `service` \| `subsystem`）, `name`, `layer`, `subsystem`, `sil_level`, `file_path`, `metadata_json` — 唯一键 `(repo_slug, commit_sha, node_id)` |
| `archdoc_graph_edges` | `repo_slug`, `commit_sha`, `from_node_id`, `to_node_id`, `edge_type`（`depends_on` \| `imports` \| `defines_contract` \| `covers_path`）, `metadata_json` |
| `archdoc_release_manifests` | `release_version`（唯一）, `frozen_at`, `source_commit`, `manifest_json`, `updated_at` |
| `archdoc_release_manifest_refs` | `release_version`, `repo_slug`, `commit_sha`, `repo_role`（`arch_system` \| `arch_subsys` \| `service`） — 唯一键 `(release_version, repo_slug)` |
| `archdoc_glossary_terms` | `canonical`（唯一）, `aliases_json`, `domain`, `description`, `updated_at` |

### 2.2 Embedding 接入与 `pgvector` 优雅降级

1. **内网 Embedding 服务**：采用 OpenAI Compatible `/v1/embeddings` 协议（`pkg/indexer.OpenAIEmbeddingClient`），默认模型名 `"qwen-embedding"`、默认维度 `1024`，均支持 `config.yaml`（`embedding:` 段）、环境变量（`EMBEDDING_BASE_URL` / `EMBEDDING_API_KEY`）与 CLI 参数覆盖；密钥严禁写入日志或错误信息。
2. **`pgvector` 自动探测与回退**：
   - `SetupIndexSchema(db)` 自动查询 `pg_available_extensions WHERE name = 'vector'`；
   - 可用时执行 `CREATE EXTENSION IF NOT EXISTS vector`，按向量维度幂等维护 `embedding_vec vector(N)` 列，向量召回走原生 `<=>` 余弦距离排序；
   - 未安装扩展的开发/测试库自动回退为 `embedding_json` + Go 余弦相似度排序，保证在任何 PostgreSQL 环境均 100% 正常工作。
3. **未配置 Embedding 时降级**：当 `embedding.base_url` 为空或 CLI 传 `--skip-embedding` 时，仅执行词法/FTS 与图谱检索，不报错阻塞流水线。

### 2.3 RRF 混合检索与术语同义词扩展

1. **术语扩展**：查询前检索 `archdoc_glossary_terms`，若查询命中任一 `canonical` 或 `aliases`（忽略大小写），自动扩展同义词集合（如 `"STO"` ↔ `["急停", "E-Stop", "Emergency Stop", "STO", "Safe Torque Off"]`）。
2. **RRF 融合**：对词法/FTS 排名与向量相似度排名执行 Reciprocal Rank Fusion（`score = Σ 1/(60 + rank)`），按总分降序返回 TopK（默认 8，上限 30）。

### 2.4 `Recursive CTE` 多跳影响面追踪（环路防护）

基于 `archdoc_graph_nodes` 与 `archdoc_graph_edges` 执行 PostgreSQL 原生 `WITH RECURSIVE` 查询：
- 支持 `direction`: `upstream`（反向追踪谁依赖了本节点）| `downstream`（正向追踪本节点依赖谁）| `both`；
- 默认 `max_hops = 3`，硬上限 `5`；
- 使用 `path text[]` 与 `NOT (next_id = ANY(path))` 彻底阻断环状依赖导致的死循环。

### 2.5 `Release Manifest` 多版本零串版视图过滤

- 当指定 `release` 参数时，所有检索、图谱追踪与 `read_doc` 均通过 `JOIN archdoc_release_manifest_refs` 精确限定各仓 `commit_sha`；
- 未指定 `release` 时，默认按每个 `repo_slug` 取最新索引的 `commit_sha`；
- 无需为不同发版版本拷贝重复正文存储。

### 2.6 无状态 CLI 入口（`cmd/archdoc-cli`，`CGO_ENABLED=0`）

仅复用纯 Go 包（`pkg/frontmatter`、`pkg/indexer`、`pkg/codeir.NewProtoExtractor`、`pkg/refdoc`、`pkg/verifier`、`pkg/security`、`pkg/gitprovider`），零 `tree-sitter` CGO 依赖、零前端依赖，可静态编译直接放入 CodeArts CI Runner：

- `lint --repo <dir> [--max-agents-lines 100] [--format text|json]`
- `index --repo <dir> --repo-slug <slug> --commit <sha> [--subsystem <name>] [--config config.yaml] [--skip-embedding]`
- `manifest --file <manifest.yaml> [--glossary <glossary.yaml>] [--config config.yaml]`
- `gate --repo <dir> [--changed-files <csv> | --base-sha <sha> --head-sha <sha>] [--mode silent|warn|block] [--post-mr --project-id <id> --mr-iid <iid> --config config.yaml]`

---

## 3. 安全与架构边界

- `pkg/frontmatter`、`pkg/indexer` 严禁导入 `models`、`services`、`handlers`、`gorm.io/gorm` 或 `github.com/gin-gonic/gin`；
- `models/` 严禁反向导入 `pkg/*`、`services/` 或 `handlers/`；
- 所有文档扫描均通过 `pkg/sandbox.SafeJoin` / 路径归一化防护并跳过 `.git`、`node_modules`、`vendor`。
