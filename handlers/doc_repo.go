package handlers

import (
	"errors"
	"fmt"
	"log"
	"net/http"
	"strconv"
	"strings"

	"code-archdoc/config"
	"code-archdoc/models"
	"code-archdoc/pkg/sandbox"
	"code-archdoc/services"
	commonAudit "code-common/backend/audit"
	commonModels "code-common/backend/models"

	"github.com/gin-gonic/gin"
)

func parseOptionalArchElementIDQuery(c *gin.Context) (*uint, bool) {
	raw := strings.TrimSpace(c.Query("arch_element_id"))
	if raw == "" {
		return nil, true
	}
	v, err := strconv.ParseUint(raw, 10, 64)
	if err != nil || v == 0 {
		WriteError(c, http.StatusBadRequest, ErrCodeInvalidParam, "arch_element_id 必须为正整数", nil)
		return nil, false
	}
	id := uint(v)
	return &id, true
}

func writeDocRepoError(c *gin.Context, action string, err error) {
	var gateErr *services.RefDocGateError
	switch {
	case errors.As(err, &gateErr) && gateErr.Failure != nil:
		WriteError(c, gateErr.Failure.HTTPStatus, gateErr.Failure.Code, gateErr.Failure.Message, gateErr.Failure.Details)
	case errors.Is(err, models.ErrDocRepoNotConfigured):
		WriteError(c, http.StatusUnprocessableEntity, ErrCodeDocRepoNotConfigured, err.Error(), nil)
	case errors.Is(err, models.ErrGitAuthNotConfigured):
		WriteError(c, http.StatusUnprocessableEntity, ErrCodeGitAuthNotConfigured, err.Error(), nil)
	case errors.Is(err, models.ErrGitProviderFailed):
		WriteError(c, http.StatusBadGateway, ErrCodeGitProviderError, err.Error(), nil)
	case errors.Is(err, sandbox.ErrInvalidSubdir):
		WriteError(c, http.StatusBadRequest, ErrCodeInvalidSubdir, err.Error(), nil)
	case errors.Is(err, services.ErrInvalidDocRepoParam), errors.Is(err, services.ErrInvalidRefDocParam):
		WriteError(c, http.StatusBadRequest, ErrCodeInvalidParam, err.Error(), nil)
	case errors.Is(err, services.ErrDocRepoForbidden), errors.Is(err, services.ErrRefDocForbidden):
		WriteError(c, http.StatusForbidden, ErrCodeForbidden, err.Error(), nil)
	case errors.Is(err, models.ErrNotFound):
		WriteError(c, http.StatusNotFound, ErrCodeNotFound, "目标作用域绑定、文档或仓库不存在", nil)
	default:
		log.Printf("[%s] %s失败: %v", config.ServiceName, action, err)
		WriteError(c, http.StatusInternalServerError, ErrCodeInternalError, action+"失败", nil)
	}
}

// ListScopeDocRepos 返回全部显式作用域文档仓绑定（GET /api/doc-repos）。
func (h *AppHandlers) ListScopeDocRepos(c *gin.Context) {
	user, ok := CurrentUserFromContext(c)
	if !ok {
		WriteError(c, http.StatusUnauthorized, ErrCodeUnauthorized, "未登录或会话已失效", nil)
		return
	}
	items, err := h.docRepoSvc.ListScopeDocRepos(c.Request.Context(), user)
	if err != nil {
		writeDocRepoError(c, "查询作用域文档仓绑定", err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"items": items})
}

// GetEffectiveDocRepo 解析指定作用域生效的文档仓配置（含向上继承）（GET /api/doc-repos/effective）。
func (h *AppHandlers) GetEffectiveDocRepo(c *gin.Context) {
	user, ok := CurrentUserFromContext(c)
	if !ok {
		WriteError(c, http.StatusUnauthorized, ErrCodeUnauthorized, "未登录或会话已失效", nil)
		return
	}
	archID, ok := parseOptionalArchElementIDQuery(c)
	if !ok {
		return
	}
	vo, err := h.docRepoSvc.ResolveEffectiveDocRepo(c.Request.Context(), user, c.Query("scope_level"), archID)
	if err != nil {
		writeDocRepoError(c, "解析生效文档仓", err)
		return
	}
	c.JSON(http.StatusOK, vo)
}

// ListCandidateDocRepos 列出平台活跃仓库供文档仓绑定选择（GET /api/doc-repos/candidates）。
func (h *AppHandlers) ListCandidateDocRepos(c *gin.Context) {
	user, ok := CurrentUserFromContext(c)
	if !ok {
		WriteError(c, http.StatusUnauthorized, ErrCodeUnauthorized, "未登录或会话已失效", nil)
		return
	}
	items, err := h.docRepoSvc.ListCandidateRepos(c.Request.Context(), user, c.Query("search"))
	if err != nil {
		writeDocRepoError(c, "查询候选文档仓列表", err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"items": items})
}

// UpsertScopeDocRepo 创建或更新作用域文档仓绑定（PUT /api/doc-repos/binding）。
func (h *AppHandlers) UpsertScopeDocRepo(c *gin.Context) {
	user, ok := CurrentUserFromContext(c)
	if !ok {
		WriteError(c, http.StatusUnauthorized, ErrCodeUnauthorized, "未登录或会话已失效", nil)
		return
	}
	var req services.UpsertScopeDocRepoRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		WriteError(c, http.StatusBadRequest, ErrCodeInvalidParam, "请求体 JSON 格式非法", nil)
		return
	}
	vo, auditSnap, err := h.docRepoSvc.UpsertScopeDocRepo(c.Request.Context(), user, req)
	if err != nil {
		writeDocRepoError(c, "保存作用域文档仓绑定", err)
		return
	}
	commonAudit.SetAuditContext(
		c,
		config.ModuleKey,
		"upsert",
		commonModels.AuditLevelP1,
		fmt.Sprintf("配置作用域 %s 文档仓绑定 -> repo#%d (%s)", vo.ScopeKey, vo.RepoID, vo.DocRootPath),
		"scope_doc_repo",
		vo.ScopeKey,
		vo.ScopeLabel,
		nil,
		auditSnap,
	)
	c.JSON(http.StatusOK, vo)
}

// DeleteScopeDocRepo 删除显式作用域文档仓绑定（DELETE /api/doc-repos/binding）。
func (h *AppHandlers) DeleteScopeDocRepo(c *gin.Context) {
	user, ok := CurrentUserFromContext(c)
	if !ok {
		WriteError(c, http.StatusUnauthorized, ErrCodeUnauthorized, "未登录或会话已失效", nil)
		return
	}
	archID, ok := parseOptionalArchElementIDQuery(c)
	if !ok {
		return
	}
	snap, err := h.docRepoSvc.DeleteScopeDocRepo(c.Request.Context(), user, c.Query("scope_level"), archID)
	if err != nil {
		writeDocRepoError(c, "删除作用域文档仓绑定", err)
		return
	}
	commonAudit.SetAuditContext(
		c,
		config.ModuleKey,
		"delete",
		commonModels.AuditLevelP1,
		fmt.Sprintf("移除作用域 %s 显式文档仓绑定（回退继承上级）", snap.ScopeKey),
		"scope_doc_repo",
		snap.ScopeKey,
		snap.ScopeKey,
		snap,
		nil,
	)
	c.JSON(http.StatusOK, gin.H{"deleted": true, "scope_key": snap.ScopeKey})
}

type syncScopeDocRepoReq struct {
	ScopeLevel    string `json:"scope_level"`
	ArchElementID *uint  `json:"arch_element_id"`
}

// SyncScopeDocRepo 单向拉取文档仓 Markdown 到 ReferenceDoc（POST /api/doc-repos/sync）。
func (h *AppHandlers) SyncScopeDocRepo(c *gin.Context) {
	user, ok := CurrentUserFromContext(c)
	if !ok {
		WriteError(c, http.StatusUnauthorized, ErrCodeUnauthorized, "未登录或会话已失效", nil)
		return
	}
	var req syncScopeDocRepoReq
	if err := c.ShouldBindJSON(&req); err != nil {
		WriteError(c, http.StatusBadRequest, ErrCodeInvalidParam, "请求体 JSON 格式非法", nil)
		return
	}
	res, snap, err := h.docRepoSvc.SyncScopeDocRepo(c.Request.Context(), user, req.ScopeLevel, req.ArchElementID)
	if err != nil {
		writeDocRepoError(c, "同步文档仓参考文档", err)
		return
	}
	commonAudit.SetAuditContext(
		c,
		config.ModuleKey,
		"sync",
		commonModels.AuditLevelP1,
		fmt.Sprintf("同步作用域 %s 文档仓 repo#%d (%s)：新增 %d / 更新 %d / 不变 %d / 归档 %d",
			res.ScopeKey, res.RepoID, res.Branch, res.CreatedCount, res.UpdatedCount, res.UnchangedCount, res.ArchivedCount),
		"scope_doc_repo",
		res.ScopeKey,
		res.RepoName,
		nil,
		snap,
	)
	c.JSON(http.StatusOK, res)
}

// GetGitAuthOverview 返回平台默认 CodeArts 凭据状态及仓库级独立授权（全脱敏）（GET /api/git-auth/repos）。
func (h *AppHandlers) GetGitAuthOverview(c *gin.Context) {
	user, ok := CurrentUserFromContext(c)
	if !ok {
		WriteError(c, http.StatusUnauthorized, ErrCodeUnauthorized, "未登录或会话已失效", nil)
		return
	}
	ov, err := h.docRepoSvc.GetGitAuthOverview(c.Request.Context(), user)
	if err != nil {
		writeDocRepoError(c, "查询 Git 授权配置", err)
		return
	}
	c.JSON(http.StatusOK, ov)
}

// UpsertRepoGitAuth 配置/更新仓库级独立 CodeArts 加密写授权（PUT /api/git-auth/repos/:repo_id）。
func (h *AppHandlers) UpsertRepoGitAuth(c *gin.Context) {
	user, ok := CurrentUserFromContext(c)
	if !ok {
		WriteError(c, http.StatusUnauthorized, ErrCodeUnauthorized, "未登录或会话已失效", nil)
		return
	}
	repoID, ok := parseRefDocIDParam(c, "repo_id")
	if !ok {
		return
	}
	var req services.UpsertRepoGitAuthRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		WriteError(c, http.StatusBadRequest, ErrCodeInvalidParam, "请求体 JSON 格式非法", nil)
		return
	}
	vo, snap, err := h.docRepoSvc.UpsertRepoGitAuth(c.Request.Context(), user, repoID, req)
	if err != nil {
		writeDocRepoError(c, "保存仓库 Git 授权", err)
		return
	}
	commonAudit.SetAuditContext(
		c,
		config.ModuleKey,
		"upsert",
		commonModels.AuditLevelP0,
		fmt.Sprintf("更新仓库 #%d (%s) 独立 CodeArts 写授权 (enabled=%v, token_changed=%v)", vo.RepoID, vo.RepoName, vo.IsEnabled, snap.TokenChanged),
		"repo_git_auth",
		strconv.FormatUint(uint64(vo.RepoID), 10),
		vo.RepoName,
		nil,
		snap,
	)
	c.JSON(http.StatusOK, vo)
}

// DeleteRepoGitAuth 删除仓库级独立授权（回退平台统一 Token）（DELETE /api/git-auth/repos/:repo_id）。
func (h *AppHandlers) DeleteRepoGitAuth(c *gin.Context) {
	user, ok := CurrentUserFromContext(c)
	if !ok {
		WriteError(c, http.StatusUnauthorized, ErrCodeUnauthorized, "未登录或会话已失效", nil)
		return
	}
	repoID, ok := parseRefDocIDParam(c, "repo_id")
	if !ok {
		return
	}
	snap, err := h.docRepoSvc.DeleteRepoGitAuth(c.Request.Context(), user, repoID)
	if err != nil {
		writeDocRepoError(c, "删除仓库 Git 授权", err)
		return
	}
	commonAudit.SetAuditContext(
		c,
		config.ModuleKey,
		"delete",
		commonModels.AuditLevelP0,
		fmt.Sprintf("移除仓库 #%d 独立 CodeArts 写授权（回退平台默认）", repoID),
		"repo_git_auth",
		strconv.FormatUint(uint64(repoID), 10),
		strconv.FormatUint(uint64(repoID), 10),
		snap,
		nil,
	)
	c.JSON(http.StatusOK, gin.H{"deleted": true, "repo_id": repoID})
}

// TestRepoGitAuth 探测仓库当前生效的 CodeArts 凭据连通性（POST /api/git-auth/repos/:repo_id/test）。
func (h *AppHandlers) TestRepoGitAuth(c *gin.Context) {
	user, ok := CurrentUserFromContext(c)
	if !ok {
		WriteError(c, http.StatusUnauthorized, ErrCodeUnauthorized, "未登录或会话已失效", nil)
		return
	}
	repoID, ok := parseRefDocIDParam(c, "repo_id")
	if !ok {
		return
	}
	res, err := h.docRepoSvc.TestRepoGitAuth(c.Request.Context(), user, repoID)
	if err != nil {
		writeDocRepoError(c, "探测仓库 Git 授权", err)
		return
	}
	c.JSON(http.StatusOK, res)
}

// SubmitRefDocMR 将 RefDoc Studio 精修内容一键提交 MR 至对应文档仓（POST /api/ref-docs/:id/submit-mr）。
func (h *AppHandlers) SubmitRefDocMR(c *gin.Context) {
	user, ok := CurrentUserFromContext(c)
	if !ok {
		WriteError(c, http.StatusUnauthorized, ErrCodeUnauthorized, "未登录或会话已失效", nil)
		return
	}
	docID, ok := parseRefDocIDParam(c, "id")
	if !ok {
		return
	}
	var req services.SubmitRefDocMRRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		WriteError(c, http.StatusBadRequest, ErrCodeInvalidParam, "请求体 JSON 格式非法", nil)
		return
	}
	res, snap, err := h.docRepoSvc.SubmitRefDocMR(c.Request.Context(), user, docID, req)
	if err != nil {
		writeDocRepoError(c, "提交参考文档 MR", err)
		return
	}
	commonAudit.SetAuditContext(
		c,
		config.ModuleKey,
		"submit_mr",
		commonModels.AuditLevelP1,
		fmt.Sprintf("提交参考文档 #%d MR 至 %s (%s -> %s, mr=!%d)", res.DocID, res.RepoName, res.SourceBranch, res.TargetBranch, res.MRIID),
		"reference_doc",
		strconv.FormatUint(uint64(res.DocID), 10),
		res.TargetPath,
		nil,
		snap,
	)
	c.JSON(http.StatusOK, res)
}
