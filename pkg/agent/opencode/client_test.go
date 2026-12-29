package opencode_test

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"code-archdoc/pkg/agent"
	"code-archdoc/pkg/agent/opencode"
)

// fakeOpenCodeServer 模拟 opencode serve v2.4.1+ 的 HTTP + BasicAuth + /api/event SSE 协议。
type fakeOpenCodeServer struct {
	mu             sync.Mutex
	password       string
	sessions       map[string]fakeSession
	messages       map[string][]fakeMessage
	sseClients     map[chan string]struct{}
	interrupted    map[string]int
	switchedModels map[string]string
	onPrompt       func(sessionID, promptMsgID, text string, emit func(eventType string, payload map[string]any))
	promptSeq      atomic.Int64
	sessionSeq     atomic.Int64
}

type fakeSession struct {
	ID        string
	Directory string
	ModelID   string
}

type fakeMessage struct {
	ID       string `json:"id"`
	Role     string `json:"role"`
	ParentID string `json:"parentID,omitempty"`
	Text     string `json:"text"`
}

func newFakeOpenCodeServer(t *testing.T, password string) (*httptest.Server, *fakeOpenCodeServer) {
	t.Helper()
	f := &fakeOpenCodeServer{
		password:       password,
		sessions:       make(map[string]fakeSession),
		messages:       make(map[string][]fakeMessage),
		sseClients:     make(map[chan string]struct{}),
		interrupted:    make(map[string]int),
		switchedModels: make(map[string]string),
	}

	mux := http.NewServeMux()
	checkAuth := func(w http.ResponseWriter, r *http.Request) bool {
		want := "Basic " + base64.StdEncoding.EncodeToString([]byte("opencode:"+password))
		if r.Header.Get("Authorization") != want {
			w.WriteHeader(http.StatusUnauthorized)
			return false
		}
		return true
	}

	mux.HandleFunc("/api/info", func(w http.ResponseWriter, r *http.Request) {
		if !checkAuth(w, r) {
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"version": "2.4.1", "status": "ok"})
	})
	mux.HandleFunc("/api/agent", func(w http.ResponseWriter, r *http.Request) {
		if !checkAuth(w, r) {
			return
		}
		_ = json.NewEncoder(w).Encode([]map[string]any{{"name": "archdoc-readonly-docgen"}})
	})
	mux.HandleFunc("/api/event", func(w http.ResponseWriter, r *http.Request) {
		if !checkAuth(w, r) {
			return
		}
		flusher, ok := w.(http.Flusher)
		if !ok {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		// 先注册 SSE 订阅者再返回 200/connected，避免客户端收到 headers 后立即 /prompt 产生事件丢失竞态
		ch := make(chan string, 64)
		f.mu.Lock()
		f.sseClients[ch] = struct{}{}
		f.mu.Unlock()
		defer func() {
			f.mu.Lock()
			delete(f.sseClients, ch)
			f.mu.Unlock()
		}()

		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		fmt.Fprintf(w, "event: connected\ndata: {\"ok\":true}\n\n")
		flusher.Flush()

		for {
			select {
			case <-r.Context().Done():
				return
			case msg := <-ch:
				_, _ = w.Write([]byte(msg))
				flusher.Flush()
			}
		}
	})
	mux.HandleFunc("/api/session", func(w http.ResponseWriter, r *http.Request) {
		if !checkAuth(w, r) {
			return
		}
		if r.Method != http.MethodPost {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		var req struct {
			Location struct {
				Directory string `json:"directory"`
			} `json:"location"`
			Model struct {
				ProviderID string `json:"providerID"`
				ID         string `json:"id"`
			} `json:"model"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		id := fmt.Sprintf("sess-%d", f.sessionSeq.Add(1))
		f.mu.Lock()
		f.sessions[id] = fakeSession{ID: id, Directory: req.Location.Directory, ModelID: req.Model.ID}
		f.mu.Unlock()
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id":       id,
			"location": map[string]string{"directory": req.Location.Directory},
		})
	})
	mux.HandleFunc("/api/session/", func(w http.ResponseWriter, r *http.Request) {
		if !checkAuth(w, r) {
			return
		}
		rest := strings.TrimPrefix(r.URL.Path, "/api/session/")
		parts := strings.Split(rest, "/")
		sid := parts[0]

		if len(parts) == 1 && r.Method == http.MethodDelete {
			f.mu.Lock()
			delete(f.sessions, sid)
			f.mu.Unlock()
			w.WriteHeader(http.StatusNoContent)
			return
		}
		if len(parts) < 2 {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		action := parts[1]
		switch action {
		case "model":
			var req struct {
				Model struct {
					ProviderID string `json:"providerID"`
					ID         string `json:"id"`
				} `json:"model"`
			}
			_ = json.NewDecoder(r.Body).Decode(&req)
			f.mu.Lock()
			s := f.sessions[sid]
			s.ModelID = req.Model.ID
			f.sessions[sid] = s
			f.switchedModels[sid] = req.Model.ID
			f.mu.Unlock()
			w.WriteHeader(http.StatusNoContent)
		case "interrupt":
			f.mu.Lock()
			f.interrupted[sid]++
			f.mu.Unlock()
			f.broadcast("session.execution.interrupted", map[string]any{"sessionID": sid})
			_ = json.NewEncoder(w).Encode(map[string]any{"interrupted": true})
		case "message":
			f.mu.Lock()
			msgs := append([]fakeMessage(nil), f.messages[sid]...)
			f.mu.Unlock()
			_ = json.NewEncoder(w).Encode(msgs)
		case "prompt":
			var req struct {
				Text string `json:"text"`
			}
			_ = json.NewDecoder(r.Body).Decode(&req)
			msgID := fmt.Sprintf("msg-%d", f.promptSeq.Add(1))
			f.mu.Lock()
			f.messages[sid] = append(f.messages[sid], fakeMessage{ID: msgID, Role: "user", Text: req.Text})
			f.mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{"id": msgID, "messageID": msgID})

			if f.onPrompt != nil {
				go f.onPrompt(sid, msgID, req.Text, f.broadcast)
			}
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	})

	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv, f
}

func (f *fakeOpenCodeServer) broadcast(eventType string, payload map[string]any) {
	if payload == nil {
		payload = map[string]any{}
	}
	payload["type"] = eventType
	raw, _ := json.Marshal(payload)
	frame := fmt.Sprintf("event: %s\ndata: %s\n\n", eventType, string(raw))
	f.mu.Lock()
	defer f.mu.Unlock()
	for ch := range f.sseClients {
		select {
		case ch <- frame:
		default:
		}
	}
}

func (f *fakeOpenCodeServer) appendAssistantMessage(sessionID, parentPromptMsgID, text string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.messages[sessionID] = append(f.messages[sessionID], fakeMessage{
		ID:       fmt.Sprintf("asst-%d", f.promptSeq.Add(1)),
		Role:     "assistant",
		ParentID: parentPromptMsgID,
		Text:     text,
	})
}

func TestOpenCodeServeClient_PerSlotGenerationAndModelSwitchAndReconciliation(t *testing.T) {
	srv, fake := newFakeOpenCodeServer(t, "secret-pass")

	var promptCount atomic.Int32
	fake.onPrompt = func(sid, promptMsgID, text string, emit func(string, map[string]any)) {
		n := promptCount.Add(1)
		slotID := "slot_a"
		md := "模块边界详细说明正文，包含 `main.go` 入口。"
		if strings.Contains(text, "slot_b") {
			slotID = "slot_b"
			md = "并发模型详细说明正文，包含锁粒度分析。"
		}
		emit("session.step.completed", map[string]any{
			"sessionID": sid,
			"stepID":    fmt.Sprintf("step-%d", n),
			"usage":     map[string]any{"input": 100, "cache_read": 40, "output": 50},
			"toolCalls": 2,
		})
		emit("session.usage.updated", map[string]any{
			"sessionID": sid,
			"usage":     map[string]any{"input": int(n) * 100, "cache_read": int(n) * 40, "output": int(n) * 50},
		})
		reply := fmt.Sprintf(`{"slots": {%q: {"markdown": %q, "cited_anchors": [{"file_path": "main.go", "fq_symbol": "main", "line_start": 1, "line_end": 5}]}}}`, slotID, md)
		fake.appendAssistantMessage(sid, promptMsgID, reply)
		emit("session.execution.succeeded", map[string]any{"sessionID": sid})
	}

	client := opencode.NewServeClient(opencode.ClientConfig{
		BaseURL:     srv.URL,
		Password:    "secret-pass",
		InstanceGen: 7,
	})
	defer client.Close()

	// 1. HealthCheck
	hc := client.HealthCheck(context.Background())
	if !hc.Available || hc.InstanceGen != 7 || hc.Version != "2.4.1" {
		t.Fatalf("HealthCheck 异常: %+v", hc)
	}

	// 2. 同会话逐槽位生成并即时回调持久化
	var persistedSlots []string
	res, err := client.RunDocument(context.Background(), agent.DocGenRequest{
		RunAttemptID: "attempt-1",
		WorkDir:      "/tmp/repo-alpha",
		Model:        agent.ModelRef{ProviderID: "archdoc_ep", ModelID: "model-a"},
		DocTypeSlug:  "system-architecture",
		DocTypeName:  "系统架构",
		BatchSize:    1,
		Slots: []agent.SlotPromptSpec{
			{SlotID: "slot_a", Title: "1. 边界", Ownership: "auto", Required: true, Instruction: "说明边界"},
			{SlotID: "slot_b", Title: "2. 并发", Ownership: "auto", Required: true, Instruction: "说明并发"},
			{SlotID: "slot_locked", Title: "3. 锁定", Ownership: "locked", Required: false},
		},
		OnSlotCompleted: func(slot agent.SlotOutput) error {
			persistedSlots = append(persistedSlots, slot.SlotID)
			return nil
		},
	}, nil)
	if err != nil {
		t.Fatalf("RunDocument 失败: %v", err)
	}
	if len(res.Slots) != 2 || len(persistedSlots) != 2 {
		t.Fatalf("期望逐槽位落盘 2 个非锁定槽位，实际 slots=%+v persisted=%v", res.Slots, persistedSlots)
	}
	if res.SessionID == "" || res.InstanceGen != 7 {
		t.Fatalf("返回会话坐标异常: %+v", res)
	}
	// 用量去重防双计：2 步 × 100 = 200（绝不是 200 + 200 = 400）
	if res.Usage.PromptTokens != 200 || res.Usage.CompletionTokens != 100 || res.Usage.ToolCalls != 4 {
		t.Fatalf("用量去重统计异常: %+v", res.Usage)
	}

	// 3. 复用同一会话切模（必须调用 POST /api/session/{id}/model）
	fake.onPrompt = func(sid, promptMsgID, text string, emit func(string, map[string]any)) {
		fake.appendAssistantMessage(sid, promptMsgID, "基于最新模型回答：订单超时为 30 秒。")
		emit("session.execution.succeeded", map[string]any{"sessionID": sid})
	}
	chatRes, err := client.SendChatTurn(context.Background(), agent.ChatTurnRequest{
		SessionID:    res.SessionID,
		InstanceGen:  7,
		RunAttemptID: "chat-1",
		WorkDir:      "/tmp/repo-alpha",
		Model:        agent.ModelRef{ProviderID: "archdoc_ep", ModelID: "model-b"},
		Prompt:       "订单超时是多少？",
	}, nil)
	if err != nil {
		t.Fatalf("SendChatTurn 失败: %v", err)
	}
	if chatRes.RebuiltSession || chatRes.SessionID != res.SessionID {
		t.Fatalf("同 instance_gen 应复用原会话，实际 %+v", chatRes)
	}
	fake.mu.Lock()
	switched := fake.switchedModels[res.SessionID]
	fake.mu.Unlock()
	if switched != "model-b" {
		t.Fatalf("期望调用 /api/session/{id}/model 切换到 model-b，实际 %q", switched)
	}
}

func TestOpenCodeServeClient_CancelDoesNotReturnPreviousTurnAnswer(t *testing.T) {
	srv, fake := newFakeOpenCodeServer(t, "secret-pass")

	var turn atomic.Int32
	fake.onPrompt = func(sid, promptMsgID, text string, emit func(string, map[string]any)) {
		if turn.Add(1) == 1 {
			fake.appendAssistantMessage(sid, promptMsgID, "TURN_1_OLD_ANSWER")
			emit("session.execution.succeeded", map[string]any{"sessionID": sid})
			return
		}
		// 第二轮故意阻塞等待被 cancel/interrupt，绝不产生第二轮助手回复
	}

	client := opencode.NewServeClient(opencode.ClientConfig{
		BaseURL:     srv.URL,
		Password:    "secret-pass",
		InstanceGen: 1,
	})
	defer client.Close()

	r1, err := client.SendChatTurn(context.Background(), agent.ChatTurnRequest{
		RunAttemptID: "turn-1",
		WorkDir:      "/tmp/repo-beta",
		Model:        agent.ModelRef{ProviderID: "p", ModelID: "m"},
		Prompt:       "第一轮提问",
	}, nil)
	if err != nil || r1.AnswerText != "TURN_1_OLD_ANSWER" {
		t.Fatalf("第一轮应成功返回 TURN_1_OLD_ANSWER: res=%+v err=%v", r1, err)
	}

	// 第二轮立即取消：必须调用 /interrupt 且绝不能误取 TURN_1_OLD_ANSWER！
	ctx2, cancel2 := context.WithTimeout(context.Background(), 120*time.Millisecond)
	defer cancel2()
	r2, err2 := client.SendChatTurn(ctx2, agent.ChatTurnRequest{
		SessionID:    r1.SessionID,
		InstanceGen:  1,
		RunAttemptID: "turn-2",
		WorkDir:      "/tmp/repo-beta",
		Model:        agent.ModelRef{ProviderID: "p", ModelID: "m"},
		Prompt:       "第二轮慢请求",
	}, nil)
	if err2 == nil {
		t.Fatalf("第二轮取消后绝不能成功返回旧回答，实际 r2=%+v", r2)
	}
	if r2 != nil && strings.Contains(r2.AnswerText, "TURN_1_OLD_ANSWER") {
		t.Fatalf("P0-2 严重缺陷：第二轮取消后误取了第一轮答案！")
	}
	fake.mu.Lock()
	intCount := fake.interrupted[r1.SessionID]
	fake.mu.Unlock()
	if intCount == 0 {
		t.Fatalf("取消后应调用 POST /api/session/{id}/interrupt")
	}
}

func TestOpenCodeServeClient_IdleWatchdogTriggersInterruptAndPreservesPartialSlots(t *testing.T) {
	srv, fake := newFakeOpenCodeServer(t, "secret-pass")

	var callNo atomic.Int32
	fake.onPrompt = func(sid, promptMsgID, text string, emit func(string, map[string]any)) {
		if callNo.Add(1) == 1 {
			reply := `{"slots": {"slot_1": {"markdown": "已完成的第一章正文。"}}}`
			fake.appendAssistantMessage(sid, promptMsgID, reply)
			emit("session.execution.succeeded", map[string]any{"sessionID": sid})
			return
		}
		// 第二章彻底挂死不发任何事件 -> 触发无进展看门狗
	}

	client := opencode.NewServeClient(opencode.ClientConfig{
		BaseURL:     srv.URL,
		Password:    "secret-pass",
		InstanceGen: 2,
	})
	defer client.Close()

	res, err := client.RunDocument(context.Background(), agent.DocGenRequest{
		RunAttemptID: "idle-test",
		WorkDir:      "/tmp/repo-gamma",
		Model:        agent.ModelRef{ProviderID: "p", ModelID: "m"},
		BatchSize:    1,
		TaskTimeout:  5 * time.Second,
		IdleTimeout:  120 * time.Millisecond,
		Slots: []agent.SlotPromptSpec{
			{SlotID: "slot_1", Title: "1. 第一章", Ownership: "auto", Required: true},
			{SlotID: "slot_2", Title: "2. 第二章", Ownership: "auto", Required: true},
		},
	}, nil)
	if err == nil {
		t.Fatal("第二章无进展卡死应返回超时错误")
	}
	if res == nil || len(res.Slots) != 1 || res.Slots["slot_1"].Markdown != "已完成的第一章正文。" {
		t.Fatalf("卡死中断后应完整保留已完成的 slot_1，实际: %+v", res)
	}
	if len(res.MissingSlotIDs) != 1 || res.MissingSlotIDs[0] != "slot_2" {
		t.Fatalf("期望 MissingSlotIDs=[slot_2]，实际: %+v", res.MissingSlotIDs)
	}
}

func TestBuildReadOnlyServeConfigDeniesSensitiveAndWriteTools(t *testing.T) {
	cfgBytes, err := opencode.BuildServeConfigJSON([]opencode.ProviderBridgeConfig{
		{
			ProviderID: "archdoc_ep",
			BaseURL:    "http://10.0.0.1:8000/v1",
			APIKey:     "sk-internal-test",
			Models:     []string{"DeepSeek-V3"},
		},
	}, []string{"/tmp/archdoc-ref-123"})
	if err != nil {
		t.Fatalf("BuildServeConfigJSON 失败: %v", err)
	}
	raw := string(cfgBytes)
	for _, mustContain := range []string{
		"archdoc-readonly-docgen",
		"*.env",
		"external_directory",
		"/tmp/archdoc-ref-123/*",
		"edit",
		"shell",
		"webfetch",
	} {
		if !strings.Contains(raw, mustContain) {
			t.Fatalf("opencode.json 缺少关键只读安全策略 %q:\n%s", mustContain, raw)
		}
	}
}

func TestOpenCodeServeClient_StreamSecretBlockingAndInstanceGenRebuild(t *testing.T) {
	srv, fake := newFakeOpenCodeServer(t, "secret-pass")

	// 1. 跨 SSE 分片明文凭据实时阻断：必须调用 /interrupt 并返回 ErrSecretBlocked
	fake.onPrompt = func(sid, promptMsgID, text string, emit func(string, map[string]any)) {
		emit("message.delta", map[string]any{"sessionID": sid, "delta": "配置如下 api_key = \"sk-1234567890"})
		emit("message.delta", map[string]any{"sessionID": sid, "delta": "abcdef1234567890abcdef\" 请保存"})
		fake.appendAssistantMessage(sid, promptMsgID, "leaked")
		emit("session.execution.succeeded", map[string]any{"sessionID": sid})
	}

	cli1 := opencode.NewServeClient(opencode.ClientConfig{
		BaseURL:     srv.URL,
		Password:    "secret-pass",
		InstanceGen: 10,
	})
	defer cli1.Close()

	_, err := cli1.SendChatTurn(context.Background(), agent.ChatTurnRequest{
		RunAttemptID: "sec-1",
		WorkDir:      "/tmp/repo-sec",
		Model:        agent.ModelRef{ProviderID: "p", ModelID: "m"},
		Prompt:       "输出配置",
	}, nil)
	if err == nil || !strings.Contains(err.Error(), "Gate 4") {
		t.Fatalf("跨 SSE 分片凭据应返回 ErrSecretBlocked，实际: %v", err)
	}

	// 2. instance_gen 变更（模拟 opencode serve 重启）必须自动无感重建会话并透传基线对齐提示
	var gotPrompt string
	fake.onPrompt = func(sid, promptMsgID, text string, emit func(string, map[string]any)) {
		gotPrompt = text
		fake.appendAssistantMessage(sid, promptMsgID, "已基于最新人工内容完成精修。")
		emit("session.execution.succeeded", map[string]any{"sessionID": sid})
	}
	cli2 := opencode.NewServeClient(opencode.ClientConfig{
		BaseURL:     srv.URL,
		Password:    "secret-pass",
		InstanceGen: 11, // 代次已递增
	})
	defer cli2.Close()

	res, err := cli2.SendChatTurn(context.Background(), agent.ChatTurnRequest{
		SessionID:               "old-sess-from-gen-10",
		InstanceGen:             10,
		RunAttemptID:            "rebuild-1",
		WorkDir:                 "/tmp/repo-sec",
		Model:                   agent.ModelRef{ProviderID: "p", ModelID: "m"},
		Prompt:                  "补充重试时序图",
		BaselineAlignmentPrompt: "【人工基线对齐】用户刚刚手工编辑了第 1 章，请以此为准。",
	}, nil)
	if err != nil {
		t.Fatalf("重启后无感重建失败: %v", err)
	}
	if !res.RebuiltSession || res.SessionID == "old-sess-from-gen-10" || res.InstanceGen != 11 {
		t.Fatalf("期望重建新会话且 InstanceGen=11，实际: %+v", res)
	}
	if !strings.Contains(gotPrompt, "人工基线对齐") {
		t.Fatalf("未注入手工编辑基线对齐提示: %q", gotPrompt)
	}
}
