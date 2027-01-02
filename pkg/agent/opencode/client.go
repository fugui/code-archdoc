package opencode

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"code-archdoc/pkg/agent"
	"code-archdoc/pkg/security"
	"code-archdoc/pkg/verifier"
)

// ClientConfig 配置连接单个常驻 opencode serve 实例的参数。
type ClientConfig struct {
	BaseURL     string
	Password    string
	InstanceGen int64
	HTTPClient  *http.Client
}

// ServeClient 实现 agent.AgentRunner，封装 opencode v2.4.1+ HTTP + SSE 协议。
type ServeClient struct {
	baseURL      string
	authHeader   string
	instanceGen  int64
	httpClient   *http.Client
	sseClient    *http.Client
	hub          *sseHub
	sessionLocks sync.Map // map[string]*sync.Mutex：同一会话内严格串行
	redactor     *security.SecretRedactor
}

// NewServeClient 创建单常驻 opencode serve 客户端。
func NewServeClient(cfg ClientConfig) *ServeClient {
	baseURL := strings.TrimRight(strings.TrimSpace(cfg.BaseURL), "/")
	authHeader := ""
	if cfg.Password != "" {
		authHeader = "Basic " + base64.StdEncoding.EncodeToString([]byte("opencode:"+cfg.Password))
	}
	httpClient := cfg.HTTPClient
	if httpClient == nil {
		httpClient = &http.Client{Timeout: 60 * time.Second}
	}
	sseClient := &http.Client{} // SSE 长连接无整体 Request Timeout
	return &ServeClient{
		baseURL:     baseURL,
		authHeader:  authHeader,
		instanceGen: cfg.InstanceGen,
		httpClient:  httpClient,
		sseClient:   sseClient,
		hub:         newSSEHub(baseURL, authHeader, sseClient),
		redactor:    security.NewSecretRedactor(),
	}
}

func (c *ServeClient) Name() string { return "opencode" }

func (c *ServeClient) InstanceGen() int64 { return c.instanceGen }

func (c *ServeClient) Close() {
	if c.hub != nil {
		c.hub.Close()
	}
}

func (c *ServeClient) lockSession(sessionID string) *sync.Mutex {
	v, _ := c.sessionLocks.LoadOrStore(sessionID, &sync.Mutex{})
	return v.(*sync.Mutex)
}

// HealthCheck 探测 GET /api/info 与 GET /api/agent（绝不探测或暴露 /api/config）。
func (c *ServeClient) HealthCheck(ctx context.Context) agent.HealthStatus {
	st := agent.HealthStatus{
		RunnerName:  c.Name(),
		InstanceGen: c.instanceGen,
	}
	if c.baseURL == "" {
		st.Reason = "opencode serve 未配置"
		return st
	}
	probeCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()

	var info struct {
		Version string `json:"version"`
	}
	if err := c.doJSON(probeCtx, http.MethodGet, "/api/info", nil, &info); err != nil {
		st.Reason = fmt.Sprintf("探测 /api/info 失败: %v", err)
		return st
	}
	var rawAgents json.RawMessage
	if err := c.doJSON(probeCtx, http.MethodGet, "/api/agent", nil, &rawAgents); err != nil {
		st.Reason = fmt.Sprintf("探测 /api/agent 失败: %v", err)
		return st
	}
	if err := validateAgentsPayload(rawAgents); err != nil {
		st.Reason = fmt.Sprintf("探测 /api/agent 失败: %v", err)
		return st
	}
	st.Available = true
	st.Version = info.Version
	return st
}

// validateAgentsPayload 兼容 v2.4.1 裸数组 [] 与 v2.6.7 包装对象 {"location": ..., "data": [...]}，
// 并确保受控只读 Agent archdoc-readonly-docgen 已加载就绪。
func validateAgentsPayload(raw json.RawMessage) error {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return fmt.Errorf("响应为空")
	}
	var listRaw json.RawMessage
	if trimmed[0] == '[' {
		listRaw = trimmed
	} else {
		var wrapped struct {
			Data json.RawMessage `json:"data"`
		}
		if err := json.Unmarshal(trimmed, &wrapped); err != nil {
			return err
		}
		dataTrimmed := bytes.TrimSpace(wrapped.Data)
		if len(dataTrimmed) == 0 || bytes.Equal(dataTrimmed, []byte("null")) {
			return fmt.Errorf("响应缺少 data 数组字段")
		}
		listRaw = dataTrimmed
	}
	var agents []struct {
		ID   string `json:"id"`
		Name string `json:"name"`
	}
	if err := json.Unmarshal(listRaw, &agents); err != nil {
		return err
	}
	for _, a := range agents {
		if a.ID == agent.ReadonlyAgentName || a.Name == agent.ReadonlyAgentName {
			return nil
		}
	}
	return fmt.Errorf("agent %s 尚未就绪", agent.ReadonlyAgentName)
}

// safeModelDTO 严格仅提取展示所需安全字段，绝不反序列化或透传 settings/apiKey。
type safeModelDTO struct {
	ID         string `json:"id"`
	ModelID    string `json:"modelID"`
	ProviderID string `json:"providerID"`
	Name       string `json:"name"`
	Type       string `json:"type"`
	Enabled    *bool  `json:"enabled"`
	Status     string `json:"status"`
	Limit      struct {
		Context int `json:"context"`
		Output  int `json:"output"`
	} `json:"limit"`
}

// ListAvailableModels 探测常驻 opencode serve 的 GET /api/model 与 GET /api/model/default。
func (c *ServeClient) ListAvailableModels(ctx context.Context) (*agent.ModelCatalog, error) {
	cat := &agent.ModelCatalog{
		Available: true,
		Models:    []agent.AvailableModel{},
	}
	if c.baseURL == "" {
		cat.Available = false
		cat.Reason = "opencode serve 未配置"
		return cat, nil
	}

	models, err := c.fetchSafeModels(ctx)
	if err != nil {
		cat.Available = false
		cat.Reason = fmt.Sprintf("查询 /api/model 失败: %v", err)
		return cat, nil
	}
	// 刚启动瞬间异步位置初始化可能尚未完成，最多等待 800ms 重试一次
	if len(models) == 0 && ctx.Err() == nil {
		timer := time.NewTimer(800 * time.Millisecond)
		select {
		case <-ctx.Done():
			timer.Stop()
		case <-timer.C:
			if retryModels, rErr := c.fetchSafeModels(ctx); rErr == nil {
				models = retryModels
			}
		}
	}

	defaultID := c.fetchDefaultModelID(ctx)
	cat.DefaultModel = defaultID

	seen := make(map[string]bool, len(models))
	for _, m := range models {
		t := strings.ToLower(strings.TrimSpace(m.Type))
		if t != "" && t != "chat" {
			continue
		}
		if m.Enabled != nil && !*m.Enabled {
			continue
		}
		if strings.EqualFold(strings.TrimSpace(m.Status), "deprecated") {
			continue
		}
		pid := strings.TrimSpace(m.ProviderID)
		mid := strings.TrimSpace(m.ModelID)
		if mid == "" {
			mid = strings.TrimSpace(m.ID)
		}
		if pid == "" || mid == "" {
			continue
		}
		fullID := pid + "/" + mid
		if seen[fullID] {
			continue
		}
		seen[fullID] = true
		displayName := strings.TrimSpace(m.Name)
		if displayName == "" {
			displayName = mid
		}
		cat.Models = append(cat.Models, agent.AvailableModel{
			ID:           fullID,
			ProviderID:   pid,
			ModelID:      mid,
			Name:         displayName,
			ContextLimit: m.Limit.Context,
			OutputLimit:  m.Limit.Output,
			IsDefault:    defaultID != "" && fullID == defaultID,
		})
	}

	sort.Slice(cat.Models, func(i, j int) bool {
		if cat.Models[i].IsDefault != cat.Models[j].IsDefault {
			return cat.Models[i].IsDefault
		}
		if cat.Models[i].ProviderID != cat.Models[j].ProviderID {
			return cat.Models[i].ProviderID < cat.Models[j].ProviderID
		}
		return cat.Models[i].ModelID < cat.Models[j].ModelID
	})
	return cat, nil
}

func (c *ServeClient) fetchSafeModels(ctx context.Context) ([]safeModelDTO, error) {
	probeCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()

	var raw json.RawMessage
	if err := c.doJSON(probeCtx, http.MethodGet, "/api/model", nil, &raw); err != nil {
		return nil, err
	}
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return nil, nil
	}
	if trimmed[0] == '[' {
		var list []safeModelDTO
		if err := json.Unmarshal(trimmed, &list); err != nil {
			return nil, err
		}
		return list, nil
	}
	var wrapped struct {
		Data []safeModelDTO `json:"data"`
	}
	if err := json.Unmarshal(trimmed, &wrapped); err != nil {
		return nil, err
	}
	return wrapped.Data, nil
}

func (c *ServeClient) fetchDefaultModelID(ctx context.Context) string {
	probeCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()

	var raw json.RawMessage
	if err := c.doJSON(probeCtx, http.MethodGet, "/api/model/default", nil, &raw); err != nil {
		return ""
	}
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return ""
	}
	var wrapped struct {
		Data *safeModelDTO `json:"data"`
	}
	if err := json.Unmarshal(trimmed, &wrapped); err == nil && wrapped.Data != nil {
		return formatSafeModelID(wrapped.Data)
	}
	var single safeModelDTO
	if err := json.Unmarshal(trimmed, &single); err == nil {
		return formatSafeModelID(&single)
	}
	return ""
}

func formatSafeModelID(m *safeModelDTO) string {
	if m == nil {
		return ""
	}
	pid := strings.TrimSpace(m.ProviderID)
	mid := strings.TrimSpace(m.ModelID)
	if mid == "" {
		mid = strings.TrimSpace(m.ID)
	}
	if pid == "" || mid == "" {
		return ""
	}
	return pid + "/" + mid
}

// CreateSession 调用 POST /api/session 在请求体传入 location.directory 与 model，并校验返回位置。
func (c *ServeClient) CreateSession(ctx context.Context, workDir string, model agent.ModelRef) (string, error) {
	body := map[string]any{
		"location": map[string]string{
			"directory": workDir,
		},
		"agent": agent.ReadonlyAgentName,
	}
	if mObj := buildModelPayload(model); mObj != nil {
		body["model"] = mObj
	}
	type sessionPayload struct {
		ID       string `json:"id"`
		Location struct {
			Directory string `json:"directory"`
		} `json:"location"`
	}
	var resp struct {
		sessionPayload
		Data *sessionPayload `json:"data"`
	}
	if err := c.doJSON(ctx, http.MethodPost, "/api/session", body, &resp); err != nil {
		return "", fmt.Errorf("创建 OpenCode 会话失败: %w", err)
	}
	item := resp.sessionPayload
	if resp.Data != nil && strings.TrimSpace(resp.Data.ID) != "" {
		item = *resp.Data
	}
	if strings.TrimSpace(item.ID) == "" {
		return "", fmt.Errorf("创建 OpenCode 会话返回空 session_id")
	}
	if item.Location.Directory != "" && filepath.Clean(item.Location.Directory) != filepath.Clean(workDir) {
		return "", fmt.Errorf("会话目录校验不匹配: want=%q got=%q", workDir, item.Location.Directory)
	}
	return item.ID, nil
}

// SwitchModel 调用 POST /api/session/{id}/model（HTTP 204）切换既有会话的模型。
func (c *ServeClient) SwitchModel(ctx context.Context, sessionID string, model agent.ModelRef) error {
	mObj := buildModelPayload(model)
	if mObj == nil {
		return nil
	}
	body := map[string]any{"model": mObj}
	return c.doJSON(ctx, http.MethodPost, "/api/session/"+sessionID+"/model", body, nil)
}

// ProbeSession 调用 GET /api/session/{id} 独立探活，兼容裸 JSON 与 {"data": ...} 包装响应，
// 并核验会话真实存活且 location.directory == filepath.Clean(expectedWorkDir)（ADR-16 D-2）。
func (c *ServeClient) ProbeSession(ctx context.Context, sessionID, expectedWorkDir string) error {
	sid := strings.TrimSpace(sessionID)
	if sid == "" {
		return errors.New("session_id 为空")
	}
	probeCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()

	var raw json.RawMessage
	if err := c.doJSON(probeCtx, http.MethodGet, "/api/session/"+url.PathEscape(sid), nil, &raw); err != nil {
		return fmt.Errorf("探测 OpenCode 会话 %s 失败: %w", sid, err)
	}
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return fmt.Errorf("探测 OpenCode 会话 %s 返回空响应", sid)
	}
	type probePayload struct {
		ID        string `json:"id"`
		Directory string `json:"directory"`
		Location  struct {
			Directory string `json:"directory"`
		} `json:"location"`
	}
	var resp struct {
		probePayload
		Data *probePayload `json:"data"`
	}
	if err := json.Unmarshal(trimmed, &resp); err != nil {
		return fmt.Errorf("解析 OpenCode 会话 %s 响应失败: %w", sid, err)
	}
	item := resp.probePayload
	if resp.Data != nil && (strings.TrimSpace(resp.Data.ID) != "" || strings.TrimSpace(resp.Data.Directory) != "" || strings.TrimSpace(resp.Data.Location.Directory) != "") {
		item = *resp.Data
	}
	if strings.TrimSpace(item.ID) == "" {
		return fmt.Errorf("探测 OpenCode 会话 %s 响应缺少 id", sid)
	}
	if exp := strings.TrimSpace(expectedWorkDir); exp != "" {
		actualDir := strings.TrimSpace(item.Location.Directory)
		if actualDir == "" {
			actualDir = strings.TrimSpace(item.Directory)
		}
		if actualDir == "" {
			return fmt.Errorf("会话 %s 缺少 directory 字段，无法确认工作目录一致性", sid)
		}
		if filepath.Clean(actualDir) != filepath.Clean(exp) {
			return fmt.Errorf("会话 %s 工作目录不匹配: want=%q got=%q", sid, filepath.Clean(exp), filepath.Clean(actualDir))
		}
	}
	return nil
}

// DeleteSession 调用 DELETE /api/session/{id} 释放不再需要的会话内存。
func (c *ServeClient) DeleteSession(ctx context.Context, sessionID string) error {
	if strings.TrimSpace(sessionID) == "" {
		return nil
	}
	return c.doJSON(ctx, http.MethodDelete, "/api/session/"+url.PathEscape(strings.TrimSpace(sessionID)), nil, nil)
}

// Interrupt 调用 POST /api/session/{id}/interrupt 立即中断上游流。
func (c *ServeClient) Interrupt(ctx context.Context, sessionID string) error {
	if strings.TrimSpace(sessionID) == "" {
		return nil
	}
	intCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	return c.doJSON(intCtx, http.MethodPost, "/api/session/"+sessionID+"/interrupt", map[string]any{}, nil)
}

// RunDocument 创建新会话或经 6 项校验交接温会话，并按 ADR-15/16 在同会话内逐槽位/小批执行生成，每批校验通过立即回调落盘。
func (c *ServeClient) RunDocument(ctx context.Context, req agent.DocGenRequest, onEvent agent.EventHandler) (*agent.DocGenResult, error) {
	taskTimeout := req.TaskTimeout
	if taskTimeout <= 0 {
		taskTimeout = agent.DefaultTaskTimeout
	}
	taskCtx, cancelTask := context.WithTimeout(ctx, taskTimeout)
	defer cancelTask()

	if err := c.hub.WaitReady(taskCtx); err != nil {
		return nil, err
	}

	var (
		sessionID      string
		includeEnvTour = true
	)
	warmID := strings.TrimSpace(req.WarmSessionID)
	if warmID != "" && (req.WarmInstanceGen == 0 || req.WarmInstanceGen == c.instanceGen) {
		if probeErr := c.ProbeSession(taskCtx, warmID, req.WorkDir); probeErr == nil {
			if swErr := c.SwitchModel(taskCtx, warmID, req.Model); swErr == nil {
				sessionID = warmID
				includeEnvTour = !req.SkipWorkspaceBootstrap
			}
		}
	}
	if sessionID == "" {
		newID, err := c.CreateSession(taskCtx, req.WorkDir, req.Model)
		if err != nil {
			return nil, err
		}
		sessionID = newID
		includeEnvTour = true
	}

	return c.runSlotBatches(taskCtx, sessionID, req.RunAttemptID, req.BaseRevisionNo, req.DocTypeSlug, req.DocTypeName,
		req.SystemPrompt, req.RepoMapSummary, req.RefDocsContext, req.ModuleDigestsContext, req.ReviewGuidance,
		req.IntentKind, req.GenerationBriefContext,
		req.Slots, req.BatchSize, req.IdleTimeout, req.OnSlotCompleted, onEvent, includeEnvTour, true)
}

// ContinueSession 复用既有会话续跑缺失槽位（先切模，再逐批补齐）。
func (c *ServeClient) ContinueSession(ctx context.Context, req agent.ContinueRequest, onEvent agent.EventHandler) (*agent.DocGenResult, error) {
	if req.InstanceGen > 0 && req.InstanceGen != c.instanceGen {
		return nil, fmt.Errorf("instance_gen 不匹配 (want %d got %d)，无法续跑旧会话", c.instanceGen, req.InstanceGen)
	}
	taskTimeout := req.TaskTimeout
	if taskTimeout <= 0 {
		taskTimeout = agent.DefaultTaskTimeout
	}
	taskCtx, cancelTask := context.WithTimeout(ctx, taskTimeout)
	defer cancelTask()

	if err := c.hub.WaitReady(taskCtx); err != nil {
		return nil, err
	}
	if err := c.SwitchModel(taskCtx, req.SessionID, req.Model); err != nil {
		return nil, fmt.Errorf("续跑切换模型失败: %w", err)
	}

	return c.runSlotBatches(taskCtx, req.SessionID, req.RunAttemptID, req.BaseRevisionNo, req.DocTypeSlug, req.DocTypeName,
		req.SystemPrompt, "", "", "", "", "", "", req.MissingSlots, req.BatchSize, req.IdleTimeout, req.OnSlotCompleted, onEvent, false, false)
}

// SendChatTurn 执行 Canvas Studio 单轮对话/精修：同代次优先复用 Session，失效/跨代次自动无感重建。
func (c *ServeClient) SendChatTurn(ctx context.Context, req agent.ChatTurnRequest, onEvent agent.EventHandler) (*agent.ChatTurnResult, error) {
	taskTimeout := req.TaskTimeout
	if taskTimeout <= 0 {
		taskTimeout = agent.DefaultTaskTimeout
	}
	turnCtx, cancel := context.WithTimeout(ctx, taskTimeout)
	defer cancel()

	if err := c.hub.WaitReady(turnCtx); err != nil {
		return nil, err
	}

	sessionID := strings.TrimSpace(req.SessionID)
	rebuilt := false
	if sessionID == "" || (req.InstanceGen > 0 && req.InstanceGen != c.instanceGen) {
		newID, err := c.CreateSession(turnCtx, req.WorkDir, req.Model)
		if err != nil {
			return nil, err
		}
		sessionID = newID
		rebuilt = true
	} else {
		// 先独立探活（避免默认模型下 SwitchModel 为空操作造成假阳性），再切模；任一失败则安全无感重建
		if probeErr := c.ProbeSession(turnCtx, sessionID, req.WorkDir); probeErr != nil {
			newID, cErr := c.CreateSession(turnCtx, req.WorkDir, req.Model)
			if cErr != nil {
				return nil, fmt.Errorf("重建 OpenCode 会话失败: %w", cErr)
			}
			sessionID = newID
			rebuilt = true
		} else if err := c.SwitchModel(turnCtx, sessionID, req.Model); err != nil {
			newID, cErr := c.CreateSession(turnCtx, req.WorkDir, req.Model)
			if cErr != nil {
				return nil, fmt.Errorf("重建 OpenCode 会话失败: %w", cErr)
			}
			sessionID = newID
			rebuilt = true
		}
	}

	promptText := strings.TrimSpace(req.Prompt)
	if strings.TrimSpace(req.BaselineAlignmentPrompt) != "" {
		promptText = strings.TrimSpace(req.BaselineAlignmentPrompt) + "\n\n---\n\n" + promptText
	}

	acc := agent.NewUsageAccumulator(req.RunAttemptID)
	promptMsgID, answer, err := c.executePromptTurn(turnCtx, sessionID, req.RunAttemptID, "", promptText, req.IdleTimeout, acc, onEvent, true)
	if err != nil {
		return nil, err
	}

	return &agent.ChatTurnResult{
		SessionID:      sessionID,
		InstanceGen:    c.instanceGen,
		PromptMsgID:    promptMsgID,
		AnswerText:     answer,
		Usage:          acc.Summary(),
		RebuiltSession: rebuilt,
	}, nil
}

func (c *ServeClient) runSlotBatches(
	taskCtx context.Context,
	sessionID string,
	runAttemptID string,
	baseRevisionNo int,
	docTypeSlug string,
	docTypeName string,
	systemPrompt string,
	repoMapSummary string,
	refDocsContext string,
	moduleDigestsContext string,
	reviewGuidance string,
	intentKind string,
	generationBriefContext string,
	slots []agent.SlotPromptSpec,
	batchSize int,
	idleTimeout time.Duration,
	onSlotCompleted func(slot agent.SlotOutput) error,
	onEvent agent.EventHandler,
	includeEnvTour bool,
	includeWritingContract bool,
) (*agent.DocGenResult, error) {
	if batchSize <= 0 {
		batchSize = 1
	}
	if batchSize > 2 {
		batchSize = 2
	}

	// 过滤掉受保护的 locked 槽位（绝不下发修改既有锁定章节；仅显式允许且无既有正文时放行首次种子生成）
	activeSlots := make([]agent.SlotPromptSpec, 0, len(slots))
	allowedMap := make(map[string]agent.SlotPromptSpec, len(slots))
	for _, sl := range slots {
		allowedMap[sl.SlotID] = sl
		if agent.IsLockedSlotProtected(sl) {
			continue
		}
		activeSlots = append(activeSlots, sl)
	}

	res := &agent.DocGenResult{
		SessionID:   sessionID,
		InstanceGen: c.instanceGen,
		Slots:       make(map[string]agent.SlotOutput, len(activeSlots)),
	}
	acc := agent.NewUsageAccumulator(runAttemptID)

	for start := 0; start < len(activeSlots); start += batchSize {
		end := start + batchSize
		if end > len(activeSlots) {
			end = len(activeSlots)
		}
		batch := activeSlots[start:end]

		promptText := buildSlotBatchPrompt(
			docTypeSlug, docTypeName, systemPrompt,
			repoMapSummary, refDocsContext, moduleDigestsContext, reviewGuidance,
			intentKind, generationBriefContext,
			batch, includeEnvTour && start == 0, includeWritingContract && start == 0,
		)
		primarySlotID := batch[0].SlotID
		msgID, answer, err := c.executePromptTurn(taskCtx, sessionID, runAttemptID, primarySlotID, promptText, idleTimeout, acc, onEvent, false)
		res.PromptMsgID = msgID
		if err != nil {
			res.Usage = acc.Summary()
			res.MissingSlotIDs = collectMissingSlots(activeSlots, res.Slots)
			res.Partial = len(res.Slots) > 0
			res.StopReason = err.Error()
			return res, err
		}

		batchAllowed := make(map[string]agent.SlotPromptSpec, len(batch))
		for _, sl := range batch {
			batchAllowed[sl.SlotID] = sl
		}
		parsed, parseErr := agent.ParseSlotBatchOutput(answer, batchAllowed)
		if parseErr != nil {
			res.Usage = acc.Summary()
			res.MissingSlotIDs = collectMissingSlots(activeSlots, res.Slots)
			res.Partial = len(res.Slots) > 0
			res.StopReason = parseErr.Error()
			return res, parseErr
		}

		for _, sl := range batch {
			out, ok := parsed[sl.SlotID]
			if !ok {
				continue
			}
			res.Slots[sl.SlotID] = out
			if onSlotCompleted != nil {
				if cbErr := onSlotCompleted(out); cbErr != nil {
					res.Usage = acc.Summary()
					res.MissingSlotIDs = collectMissingSlots(activeSlots, res.Slots)
					res.Partial = len(res.Slots) > 0
					res.StopReason = cbErr.Error()
					return res, cbErr
				}
			}
			if onEvent != nil {
				onEvent(agent.AgentEvent{
					InstanceGen:  c.instanceGen,
					SessionID:    sessionID,
					PromptMsgID:  msgID,
					RunAttemptID: runAttemptID,
					Type:         "slot_done",
					SlotID:       sl.SlotID,
					Summary:      fmt.Sprintf("章节 %s 已生成并校验落盘 (%d/%d)", sl.Title, len(res.Slots), len(activeSlots)),
					Timestamp:    time.Now(),
				})
			}
		}
	}

	res.Usage = acc.Summary()
	res.MissingSlotIDs = collectMissingSlots(activeSlots, res.Slots)
	res.Partial = len(res.MissingSlotIDs) > 0 && len(res.Slots) > 0
	return res, nil
}

func (c *ServeClient) executePromptTurn(
	ctx context.Context,
	sessionID string,
	runAttemptID string,
	slotID string,
	promptText string,
	idleTimeout time.Duration,
	acc *agent.UsageAccumulator,
	onEvent agent.EventHandler,
	scanDeltaSecrets bool,
) (string, string, error) {
	// 同一会话内严格串行（ADR-15 D-2.1）
	mu := c.lockSession(sessionID)
	mu.Lock()
	defer mu.Unlock()

	if idleTimeout <= 0 {
		idleTimeout = agent.DefaultIdleTimeout
	}

	// 必须先订阅 /api/event 再发 /prompt，避免丢掉瞬时终态事件
	evCh, unsub := c.hub.Subscribe(sessionID)
	defer unsub()

	type promptAckPayload struct {
		ID        string `json:"id"`
		MessageID string `json:"messageID"`
	}
	var ack struct {
		promptAckPayload
		Data *promptAckPayload `json:"data"`
	}
	if err := c.doJSON(ctx, http.MethodPost, "/api/session/"+sessionID+"/prompt", map[string]any{
		"text": promptText,
	}, &ack); err != nil {
		return "", "", fmt.Errorf("发送 /prompt 失败: %w", err)
	}
	var promptMsgID string
	if ack.Data != nil {
		promptMsgID = strings.TrimSpace(ack.Data.ID)
		if promptMsgID == "" {
			promptMsgID = strings.TrimSpace(ack.Data.MessageID)
		}
	}
	if promptMsgID == "" {
		promptMsgID = strings.TrimSpace(ack.MessageID)
	}
	if promptMsgID == "" {
		promptMsgID = strings.TrimSpace(ack.ID)
	}
	if promptMsgID == "" {
		return "", "", fmt.Errorf("发送 /prompt 未返回有效 prompt_msg_id")
	}

	idleTimer := time.NewTimer(idleTimeout)
	defer idleTimer.Stop()
	resetIdle := func() {
		if !idleTimer.Stop() {
			select {
			case <-idleTimer.C:
			default:
			}
		}
		idleTimer.Reset(idleTimeout)
	}

	var streamScanner *verifier.StreamSecretScanner
	if scanDeltaSecrets {
		streamScanner = verifier.NewStreamSecretScanner(c.redactor)
	}
	toolNames := make(map[string]string)
	pendingStepToolCalls := 0

	for {
		select {
		case <-ctx.Done():
			_ = c.Interrupt(ctx, sessionID)
			if errors.Is(ctx.Err(), context.DeadlineExceeded) {
				return promptMsgID, "", agent.ErrTaskTimeout
			}
			return promptMsgID, "", agent.ErrInterrupted

		case <-idleTimer.C:
			_ = c.Interrupt(ctx, sessionID)
			return promptMsgID, "", agent.ErrIdleTimeout

		case ev, ok := <-evCh:
			if !ok {
				return promptMsgID, "", agent.ErrInterrupted
			}
			resetIdle()

			switch ev.EventType {
			case "session.step.ended", "session.step.completed", "session.step.finish", "step.finish":
				su := parseStepUsage(ev.Payload)
				if su.ToolCalls == 0 && pendingStepToolCalls > 0 {
					su.ToolCalls = pendingStepToolCalls
				}
				pendingStepToolCalls = 0
				acc.RecordStep(su)
				if onEvent != nil {
					onEvent(agent.AgentEvent{
						InstanceGen:  c.instanceGen,
						SessionID:    sessionID,
						PromptMsgID:  promptMsgID,
						RunAttemptID: runAttemptID,
						Type:         "step",
						SlotID:       slotID,
						StepKey:      su.StepKey,
						Usage:        &su,
						Timestamp:    time.Now(),
					})
				}

			case "session.tool.input.started", "session.tool.called", "session.tool.success", "session.tool.failed", "session.tool.started", "session.tool.completed", "tool.call":
				body := eventBody(ev.Payload)
				callID, _ := body["id"].(string)
				toolName, _ := body["tool"].(string)
				if toolName == "" {
					toolName, _ = body["name"].(string)
				}
				if ev.EventType == "session.tool.input.started" && callID != "" && toolName != "" {
					toolNames[callID] = toolName
				}
				if ev.EventType == "session.tool.called" {
					pendingStepToolCalls++
				}
				if toolName == "" && callID != "" {
					toolName = toolNames[callID]
				}
				if toolName == "" && callID != "" {
					toolName = callID
				}
				if onEvent != nil {
					onEvent(agent.AgentEvent{
						InstanceGen:  c.instanceGen,
						SessionID:    sessionID,
						PromptMsgID:  promptMsgID,
						RunAttemptID: runAttemptID,
						Type:         "tool",
						SlotID:       slotID,
						ToolName:     toolName,
						Summary:      fmt.Sprintf("工具调用: %s", toolName),
						Timestamp:    time.Now(),
					})
				}

			case "session.usage.updated":
				p, cached, comp := parseUsageNumbers(ev.Payload)
				acc.RecordSessionCumulative(p, cached, comp)
				if onEvent != nil {
					onEvent(agent.AgentEvent{
						InstanceGen:  c.instanceGen,
						SessionID:    sessionID,
						PromptMsgID:  promptMsgID,
						RunAttemptID: runAttemptID,
						Type:         "usage",
						SlotID:       slotID,
						Timestamp:    time.Now(),
					})
				}

			case "session.text.delta", "message.part.updated", "message.delta", "session.delta":
				delta := extractDeltaText(ev.Payload)
				if delta != "" {
					if streamScanner != nil {
						if findings := streamScanner.Feed(delta); len(findings) > 0 {
							_ = c.Interrupt(ctx, sessionID)
							return promptMsgID, "", agent.ErrSecretBlocked
						}
					}
					if onEvent != nil {
						onEvent(agent.AgentEvent{
							InstanceGen:  c.instanceGen,
							SessionID:    sessionID,
							PromptMsgID:  promptMsgID,
							RunAttemptID: runAttemptID,
							Type:         "delta",
							SlotID:       slotID,
							DeltaText:    delta,
							Timestamp:    time.Now(),
						})
					}
				}

			case "session.execution.succeeded":
				if streamScanner != nil {
					if findings := streamScanner.Flush(); len(findings) > 0 {
						return promptMsgID, "", agent.ErrSecretBlocked
					}
				}
				// P0-2 精确对账：通过 GET /api/session/{id}/message 严格按 prompt_msg_id 匹配助手回答
				answer, recErr := c.reconcileAssistantMessage(ctx, sessionID, promptMsgID)
				if recErr != nil {
					return promptMsgID, "", recErr
				}
				if onEvent != nil {
					onEvent(agent.AgentEvent{
						InstanceGen:  c.instanceGen,
						SessionID:    sessionID,
						PromptMsgID:  promptMsgID,
						RunAttemptID: runAttemptID,
						Type:         "succeeded",
						SlotID:       slotID,
						Timestamp:    time.Now(),
					})
				}
				return promptMsgID, answer, nil

			case "session.execution.failed":
				errMsg := extractErrorMessage(ev.Payload)
				if onEvent != nil {
					onEvent(agent.AgentEvent{
						InstanceGen:  c.instanceGen,
						SessionID:    sessionID,
						PromptMsgID:  promptMsgID,
						RunAttemptID: runAttemptID,
						Type:         "failed",
						SlotID:       slotID,
						Summary:      errMsg,
						Timestamp:    time.Now(),
					})
				}
				return promptMsgID, "", errors.New(errMsg)

			case "session.execution.interrupted":
				if onEvent != nil {
					onEvent(agent.AgentEvent{
						InstanceGen:  c.instanceGen,
						SessionID:    sessionID,
						PromptMsgID:  promptMsgID,
						RunAttemptID: runAttemptID,
						Type:         "interrupted",
						SlotID:       slotID,
						Timestamp:    time.Now(),
					})
				}
				return promptMsgID, "", agent.ErrInterrupted
			}
		}
	}
}

type sessionMessageItem struct {
	ID       string `json:"id"`
	Type     string `json:"type"`
	Role     string `json:"role"`
	ParentID string `json:"parentID"`
	Text     string `json:"text"`
	Time     *struct {
		Created float64 `json:"created"`
	} `json:"time,omitempty"`
	Info *struct {
		ID       string `json:"id"`
		Role     string `json:"role"`
		ParentID string `json:"parentID"`
	} `json:"info,omitempty"`
	Content []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	} `json:"content,omitempty"`
	Parts []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	} `json:"parts,omitempty"`
}

func (m sessionMessageItem) effectiveID() string {
	if m.ID != "" {
		return m.ID
	}
	if m.Info != nil {
		return m.Info.ID
	}
	return ""
}

func (m sessionMessageItem) effectiveRole() string {
	if m.Role != "" {
		return m.Role
	}
	if m.Info != nil && m.Info.Role != "" {
		return m.Info.Role
	}
	if strings.EqualFold(m.Type, "assistant") || strings.EqualFold(m.Type, "user") {
		return m.Type
	}
	return ""
}

func (m sessionMessageItem) effectiveParentID() string {
	if m.ParentID != "" {
		return m.ParentID
	}
	if m.Info != nil {
		return m.Info.ParentID
	}
	return ""
}

func (m sessionMessageItem) effectiveText() string {
	if strings.TrimSpace(m.Text) != "" {
		return m.Text
	}
	if len(m.Content) > 0 {
		var sb strings.Builder
		for _, c := range m.Content {
			if c.Type == "" || c.Type == "text" {
				sb.WriteString(c.Text)
			}
		}
		if sb.Len() > 0 {
			return sb.String()
		}
	}
	var sb strings.Builder
	for _, p := range m.Parts {
		if p.Type == "" || p.Type == "text" {
			sb.WriteString(p.Text)
		}
	}
	return sb.String()
}

// reconcileAssistantMessage 严格按 prompt_msg_id 对账最终助手消息（ADR-15 P0-2）：
// 兼容 v2.4.1 裸数组（升序 + parentID）与 v2.6.7 {"data": [...], "cursor": {...}}（order=desc 降序 + type/content）。
// 仅接受 parentID == promptMsgID 或顺序严格晚于 promptMsgID 的助手消息，绝不盲取历史末条成功消息。
func (c *ServeClient) reconcileAssistantMessage(ctx context.Context, sessionID, promptMsgID string) (string, error) {
	const (
		pageLimit = 100
		maxPages  = 10
	)
	var msgs []sessionMessageItem
	descOrder := false
	reqPath := fmt.Sprintf("/api/session/%s/message?order=desc&limit=%d", sessionID, pageLimit)

	for page := 0; page < maxPages; page++ {
		var raw json.RawMessage
		if err := c.doJSON(ctx, http.MethodGet, reqPath, nil, &raw); err != nil {
			return "", fmt.Errorf("查询 /api/session/%s/message 对账失败: %w", sessionID, err)
		}
		trimmed := bytes.TrimSpace(raw)
		if len(trimmed) == 0 {
			break
		}
		if trimmed[0] == '[' {
			var list []sessionMessageItem
			if err := json.Unmarshal(trimmed, &list); err != nil {
				return "", fmt.Errorf("解析 /api/session/%s/message 数组失败: %w", sessionID, err)
			}
			msgs = list
			if len(msgs) >= 2 && msgs[0].Time != nil && msgs[len(msgs)-1].Time != nil && msgs[0].Time.Created > msgs[len(msgs)-1].Time.Created {
				descOrder = true
			}
			break
		}
		var wrapped struct {
			Data   []sessionMessageItem `json:"data"`
			Cursor *struct {
				Previous *string `json:"previous"`
				Next     *string `json:"next"`
			} `json:"cursor"`
		}
		if err := json.Unmarshal(trimmed, &wrapped); err != nil {
			return "", fmt.Errorf("解析 /api/session/%s/message 响应失败: %w", sessionID, err)
		}
		descOrder = true
		msgs = append(msgs, wrapped.Data...)

		foundAnchor := false
		for _, m := range wrapped.Data {
			if m.effectiveID() == promptMsgID || m.effectiveParentID() == promptMsgID {
				foundAnchor = true
				break
			}
		}
		if foundAnchor || wrapped.Cursor == nil || wrapped.Cursor.Next == nil || strings.TrimSpace(*wrapped.Cursor.Next) == "" {
			break
		}
		// v2.6.7 OpenAPI 约束：携带 cursor 分页时不得同时传递 order 参数
		reqPath = fmt.Sprintf("/api/session/%s/message?limit=%d&cursor=%s", sessionID, pageLimit, url.QueryEscape(strings.TrimSpace(*wrapped.Cursor.Next)))
	}

	// 1. 优先精确匹配 parentID == promptMsgID 的最新助手消息
	if descOrder {
		for i := 0; i < len(msgs); i++ {
			if strings.EqualFold(msgs[i].effectiveRole(), "assistant") && msgs[i].effectiveParentID() == promptMsgID {
				txt := strings.TrimSpace(msgs[i].effectiveText())
				if txt != "" {
					return txt, nil
				}
			}
		}
	} else {
		for i := len(msgs) - 1; i >= 0; i-- {
			if strings.EqualFold(msgs[i].effectiveRole(), "assistant") && msgs[i].effectiveParentID() == promptMsgID {
				txt := strings.TrimSpace(msgs[i].effectiveText())
				if txt != "" {
					return txt, nil
				}
			}
		}
	}

	// 2. 次选定位 promptMsgID 所在索引，仅接受时间/顺序严格晚于 promptMsgID 的助手消息（绝不跨到更早轮次）
	promptIdx := -1
	for i, m := range msgs {
		if m.effectiveID() == promptMsgID {
			promptIdx = i
			break
		}
	}
	if promptIdx >= 0 {
		if descOrder {
			for i := 0; i < promptIdx; i++ {
				if strings.EqualFold(msgs[i].effectiveRole(), "assistant") {
					txt := strings.TrimSpace(msgs[i].effectiveText())
					if txt != "" {
						return txt, nil
					}
				}
			}
		} else {
			for i := len(msgs) - 1; i > promptIdx; i-- {
				if strings.EqualFold(msgs[i].effectiveRole(), "assistant") {
					txt := strings.TrimSpace(msgs[i].effectiveText())
					if txt != "" {
						return txt, nil
					}
				}
			}
		}
	}

	return "", fmt.Errorf("%w (session=%s prompt_msg_id=%s)", agent.ErrNoAssistantReply, sessionID, promptMsgID)
}

func (c *ServeClient) doJSON(ctx context.Context, method, path string, reqBody any, out any) error {
	var bodyReader io.Reader
	if reqBody != nil {
		raw, err := json.Marshal(reqBody)
		if err != nil {
			return err
		}
		bodyReader = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.baseURL+path, bodyReader)
	if err != nil {
		return err
	}
	if reqBody != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if c.authHeader != "" {
		req.Header.Set("Authorization", c.authHeader)
	}
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		snippet, _ := io.ReadAll(io.LimitReader(resp.Body, 1024))
		return fmt.Errorf("HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(snippet)))
	}
	if out == nil || resp.StatusCode == http.StatusNoContent {
		return nil
	}
	return json.NewDecoder(resp.Body).Decode(out)
}

func buildModelPayload(model agent.ModelRef) map[string]string {
	if oc := strings.TrimSpace(model.OpenCodeModel); oc != "" {
		parts := strings.SplitN(oc, "/", 2)
		if len(parts) == 2 && parts[0] != "" && parts[1] != "" {
			return map[string]string{"providerID": parts[0], "id": parts[1]}
		}
	}
	pid := strings.TrimSpace(model.ProviderID)
	mid := strings.TrimSpace(model.ModelID)
	if mid == "" {
		return nil
	}
	if pid == "" {
		parts := strings.SplitN(mid, "/", 2)
		if len(parts) == 2 && parts[0] != "" && parts[1] != "" {
			return map[string]string{"providerID": parts[0], "id": parts[1]}
		}
		return nil
	}
	return map[string]string{"providerID": pid, "id": mid}
}

func buildSlotBatchPrompt(
	docTypeSlug, docTypeName, systemPrompt,
	repoMapSummary, refDocsContext, moduleDigestsContext, reviewGuidance,
	intentKind, generationBriefContext string,
	batch []agent.SlotPromptSpec,
	includeEnvTour bool,
	includeWritingContract bool,
) string {
	var sb strings.Builder
	if includeEnvTour || includeWritingContract {
		sb.WriteString("你正在使用只读工具为代码仓生成《")
		sb.WriteString(docTypeName)
		sb.WriteString("》（")
		sb.WriteString(docTypeSlug)
		sb.WriteString("）。\n")
		sb.WriteString("事实冲突仲裁原则：当前源码 > module > repo > group > subsystem > system。\n")
		sb.WriteString("安全底线：严禁输出任何真实密码、私钥、API Key 或高熵凭据。\n\n")
	}
	if includeWritingContract {
		if strings.TrimSpace(systemPrompt) != "" {
			sb.WriteString("## 文档级写作规范\n")
			sb.WriteString(strings.TrimSpace(systemPrompt))
			sb.WriteString("\n\n")
		}
		if strings.TrimSpace(generationBriefContext) != "" {
			sb.WriteString("## 用户写作意图与对齐契约\n")
			sb.WriteString(strings.TrimSpace(generationBriefContext))
			sb.WriteString("\n\n")
		}
	}
	if includeEnvTour {
		if strings.TrimSpace(repoMapSummary) != "" {
			sb.WriteString("## 轻量仓库地图（RepoMap）\n")
			sb.WriteString(strings.TrimSpace(repoMapSummary))
			sb.WriteString("\n\n")
		}
		if strings.TrimSpace(refDocsContext) != "" {
			sb.WriteString("## 参考文档上下文\n")
			sb.WriteString(strings.TrimSpace(refDocsContext))
			sb.WriteString("\n\n")
		}
	}
	if includeWritingContract {
		if strings.TrimSpace(moduleDigestsContext) != "" {
			sb.WriteString("## 子模块摘要\n")
			sb.WriteString(strings.TrimSpace(moduleDigestsContext))
			sb.WriteString("\n\n")
		}
		if strings.TrimSpace(reviewGuidance) != "" {
			sb.WriteString("## 历史审阅长期指导\n")
			sb.WriteString(strings.TrimSpace(reviewGuidance))
			sb.WriteString("\n\n")
		}
	}

	sb.WriteString("## 本轮待生成章节槽位\n")
	for _, sl := range batch {
		sb.WriteString(fmt.Sprintf("### slot_id: %s — %s\n", sl.SlotID, sl.Title))
		sb.WriteString(fmt.Sprintf("- ownership: %s | required: %t | min_chars: %d\n", sl.Ownership, sl.Required, sl.MinChars))
		if len(sl.FocusGlobs) > 0 {
			sb.WriteString("- 建议优先关注路径: " + strings.Join(sl.FocusGlobs, ", ") + "\n")
		}
		if strings.TrimSpace(sl.Instruction) != "" {
			sb.WriteString("- 写作指令:\n" + strings.TrimSpace(sl.Instruction) + "\n")
		}
		if len(sl.AcceptanceCriteria) > 0 {
			sb.WriteString("- 人工审阅验收清单:\n")
			for _, ac := range sl.AcceptanceCriteria {
				sb.WriteString("  - " + ac + "\n")
			}
		}
		if sl.Ownership == "hybrid" && strings.TrimSpace(sl.ExistingMarkdown) != "" {
			sb.WriteString("- 既有人工内容参考（请融合保留有效业务背景，不得编造源码事实）:\n")
			sb.WriteString(strings.TrimSpace(sl.ExistingMarkdown) + "\n")
		}
		if sl.Ownership == "locked" && sl.AllowInitialLockedSeed {
			sb.WriteString("- 说明: 该槽位为默认人工锁定槽位的首次草稿生成，请基于真实源码与现有文档提炼初始内容；后续重生成将保留人工修改不被覆盖。\n")
		}
		sb.WriteString("\n")
	}

	sb.WriteString("引用锚点（cited_anchors）规则：\n")
	sb.WriteString("- 当前模块/工作目录内的源码文件：`scope` 必须留空 `\"\"`（严禁填 `\"repo\"`），`file_path` 写相对当前工作目录路径；\n")
	sb.WriteString("- 仅引用跨模块白名单内的仓库根级或共享文件时才填 `scope: \"repo\"`；\n")
	if agent.NormalizeIntentKind(intentKind) == agent.IntentKindFeatureDesign {
		sb.WriteString("- 新特性/变更设计中尚不存在的拟新增文件或符号：在 `cited_anchors` 中显式填写 `scope: \"proposed\"`，并在正文反引号旁标注 `[拟新增]`；已有代码文件与符号仍按真实源码锚定；\n")
	}
	sb.WriteString("- 引用参考文档时填 `scope: \"ref_doc\"`、`symbol_kind: \"ref_doc\"`、`file_path: \"ref_doc:<id>@v<ver>#<sec-id>\"`（不确定小节编号时直接写 `ref_doc:<id>@v<ver>`），且 `fq_symbol` 必须留空 `\"\"`。\n")
	sb.WriteString("请严格仅输出合法 JSON 对象，格式如下（每个 slot_id 严禁重复出现）：\n")
	sb.WriteString("```json\n{\"slots\": {\"<slot_id>\": {\"markdown\": \"章节正文（不含重复顶层 H2 标题）\", \"cited_anchors\": [{\"scope\": \"\", \"file_path\": \"相对路径\", \"symbol_kind\": \"function|proto_rpc|file\", \"fq_symbol\": \"全限定符号\", \"line_start\": 1, \"line_end\": 10}]}}}\n```\n")
	return sb.String()
}

func collectMissingSlots(active []agent.SlotPromptSpec, got map[string]agent.SlotOutput) []string {
	var missing []string
	for _, sl := range active {
		if _, ok := got[sl.SlotID]; !ok {
			missing = append(missing, sl.SlotID)
		}
	}
	return missing
}

func eventBody(payload map[string]any) map[string]any {
	if data, ok := payload["data"].(map[string]any); ok {
		return data
	}
	return payload
}

func parseStepUsage(payload map[string]any) agent.StepUsage {
	body := eventBody(payload)
	su := agent.StepUsage{}
	for _, src := range []map[string]any{body, payload} {
		for _, k := range []string{"assistantMessageID", "stepID", "step_id"} {
			if id, ok := src[k].(string); ok && strings.TrimSpace(id) != "" {
				su.StepKey = strings.TrimSpace(id)
				break
			}
		}
		if su.StepKey != "" {
			break
		}
	}
	if su.StepKey == "" {
		if id, ok := payload["id"].(string); ok && strings.TrimSpace(id) != "" {
			su.StepKey = strings.TrimSpace(id)
		}
	}
	su.PromptTokens, su.CachedPromptTokens, su.CompletionTokens = parseUsageNumbers(payload)
	for _, src := range []map[string]any{body, payload} {
		if tc, ok := asInt(src["toolCalls"]); ok {
			su.ToolCalls = tc
			break
		}
		if tc, ok := asInt(src["tool_calls"]); ok {
			su.ToolCalls = tc
			break
		}
	}
	return su
}

func parseUsageNumbers(payload map[string]any) (prompt, cached, completion int) {
	body := eventBody(payload)
	uMap := body
	if sub, ok := body["tokens"].(map[string]any); ok {
		uMap = sub
	} else if sub, ok := body["usage"].(map[string]any); ok {
		uMap = sub
	} else if sub, ok := payload["usage"].(map[string]any); ok {
		uMap = sub
	} else if props, ok := payload["properties"].(map[string]any); ok {
		if sub, ok := props["usage"].(map[string]any); ok {
			uMap = sub
		} else if sub, ok := props["tokens"].(map[string]any); ok {
			uMap = sub
		}
	}
	if v, ok := asInt(uMap["input"]); ok {
		prompt = v
	} else if v, ok := asInt(uMap["prompt_tokens"]); ok {
		prompt = v
	}
	if v, ok := asInt(uMap["cache_read"]); ok {
		cached = v
	} else if v, ok := asInt(uMap["cached_prompt_tokens"]); ok {
		cached = v
	} else if cacheMap, ok := uMap["cache"].(map[string]any); ok {
		if v, ok := asInt(cacheMap["read"]); ok {
			cached = v
		}
	}
	if v, ok := asInt(uMap["output"]); ok {
		completion = v
	} else if v, ok := asInt(uMap["completion_tokens"]); ok {
		completion = v
	}
	return prompt, cached, completion
}

func extractDeltaText(payload map[string]any) string {
	body := eventBody(payload)
	for _, src := range []map[string]any{body, payload} {
		for _, k := range []string{"delta", "text"} {
			if v, ok := src[k].(string); ok && v != "" {
				return v
			}
		}
	}
	if props, ok := payload["properties"].(map[string]any); ok {
		if v, ok := props["delta"].(string); ok && v != "" {
			return v
		}
		if part, ok := props["part"].(map[string]any); ok {
			if v, ok := part["text"].(string); ok && v != "" {
				return v
			}
		}
	}
	return ""
}

func extractErrorMessage(payload map[string]any) string {
	body := eventBody(payload)
	for _, src := range []map[string]any{body, payload} {
		raw, exists := src["error"]
		if !exists || raw == nil {
			continue
		}
		if s, ok := raw.(string); ok && strings.TrimSpace(s) != "" {
			return strings.TrimSpace(s)
		}
		if m, ok := raw.(map[string]any); ok {
			errType, _ := m["type"].(string)
			errMsg, _ := m["message"].(string)
			errType = strings.TrimSpace(errType)
			errMsg = strings.TrimSpace(errMsg)
			if errType != "" && errMsg != "" {
				return errType + ": " + errMsg
			}
			if errMsg != "" {
				return errMsg
			}
			if errType != "" {
				return errType
			}
		}
	}
	return "OpenCode 会话执行失败"
}

func asInt(v any) (int, bool) {
	switch x := v.(type) {
	case float64:
		return int(x), true
	case int:
		return x, true
	case int64:
		return int(x), true
	case json.Number:
		i, err := x.Int64()
		if err == nil {
			return int(i), true
		}
	}
	return 0, false
}
