package handlers

import (
	"errors"
	"fmt"
	"log"
	"net/http"

	"code-archdoc/config"
	"code-archdoc/pkg/agent"
	"code-archdoc/services"
	commonAudit "code-common/backend/audit"
	commonModels "code-common/backend/models"

	"github.com/gin-gonic/gin"
)

type updateOpenCodeDefaultModelReq struct {
	DefaultModel string `json:"default_model"`
}

// GetOpenCodeModels 获取托管 OpenCode 实时可用模型列表与默认模型配置（GET /api/opencode/models）。
func (h *AppHandlers) GetOpenCodeModels(c *gin.Context) {
	if h.ocModelSvc == nil {
		WriteError(c, http.StatusServiceUnavailable, ErrCodeEngineUnavailable, "OpenCode 模型服务未初始化", nil)
		return
	}
	catalog, err := h.ocModelSvc.GetModelCatalog(c.Request.Context())
	if err != nil {
		log.Printf("[%s] 获取 OpenCode 可用模型列表失败: %v", config.ServiceName, err)
		WriteError(c, http.StatusInternalServerError, ErrCodeInternalError, "获取可用模型列表失败", nil)
		return
	}
	c.JSON(http.StatusOK, catalog)
}

// UpdateOpenCodeDefaultModel 设置平台级默认 OpenCode 模型（PUT /api/admin/opencode/default-model）。
func (h *AppHandlers) UpdateOpenCodeDefaultModel(c *gin.Context) {
	if h.ocModelSvc == nil {
		WriteError(c, http.StatusServiceUnavailable, ErrCodeEngineUnavailable, "OpenCode 模型服务未初始化", nil)
		return
	}
	var req updateOpenCodeDefaultModelReq
	if err := c.ShouldBindJSON(&req); err != nil {
		WriteError(c, http.StatusBadRequest, ErrCodeInvalidParam, "请求体 JSON 格式非法", nil)
		return
	}
	prev, next, err := h.ocModelSvc.SetDefaultModel(req.DefaultModel)
	if err != nil {
		if errors.Is(err, services.ErrInvalidOpenCodeModel) {
			WriteError(c, http.StatusBadRequest, ErrCodeInvalidParam, err.Error(), nil)
			return
		}
		log.Printf("[%s] 保存 OpenCode 默认模型失败: %v", config.ServiceName, err)
		WriteError(c, http.StatusInternalServerError, ErrCodeInternalError, "保存默认模型失败", nil)
		return
	}

	desc := "恢复 OpenCode 默认模型为跟随宿主机 opencode.json"
	if next != "" {
		desc = fmt.Sprintf("设置平台全局默认 OpenCode 模型为 %s", next)
	}
	commonAudit.SetAuditContext(
		c,
		config.ModuleKey,
		"update",
		commonModels.AuditLevelP0,
		desc,
		"opencode_model",
		"default",
		"OpenCode 全局默认模型",
		map[string]any{"default_model": prev},
		map[string]any{"default_model": next},
	)

	catalog, catErr := h.ocModelSvc.GetModelCatalog(c.Request.Context())
	if catErr != nil {
		c.JSON(http.StatusOK, gin.H{"configured_default": next})
		return
	}
	c.JSON(http.StatusOK, catalog)
}

// ReloadOpenCodeModels 平滑重载托管 opencode serve 以加载宿主机最新 opencode.json（POST /api/admin/opencode/reload）。
func (h *AppHandlers) ReloadOpenCodeModels(c *gin.Context) {
	if h.ocModelSvc == nil {
		WriteError(c, http.StatusServiceUnavailable, ErrCodeEngineUnavailable, "OpenCode 模型服务未初始化", nil)
		return
	}
	catalog, err := h.ocModelSvc.ReloadRuntime(c.Request.Context())
	if err != nil {
		if errors.Is(err, agent.ErrRunnerUnavailable) {
			WriteError(c, http.StatusServiceUnavailable, ErrCodeEngineUnavailable, "OpenCode 运行时不可用: "+err.Error(), nil)
			return
		}
		log.Printf("[%s] 重载 OpenCode 运行时失败: %v", config.ServiceName, err)
		WriteError(c, http.StatusInternalServerError, ErrCodeInternalError, "重载 OpenCode 运行时失败: "+err.Error(), nil)
		return
	}
	c.JSON(http.StatusOK, catalog)
}
