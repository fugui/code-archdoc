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
	"path/filepath"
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
	var agents []map[string]any
	if err := c.doJSON(probeCtx, http.MethodGet, "/api/agent", nil, &agents); err != nil {
		st.Reason = fmt.Sprintf("探测 /api/agent 失败: %v", err)
		return st
	}
	st.Available = true
	st.Version = info.Version
	return st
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
	var resp struct {
		ID       string `json:"id"`
		Location struct {
			Directory string `json:"directory"`
		} `json:"location"`
	}
	if err := c.doJSON(ctx, http.MethodPost, "/api/session", body, &resp); err != nil {
		return "", fmt.Errorf("创建 OpenCode 会话失败: %w", err)
	}
	if strings.TrimSpace(resp.ID) == "" {
		return "", fmt.Errorf("创建 OpenCode 会话返回空 session_id")
	}
	if resp.Location.Directory != "" && filepath.Clean(resp.Location.Directory) != filepath.Clean(workDir) {
		return "", fmt.Errorf("会话目录校验不匹配: want=%q got=%q", workDir, resp.Location.Directory)
	}
	return resp.ID, nil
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

// DeleteSession 调用 DELETE /api/session/{id} 释放不再需要的会话内存。
func (c *ServeClient) DeleteSession(ctx context.Context, sessionID string) error {
	if strings.TrimSpace(sessionID) == "" {
		return nil
	}
	return c.doJSON(ctx, http.MethodDelete, "/api/session/"+sessionID, nil, nil)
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

// RunDocument 创建新会话并按 ADR-15 P0-3 在同会话内逐槽位/小批执行生成，每批校验通过立即回调落盘。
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

	sessionID, err := c.CreateSession(taskCtx, req.WorkDir, req.Model)
	if err != nil {
		return nil, err
	}

	return c.runSlotBatches(taskCtx, sessionID, req.RunAttemptID, req.BaseRevisionNo, req.DocTypeSlug, req.DocTypeName,
		req.SystemPrompt, req.RepoMapSummary, req.RefDocsContext, req.ModuleDigestsContext, req.ReviewGuidance,
		req.Slots, req.BatchSize, req.IdleTimeout, req.OnSlotCompleted, onEvent, true)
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
		req.SystemPrompt, "", "", "", "", req.MissingSlots, req.BatchSize, req.IdleTimeout, req.OnSlotCompleted, onEvent, false)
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
		// 尝试切模（若旧会话已被服务端回收导致 404，则无感重建）
		if err := c.SwitchModel(turnCtx, sessionID, req.Model); err != nil {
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
	slots []agent.SlotPromptSpec,
	batchSize int,
	idleTimeout time.Duration,
	onSlotCompleted func(slot agent.SlotOutput) error,
	onEvent agent.EventHandler,
	includeBootstrap bool,
) (*agent.DocGenResult, error) {
	if batchSize <= 0 {
		batchSize = 1
	}
	if batchSize > 2 {
		batchSize = 2
	}

	// 过滤掉 locked 槽位（绝不下发修改锁定章节）
	activeSlots := make([]agent.SlotPromptSpec, 0, len(slots))
	allowedMap := make(map[string]agent.SlotPromptSpec, len(slots))
	for _, sl := range slots {
		allowedMap[sl.SlotID] = sl
		if sl.Ownership == "locked" {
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
			batch, includeBootstrap && start == 0,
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

	var ack struct {
		ID        string `json:"id"`
		MessageID string `json:"messageID"`
	}
	if err := c.doJSON(ctx, http.MethodPost, "/api/session/"+sessionID+"/prompt", map[string]any{
		"text": promptText,
	}, &ack); err != nil {
		return "", "", fmt.Errorf("发送 /prompt 失败: %w", err)
	}
	promptMsgID := strings.TrimSpace(ack.MessageID)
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
			case "session.step.completed", "session.step.finish", "step.finish":
				su := parseStepUsage(ev.Payload)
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

			case "session.tool.started", "session.tool.completed", "tool.call":
				toolName, _ := ev.Payload["tool"].(string)
				if toolName == "" {
					toolName, _ = ev.Payload["name"].(string)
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

			case "message.part.updated", "message.delta", "session.delta":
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
				errMsg, _ := ev.Payload["error"].(string)
				if errMsg == "" {
					errMsg = "OpenCode 会话执行失败"
				}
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
	Role     string `json:"role"`
	ParentID string `json:"parentID"`
	Text     string `json:"text"`
	Info     *struct {
		ID       string `json:"id"`
		Role     string `json:"role"`
		ParentID string `json:"parentID"`
	} `json:"info,omitempty"`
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
	if m.Info != nil {
		return m.Info.Role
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
	var sb strings.Builder
	for _, p := range m.Parts {
		if p.Type == "" || p.Type == "text" {
			sb.WriteString(p.Text)
		}
	}
	return sb.String()
}

// reconcileAssistantMessage 严格按 prompt_msg_id 对账最终助手消息（ADR-15 P0-2）：
// 仅接受 parentID == promptMsgID 或顺序严格晚于 promptMsgID 的助手消息，绝不盲取历史末条成功消息。
func (c *ServeClient) reconcileAssistantMessage(ctx context.Context, sessionID, promptMsgID string) (string, error) {
	var msgs []sessionMessageItem
	if err := c.doJSON(ctx, http.MethodGet, "/api/session/"+sessionID+"/message", nil, &msgs); err != nil {
		return "", fmt.Errorf("查询 /api/session/%s/message 对账失败: %w", sessionID, err)
	}

	// 1. 优先精确匹配 parentID == promptMsgID 的最新助手消息
	for i := len(msgs) - 1; i >= 0; i-- {
		if strings.EqualFold(msgs[i].effectiveRole(), "assistant") && msgs[i].effectiveParentID() == promptMsgID {
			txt := strings.TrimSpace(msgs[i].effectiveText())
			if txt != "" {
				return txt, nil
			}
		}
	}

	// 2. 次选定位 promptMsgID 所在索引，仅接受其之后出现的助手消息（且绝不跨到更早轮次）
	promptIdx := -1
	for i, m := range msgs {
		if m.effectiveID() == promptMsgID {
			promptIdx = i
			break
		}
	}
	if promptIdx >= 0 {
		for i := len(msgs) - 1; i > promptIdx; i-- {
			if strings.EqualFold(msgs[i].effectiveRole(), "assistant") {
				txt := strings.TrimSpace(msgs[i].effectiveText())
				if txt != "" {
					return txt, nil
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
	if strings.TrimSpace(model.OpenCodeModel) != "" {
		parts := strings.SplitN(strings.TrimSpace(model.OpenCodeModel), "/", 2)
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
		pid = "archdoc_ep"
	}
	return map[string]string{"providerID": pid, "id": mid}
}

func buildSlotBatchPrompt(
	docTypeSlug, docTypeName, systemPrompt,
	repoMapSummary, refDocsContext, moduleDigestsContext, reviewGuidance string,
	batch []agent.SlotPromptSpec,
	includeBootstrap bool,
) string {
	var sb strings.Builder
	if includeBootstrap {
		sb.WriteString("你正在使用只读工具为代码仓生成《")
		sb.WriteString(docTypeName)
		sb.WriteString("》（")
		sb.WriteString(docTypeSlug)
		sb.WriteString("）。\n")
		sb.WriteString("事实冲突仲裁原则：当前源码 > module > repo > group > subsystem > system。\n")
		sb.WriteString("安全底线：严禁输出任何真实密码、私钥、API Key 或高熵凭据。\n\n")
		if strings.TrimSpace(systemPrompt) != "" {
			sb.WriteString("## 文档级写作规范\n")
			sb.WriteString(strings.TrimSpace(systemPrompt))
			sb.WriteString("\n\n")
		}
		if strings.TrimSpace(repoMapSummary) != "" {
			sb.WriteString("## 轻量仓库地图（RepoMap）\n")
			sb.WriteString(strings.TrimSpace(repoMapSummary))
			sb.WriteString("\n\n")
		}
		if strings.TrimSpace(moduleDigestsContext) != "" {
			sb.WriteString("## 子模块摘要\n")
			sb.WriteString(strings.TrimSpace(moduleDigestsContext))
			sb.WriteString("\n\n")
		}
		if strings.TrimSpace(refDocsContext) != "" {
			sb.WriteString("## 参考文档上下文\n")
			sb.WriteString(strings.TrimSpace(refDocsContext))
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
		sb.WriteString("\n")
	}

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

func parseStepUsage(payload map[string]any) agent.StepUsage {
	su := agent.StepUsage{}
	if id, ok := payload["stepID"].(string); ok {
		su.StepKey = id
	} else if id, ok := payload["step_id"].(string); ok {
		su.StepKey = id
	}
	su.PromptTokens, su.CachedPromptTokens, su.CompletionTokens = parseUsageNumbers(payload)
	if tc, ok := asInt(payload["toolCalls"]); ok {
		su.ToolCalls = tc
	} else if tc, ok := asInt(payload["tool_calls"]); ok {
		su.ToolCalls = tc
	}
	return su
}

func parseUsageNumbers(payload map[string]any) (prompt, cached, completion int) {
	uMap := payload
	if sub, ok := payload["usage"].(map[string]any); ok {
		uMap = sub
	} else if props, ok := payload["properties"].(map[string]any); ok {
		if sub, ok := props["usage"].(map[string]any); ok {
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
	}
	if v, ok := asInt(uMap["output"]); ok {
		completion = v
	} else if v, ok := asInt(uMap["completion_tokens"]); ok {
		completion = v
	}
	return prompt, cached, completion
}

func extractDeltaText(payload map[string]any) string {
	for _, k := range []string{"delta", "text"} {
		if v, ok := payload[k].(string); ok && v != "" {
			return v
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
