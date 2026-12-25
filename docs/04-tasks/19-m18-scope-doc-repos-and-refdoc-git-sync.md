# M18 作战卡：多产品四级树作用域文档仓、双轨 Git 凭据与 RefDoc 提 MR 闭环

- **关联 ADR**：[`ADR-12`](../05-adr/12-git-backed-document-versioning-and-branching.md)（2026-12-25 拍板冻结）
- **阶段定位**：Phase 1（优先解决全局 / 产品 / 子系统 / 功能组上位文档的 Git 存档、拉取同步与站内精修提 MR 闭环）
- **日期**：2026-12-25

---

## 1. 核心目标

1. 支持在四级架构树（`system` → `product` → `subsystem` → `group`）按需绑定已有 Git 文档仓 + `doc_root_path` 子目录，子节点自动向上继承上级文档仓与默认子目录规则（`products/<id>` / `subsystems/<id>` / `groups/<id>`）；
2. 将 `repo_role='docs_only'` 的纯文档仓自动排除出 `code-archdoc` 业务源码「未关联代码仓」统计与列表；
3. 实现对齐 `code-pipeline` 的双轨 CodeArts 写凭据体系：平台统一 Token 默认兜底 + 仓库级 AES-256-GCM 独立加密授权覆盖；
4. 扩展 `ReferenceDoc` 支持 Git 单向拉取镜像（`origin=git_synced`）与 `RefDoc Studio` 精修后一键提 MR 到对应文档仓（`POST /api/ref-docs/:id/submit-mr`）。

---

## 2. 数据模型增量（22 → 24 张 `archdoc_*` 自有表）

- `archdoc_scope_doc_repos`（`models.ScopeDocRepoBinding`）：作用域文档仓绑定、目录、分支、同步模式（`git_ssot` | `platform_mr`）、仓库角色（`docs_only` | `mixed`）、自动索引开关及最近同步状态；
- `archdoc_repo_git_auths`（`models.RepoGitAuth`）：仓库级独立 CodeArts 授权（`token_enc` AES-256-GCM 密文落库、`token_masked` 脱敏展示、可选 `base_url_override` / `project_id_override`）；
- `archdoc_reference_docs` 增量字段：`origin`、`source_repo_id`、`source_ref`、`source_path`、`source_commit_sha`、`last_synced_at`、`last_mr_url`、`last_mr_iid`、`last_mr_branch`（全带默认向后兼容值）。

---

## 3. RESTful API 清单

| 方法与路径 | 说明 | RBAC 守卫 |
| :--- | :--- | :--- |
| `GET /api/doc-repos` | 获取全部显式作用域文档仓绑定 | 登录态 |
| `GET /api/doc-repos/effective` | 解析指定作用域生效文档仓（含向上继承） | 登录态 |
| `PUT /api/doc-repos/binding` | 创建/更新作用域文档仓绑定 | `CheckArchScopeWritePermission` |
| `DELETE /api/doc-repos/binding` | 移除显式绑定（回退继承上级） | `CheckArchScopeWritePermission` |
| `POST /api/doc-repos/sync` | 单向拉取同步文档仓 Markdown 至 `ReferenceDoc`（可选触发 ADR-13 索引） | `CheckArchScopeWritePermission` |
| `GET /api/doc-repos/candidates` | 列出平台活跃仓库供文档仓绑定选择 | 登录态 |
| `GET /api/git-auth/repos` | 查询平台默认 CodeArts 状态及可见仓库级授权 | 登录态（非管理员仅看有写权仓） |
| `PUT /api/git-auth/repos/:repo_id` | 配置/更新仓库级独立加密授权 | 管理员或仓库写权限 |
| `DELETE /api/git-auth/repos/:repo_id` | 删除仓库级独立授权（回退平台默认） | 管理员或仓库写权限 |
| `POST /api/git-auth/repos/:repo_id/test` | 验证仓库 CodeArts 连通性与鉴权 | 管理员或仓库写权限 |
| `POST /api/ref-docs/:id/submit-mr` | 将 `RefDoc Studio` 精修内容提 MR 至对应文档仓 | 归属作用域写权限 |

---

## 4. 安全与架构红线

- `pkg/security/aesgcm.go` 仅依赖 Go 标准库，禁止在日志、审计快照与 API 出参中泄露明文 Token；
- `doc_root_path` 与 `target_path` 强制经 `sandbox.NormalizeSubdir` 防路径穿越；
- 拉取同步与提 MR 均强制经过 `pkg/refdoc.ValidateGate` 凭据/Base64 大图门禁；
- 提 MR 强制使用 `archdoc/refdoc/*` 机器人分支，严禁直推 `main`/`master`。

---

## 5. 验收测试矩阵

- `pkg/security/aesgcm_test.go`：密钥派生、加密解密往返、篡改检测、错密钥拒绝；
- `services/doc_repo_service_test.go`：四级树继承解析、双轨凭据解析与脱敏、Git 拉取同步全生命周期（新建/更新/幂等/消失归档/凭据拦截跳过）、`SubmitRefDocMR`（含未配置/凭据硬阻断/幂等分支）、`docs_only` 排除；
- `handlers/doc_repo_test.go`：全部 11 个接口端到端校验（正常、400 路径穿越、403 越权、422 门禁拦截与未配置）；
- 全量门禁：`make test && make lint && make build-all` 零警告通过。
