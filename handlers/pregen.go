package handlers

import (
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"code-archdoc/config"
	"code-archdoc/models"
	"code-archdoc/pkg/sandbox"
	"code-archdoc/services"
	commonAudit "code-common/backend/audit"
	commonModels "code-common/backend/models"

	"github.com/gin-gonic/gin"
)

// GetActivePreGenSession 查询本人在目标作用域下最近 1 条未完成引导共创草稿（GET /api/pregen-sessions/active）。
func (h *AppHandlers) GetActivePreGenSession(c *gin.Context) {
	user, ok := CurrentUserFromContext(c)
	if !ok {
		WriteError(c, http.StatusUnauthorized, ErrCodeUnauthorized, "未登录或会话已失效", nil)
		return
	}
	repoIDVal, err := strconv.ParseUint(strings.TrimSpace(c.Query("repo_id")), 10, 64)
	if err != nil || repoIDVal == 0 {
		WriteError(c, http.StatusBadRequest, ErrCodeInvalidPreGenParam, "repo_id 必须为正整数", nil)
		return
	}
	subdir := c.Query("subdirectory")
	refName := strings.TrimSpace(c.Query("ref_name"))
	docTypeSlug := strings.TrimSpace(c.Query("doc_type_slug"))

	vo, svcErr := h.preGenSvc.GetActiveDraft(c.Request.Context(), user, uint(repoIDVal), subdir, refName, docTypeSlug)
	if svcErr != nil {
		writePreGenError(c, svcErr, "查询未完成引导共创草稿失败")
		return
	}
	c.JSON(http.StatusOK, gin.H{"session": vo})
}

// CreatePreGenSession 创建引导共创会话草稿（POST /api/pregen-sessions -> 201）。
func (h *AppHandlers) CreatePreGenSession(c *gin.Context) {
	var req services.CreatePreGenSessionRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		WriteError(c, http.StatusBadRequest, ErrCodeInvalidPreGenParam, "请求体 JSON 格式非法", nil)
		return
	}
	if req.RepoID == 0 {
		WriteError(c, http.StatusBadRequest, ErrCodeInvalidPreGenParam, "repo_id 必须为正整数", nil)
		return
	}

	user, normSubdir, ok := h.CheckScopeWriteOrAbort(c, req.RepoID, req.Subdirectory)
	if !ok {
		return
	}
	req.Subdirectory = normSubdir

	vo, err := h.preGenSvc.CreateSession(c.Request.Context(), user, req)
	if err != nil {
		writePreGenError(c, err, "创建引导共创会话失败")
		return
	}

	commonAudit.SetAuditContext(
		c,
		config.ModuleKey,
		"create",
		commonModels.AuditLevelP1,
		fmt.Sprintf("创建引导共创会话 #%d (repo=#%d, subdir=%q, ref=%s, doc_type=%s, intent=%s)",
			vo.ID, vo.RepoID, vo.Subdirectory, vo.RefName, vo.DocTypeSlug, vo.IntentKind),
		"pregen_session",
		strconv.FormatUint(uint64(vo.ID), 10),
		fmt.Sprintf("pregen#%d", vo.ID),
		nil,
		gin.H{
			"session_id":    vo.ID,
			"repo_id":       vo.RepoID,
			"subdirectory":  vo.Subdirectory,
			"ref_name":      vo.RefName,
			"doc_type_slug": vo.DocTypeSlug,
			"intent_kind":   vo.IntentKind,
			"status":        vo.Status,
		},
	)

	c.JSON(http.StatusCreated, vo)
}

// GetPreGenSession 查询引导共创会话详情（GET /api/pregen-sessions/:id）：
// 双态权限切分：未确认态仅创建者/管理员可读；confirmed 态对具备作用域读权限的审阅人只读开放。
func (h *AppHandlers) GetPreGenSession(c *gin.Context) {
	user, ok := CurrentUserFromContext(c)
	if !ok {
		WriteError(c, http.StatusUnauthorized, ErrCodeUnauthorized, "未登录或会话已失效", nil)
		return
	}
	id, valid := parsePreGenSessionID(c)
	if !valid {
		return
	}

	vo, err := h.preGenSvc.GetSession(c.Request.Context(), user, id)
	if err != nil {
		writePreGenError(c, err, "查询引导共创会话失败")
		return
	}
	c.JSON(http.StatusOK, vo)
}

// PatchPreGenSession 防抖暂存引导共创草稿（PATCH /api/pregen-sessions/:id）：强制过 Gate 4，免写 commonAudit 防高频防抖撑爆审计表。
func (h *AppHandlers) PatchPreGenSession(c *gin.Context) {
	// ADR-16 D-6.2：明确跳过 commonAudit 写入
	c.Set(commonAudit.ContextAuditSkip, true)

	user, ok := CurrentUserFromContext(c)
	if !ok {
		WriteError(c, http.StatusUnauthorized, ErrCodeUnauthorized, "未登录或会话已失效", nil)
		return
	}
	id, valid := parsePreGenSessionID(c)
	if !valid {
		return
	}

	// 先读取并校验作用域写权限
	existing, gErr := h.preGenSvc.GetSession(c.Request.Context(), user, id)
	if gErr != nil {
		writePreGenError(c, gErr, "加载引导共创会话失败")
		return
	}
	if _, _, allowed := h.CheckScopeWriteOrAbort(c, existing.RepoID, existing.Subdirectory); !allowed {
		return
	}

	var rawMap map[string]json.RawMessage
	if err := c.ShouldBindJSON(&rawMap); err != nil {
		WriteError(c, http.StatusBadRequest, ErrCodeInvalidPreGenParam, "请求体 JSON 格式非法", nil)
		return
	}
	rawBytes, _ := json.Marshal(rawMap)
	var req services.UpdatePreGenDraftRequest
	if err := json.Unmarshal(rawBytes, &req); err != nil {
		WriteError(c, http.StatusBadRequest, ErrCodeInvalidPreGenParam, "草稿字段格式非法", nil)
		return
	}
	if _, hasExcl := rawMap["exclude_ref_doc_ids"]; hasExcl {
		req.HasExcludeRefIDs = true
	}
	if _, hasAns := rawMap["draft_answers"]; hasAns {
		req.HasDraftAnswers = true
	}

	vo, err := h.preGenSvc.UpdateDraft(c.Request.Context(), user, id, req)
	if err != nil {
		writePreGenError(c, err, "暂存引导共创草稿失败")
		return
	}
	c.JSON(http.StatusOK, vo)
}

// AnalyzePreGenSession 发起代码/参考文档预分析或增量追问（POST /api/pregen-sessions/:id/analyze -> SSE）。
func (h *AppHandlers) AnalyzePreGenSession(c *gin.Context) {
	user, ok := CurrentUserFromContext(c)
	if !ok {
		WriteError(c, http.StatusUnauthorized, ErrCodeUnauthorized, "未登录或会话已失效", nil)
		return
	}
	id, valid := parsePreGenSessionID(c)
	if !valid {
		return
	}

	existing, gErr := h.preGenSvc.GetSession(c.Request.Context(), user, id)
	if gErr != nil {
		writePreGenError(c, gErr, "加载引导共创会话失败")
		return
	}
	if _, _, allowed := h.CheckScopeWriteOrAbort(c, existing.RepoID, existing.Subdirectory); !allowed {
		return
	}

	var req services.AnalyzePreGenRequest
	if c.Request.ContentLength > 0 {
		if err := c.ShouldBindJSON(&req); err != nil {
			WriteError(c, http.StatusBadRequest, ErrCodeInvalidPreGenParam, "请求体 JSON 格式非法", nil)
			return
		}
	}

	prep, err := h.preGenSvc.PrepareAnalyze(c.Request.Context(), user, id, req)
	if err != nil {
		writePreGenError(c, err, "启动引导预分析失败")
		return
	}

	commonAudit.SetAuditContext(
		c,
		config.ModuleKey,
		"analyze",
		commonModels.AuditLevelP1,
		fmt.Sprintf("发起引导共创会话 #%d 预分析（第 %d 轮，doc_type=%s）",
			prep.Session.ID, prep.PrevRoundCount+1, prep.Session.DocTypeSlug),
		"pregen_session",
		strconv.FormatUint(uint64(prep.Session.ID), 10),
		fmt.Sprintf("pregen#%d", prep.Session.ID),
		nil,
		gin.H{
			"session_id":    prep.Session.ID,
			"repo_id":       prep.Session.RepoID,
			"subdirectory":  prep.Session.Subdirectory,
			"doc_type_slug": prep.Session.DocTypeSlug,
			"intent_kind":   prep.Session.IntentKind,
			"round":         prep.PrevRoundCount + 1,
		},
	)

	streamPreGenSSE(c, func(emit services.PreGenSSEEmitter) {
		h.preGenSvc.ExecuteAnalyzeStream(c.Request.Context(), prep, emit)
	})
}

// SynthesizePreGenSession 提交问答汇总生成可编辑《写作蓝图与设计契约》（POST /api/pregen-sessions/:id/synthesize -> SSE）。
func (h *AppHandlers) SynthesizePreGenSession(c *gin.Context) {
	user, ok := CurrentUserFromContext(c)
	if !ok {
		WriteError(c, http.StatusUnauthorized, ErrCodeUnauthorized, "未登录或会话已失效", nil)
		return
	}
	id, valid := parsePreGenSessionID(c)
	if !valid {
		return
	}

	existing, gErr := h.preGenSvc.GetSession(c.Request.Context(), user, id)
	if gErr != nil {
		writePreGenError(c, gErr, "加载引导共创会话失败")
		return
	}
	if _, _, allowed := h.CheckScopeWriteOrAbort(c, existing.RepoID, existing.Subdirectory); !allowed {
		return
	}

	var req services.SynthesizePreGenRequest
	if c.Request.ContentLength > 0 {
		if err := c.ShouldBindJSON(&req); err != nil {
			WriteError(c, http.StatusBadRequest, ErrCodeInvalidPreGenParam, "请求体 JSON 格式非法", nil)
			return
		}
	}

	prep, err := h.preGenSvc.PrepareSynthesize(c.Request.Context(), user, id, req)
	if err != nil {
		writePreGenError(c, err, "启动写作蓝图汇总失败")
		return
	}

	commonAudit.SetAuditContext(
		c,
		config.ModuleKey,
		"synthesize",
		commonModels.AuditLevelP1,
		fmt.Sprintf("整理引导共创会话 #%d 写作蓝图（doc_type=%s）", prep.Session.ID, prep.Session.DocTypeSlug),
		"pregen_session",
		strconv.FormatUint(uint64(prep.Session.ID), 10),
		fmt.Sprintf("pregen#%d", prep.Session.ID),
		nil,
		gin.H{
			"session_id":    prep.Session.ID,
			"repo_id":       prep.Session.RepoID,
			"subdirectory":  prep.Session.Subdirectory,
			"doc_type_slug": prep.Session.DocTypeSlug,
			"intent_kind":   prep.Session.IntentKind,
		},
	)

	streamPreGenSSE(c, func(emit services.PreGenSSEEmitter) {
		h.preGenSvc.ExecuteSynthesizeStream(c.Request.Context(), prep, emit)
	})
}

// ConfirmPreGenSession 原子保存微调蓝图并创建关联异步 GenTask（POST /api/pregen-sessions/:id/confirm -> 202）。
func (h *AppHandlers) ConfirmPreGenSession(c *gin.Context) {
	user, ok := CurrentUserFromContext(c)
	if !ok {
		WriteError(c, http.StatusUnauthorized, ErrCodeUnauthorized, "未登录或会话已失效", nil)
		return
	}
	id, valid := parsePreGenSessionID(c)
	if !valid {
		return
	}

	existing, gErr := h.preGenSvc.GetSession(c.Request.Context(), user, id)
	if gErr != nil {
		writePreGenError(c, gErr, "加载引导共创会话失败")
		return
	}
	if _, _, allowed := h.CheckScopeWriteOrAbort(c, existing.RepoID, existing.Subdirectory); !allowed {
		return
	}

	var req services.ConfirmPreGenRequest
	if c.Request.ContentLength > 0 {
		if err := c.ShouldBindJSON(&req); err != nil {
			WriteError(c, http.StatusBadRequest, ErrCodeInvalidPreGenParam, "请求体 JSON 格式非法", nil)
			return
		}
	}

	res, err := h.preGenSvc.ConfirmSession(c.Request.Context(), user, id, req)
	if err != nil {
		writePreGenError(c, err, "确认蓝图并创建生成任务失败")
		return
	}

	commonAudit.SetAuditContext(
		c,
		config.ModuleKey,
		"confirm",
		commonModels.AuditLevelP1,
		fmt.Sprintf("确认引导共创会话 #%d 蓝图并触发正式生成任务 #%d (doc_type=%s)",
			res.Session.ID, res.Task.ID, res.Session.DocTypeSlug),
		"pregen_session",
		strconv.FormatUint(uint64(res.Session.ID), 10),
		fmt.Sprintf("pregen#%d", res.Session.ID),
		nil,
		gin.H{
			"session_id":        res.Session.ID,
			"repo_id":           res.Session.RepoID,
			"subdirectory":      res.Session.Subdirectory,
			"doc_type_slug":     res.Session.DocTypeSlug,
			"intent_kind":       res.Session.IntentKind,
			"status":            res.Session.Status,
			"generated_task_id": res.Task.ID,
		},
	)

	c.JSON(http.StatusAccepted, res)
}

// CancelPreGenSession 取消引导共创会话并中断活跃推理（POST /api/pregen-sessions/:id/cancel）。
func (h *AppHandlers) CancelPreGenSession(c *gin.Context) {
	user, ok := CurrentUserFromContext(c)
	if !ok {
		WriteError(c, http.StatusUnauthorized, ErrCodeUnauthorized, "未登录或会话已失效", nil)
		return
	}
	id, valid := parsePreGenSessionID(c)
	if !valid {
		return
	}

	vo, err := h.preGenSvc.CancelSession(c.Request.Context(), user, id)
	if err != nil {
		writePreGenError(c, err, "取消引导共创会话失败")
		return
	}

	commonAudit.SetAuditContext(
		c,
		config.ModuleKey,
		"cancel",
		commonModels.AuditLevelP1,
		fmt.Sprintf("取消引导共创会话 #%d (doc_type=%s)", vo.ID, vo.DocTypeSlug),
		"pregen_session",
		strconv.FormatUint(uint64(vo.ID), 10),
		fmt.Sprintf("pregen#%d", vo.ID),
		nil,
		gin.H{
			"session_id": vo.ID,
			"status":     vo.Status,
		},
	)

	c.JSON(http.StatusOK, vo)
}

func parsePreGenSessionID(c *gin.Context) (uint, bool) {
	idVal, err := strconv.ParseUint(strings.TrimSpace(c.Param("id")), 10, 64)
	if err != nil || idVal == 0 {
		WriteError(c, http.StatusBadRequest, ErrCodeInvalidPreGenParam, "id 必须为正整数", nil)
		return 0, false
	}
	return uint(idVal), true
}

func streamPreGenSSE(c *gin.Context, run func(emit services.PreGenSSEEmitter)) {
	w := c.Writer
	w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)

	flusher, canFlush := w.(http.Flusher)
	if canFlush {
		flusher.Flush()
	}

	var writeMu sync.Mutex
	emit := func(event string, payload any) error {
		if c.Request.Context().Err() != nil {
			return c.Request.Context().Err()
		}
		dataBytes, err := json.Marshal(payload)
		if err != nil {
			return err
		}
		writeMu.Lock()
		defer writeMu.Unlock()
		if _, wErr := fmt.Fprintf(w, "event: %s\ndata: %s\n\n", event, string(dataBytes)); wErr != nil {
			return wErr
		}
		if canFlush {
			flusher.Flush()
		}
		return nil
	}

	stopHeartbeat := make(chan struct{})
	var hbWG sync.WaitGroup
	hbWG.Add(1)
	go func() {
		defer hbWG.Done()
		ticker := time.NewTicker(15 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-stopHeartbeat:
				return
			case <-c.Request.Context().Done():
				return
			case <-ticker.C:
				writeMu.Lock()
				_, _ = fmt.Fprint(w, ": keepalive\n\n")
				if canFlush {
					flusher.Flush()
				}
				writeMu.Unlock()
			}
		}
	}()

	run(emit)
	close(stopHeartbeat)
	hbWG.Wait()
}

func writePreGenError(c *gin.Context, err error, fallback string) {
	var secErr *services.PreGenSecretBlockedError
	var engErr *services.EngineUnavailableError
	switch {
	case errors.As(err, &secErr):
		WriteError(c, http.StatusUnprocessableEntity, ErrCodePreGenSecretBlocked, secErr.Error(), gin.H{
			"findings": secErr.Findings,
		})
	case errors.Is(err, services.ErrPreGenSecretBlocked):
		WriteError(c, http.StatusUnprocessableEntity, ErrCodePreGenSecretBlocked, err.Error(), nil)
	case errors.Is(err, services.ErrPreGenMaxRoundsExceeded):
		WriteError(c, http.StatusBadRequest, ErrCodePreGenMaxRoundsExceeded, err.Error(), nil)
	case errors.Is(err, services.ErrInvalidPreGenParam):
		WriteError(c, http.StatusBadRequest, ErrCodeInvalidPreGenParam, err.Error(), nil)
	case errors.Is(err, sandbox.ErrInvalidSubdir):
		WriteError(c, http.StatusBadRequest, ErrCodeInvalidSubdir, err.Error(), nil)
	case errors.Is(err, services.ErrDocTypeInactive):
		WriteError(c, http.StatusBadRequest, ErrCodeDocTypeInactive, err.Error(), nil)
	case errors.Is(err, services.ErrInvalidTaskParam):
		WriteError(c, http.StatusBadRequest, ErrCodeInvalidPreGenParam, err.Error(), nil)
	case errors.Is(err, services.ErrPreGenForbidden):
		WriteError(c, http.StatusForbidden, ErrCodeForbidden, err.Error(), nil)
	case errors.Is(err, models.ErrNotFound):
		WriteError(c, http.StatusNotFound, ErrCodeNotFound, "目标引导共创会话或仓库不存在", nil)
	case errors.Is(err, services.ErrPreGenBusyConflict):
		WriteError(c, http.StatusConflict, ErrCodePreGenBusyConflict, err.Error(), nil)
	case errors.Is(err, services.ErrPreGenConfirmedImmutable):
		WriteError(c, http.StatusConflict, ErrCodeConflict, err.Error(), nil)
	case errors.Is(err, services.ErrQueueFull):
		WriteError(c, http.StatusTooManyRequests, ErrCodeQueueFull, err.Error(), nil)
	case errors.As(err, &engErr):
		WriteError(c, http.StatusServiceUnavailable, ErrCodeEngineUnavailable, engErr.Error(), gin.H{
			"engine": engErr.Engine,
			"reason": engErr.Reason,
		})
	default:
		log.Printf("[%s] %s: %v", config.ServiceName, fallback, err)
		WriteError(c, http.StatusInternalServerError, ErrCodeInternalError, fallback, nil)
	}
}
