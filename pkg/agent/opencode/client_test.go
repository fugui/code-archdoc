package opencode_test

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"code-archdoc/pkg/agent"
	"code-archdoc/pkg/agent/opencode"
)

// fakeOpenCodeServer 模拟 opencode serve v2.6.7（默认）或 v2.4.1（legacy=true）的 HTTP + BasicAuth + /api/event SSE 协议。
type fakeOpenCodeServer struct {
	mu             sync.Mutex
	password       string
	legacy         bool
	pageSize       int
	lastMsgQueries []string
	sessions       map[string]fakeSession
	messages       map[string][]fakeMessage
	sseClients     map[chan string]struct{}
	interrupted    map[string]int
	switchedModels map[string]string
	onPrompt       func(sessionID, promptMsgID, text string, emit func(eventType string, payload map[string]any))
	promptSeq      atomic.Int64
	sessionSeq     atomic.Int64
	eventSeq       atomic.Int64
}

type fakeSession struct {
	ID        string
	Directory string
	ModelID   string
}

type fakeMessage struct {
	ID       string
	Role     string // user | assistant | idle
	ParentID string
	Text     string
	Created  float64
}

func newFakeOpenCodeServer(t *testing.T, password string) (*httptest.Server, *fakeOpenCodeServer) {
	t.Helper()
	return newFakeOpenCodeServerWithMode(t, password, false)
}

func newFakeOpenCodeServerWithMode(t *testing.T, password string, legacy bool) (*httptest.Server, *fakeOpenCodeServer) {
	t.Helper()
	f := &fakeOpenCodeServer{
		password:       password,
		legacy:         legacy,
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
		ver := "2.6.7"
		if f.legacy {
			ver = "2.4.1"
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"version": ver, "status": "ok"})
	})
	mux.HandleFunc("/api/agent", func(w http.ResponseWriter, r *http.Request) {
		if !checkAuth(w, r) {
			return
		}
		if f.legacy {
			_ = json.NewEncoder(w).Encode([]map[string]any{{"name": "archdoc-readonly-docgen"}})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"location": map[string]any{"directory": "/tmp"},
			"data": []map[string]any{
				{"id": "archdoc-readonly-docgen", "name": "archdoc-readonly-docgen"},
			},
		})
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
		ch := make(chan string, 128)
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
		if f.legacy {
			fmt.Fprintf(w, "event: connected\ndata: {\"ok\":true}\n\n")
		} else {
			fmt.Fprintf(w, "data: {\"id\":\"evt_conn\",\"type\":\"server.connected\",\"data\":{\"stream\":\"s1\"}}\n\n")
		}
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
		id := fmt.Sprintf("ses_%d", f.sessionSeq.Add(1))
		f.mu.Lock()
		f.sessions[id] = fakeSession{ID: id, Directory: req.Location.Directory, ModelID: req.Model.ID}
		f.mu.Unlock()
		payload := map[string]any{
			"id":       id,
			"location": map[string]string{"directory": req.Location.Directory},
		}
		if f.legacy {
			_ = json.NewEncoder(w).Encode(payload)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"data": payload})
	})
	mux.HandleFunc("/api/session/", func(w http.ResponseWriter, r *http.Request) {
		if !checkAuth(w, r) {
			return
		}
		rest := strings.TrimPrefix(r.URL.Path, "/api/session/")
		parts := strings.Split(rest, "/")
		sid := parts[0]

		if len(parts) == 1 && r.Method == http.MethodGet {
			f.mu.Lock()
			sess, ok := f.sessions[sid]
			f.mu.Unlock()
			if !ok {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			payload := map[string]any{
				"id":       sess.ID,
				"location": map[string]string{"directory": sess.Directory},
			}
			if f.legacy {
				_ = json.NewEncoder(w).Encode(payload)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"data": payload})
			return
		}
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
			if f.legacy {
				f.broadcast("session.execution.interrupted", map[string]any{"sessionID": sid})
			} else {
				f.broadcast("session.execution.interrupted", map[string]any{"sessionID": sid, "reason": "user"})
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"interrupted": true})
		case "message":
			f.mu.Lock()
			f.lastMsgQueries = append(f.lastMsgQueries, r.URL.RawQuery)
			src := append([]fakeMessage(nil), f.messages[sid]...)
			pageSize := f.pageSize
			f.mu.Unlock()

			if f.legacy {
				out := make([]map[string]any, 0, len(src))
				for _, m := range src {
					item := map[string]any{
						"id":   m.ID,
						"role": m.Role,
						"text": m.Text,
					}
					if m.ParentID != "" {
						item["parentID"] = m.ParentID
					}
					out = append(out, item)
				}
				_ = json.NewEncoder(w).Encode(out)
				return
			}

			// v2.6.7: 携带 cursor 时禁止同时传 order
			q := r.URL.Query()
			cursor := q.Get("cursor")
			if cursor != "" && q.Get("order") != "" {
				w.WriteHeader(http.StatusBadRequest)
				_ = json.NewEncoder(w).Encode(map[string]any{"error": "Do not combine cursor with order"})
				return
			}
			// 构造降序列表（最新在索引 0），无 parentID / role 字段
			desc := make([]map[string]any, 0, len(src))
			for i := len(src) - 1; i >= 0; i-- {
				m := src[i]
				if m.Role == "user" {
					desc = append(desc, map[string]any{
						"id":   m.ID,
						"type": "user",
						"text": m.Text,
						"time": map[string]any{"created": m.Created},
					})
				} else if m.Role == "assistant" {
					desc = append(desc, map[string]any{
						"id":      m.ID,
						"type":    "assistant",
						"content": []map[string]any{{"type": "text", "text": m.Text}},
						"time":    map[string]any{"created": m.Created},
					})
				} else {
					desc = append(desc, map[string]any{
						"id":      m.ID,
						"type":    m.Role,
						"outcome": "succeeded",
						"time":    map[string]any{"created": m.Created},
					})
				}
			}

			start := 0
			if cursor != "" {
				_, _ = fmt.Sscanf(cursor, "offset:%d", &start)
			}
			end := len(desc)
			var nextCursor any = nil
			if pageSize > 0 && start+pageSize < len(desc) {
				end = start + pageSize
				nextCursor = fmt.Sprintf("offset:%d", end)
			}
			if start > len(desc) {
				start = len(desc)
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"data": desc[start:end],
				"cursor": map[string]any{
					"previous": nil,
					"next":     nextCursor,
				},
			})
		case "prompt":
			var req struct {
				Text string `json:"text"`
			}
			_ = json.NewDecoder(r.Body).Decode(&req)
			msgID := fmt.Sprintf("msg_%d", f.promptSeq.Add(1))
			f.mu.Lock()
			f.messages[sid] = append(f.messages[sid], fakeMessage{
				ID:      msgID,
				Role:    "user",
				Text:    req.Text,
				Created: float64(time.Now().UnixMilli()),
			})
			f.mu.Unlock()
			if f.legacy {
				_ = json.NewEncoder(w).Encode(map[string]any{"id": msgID, "messageID": msgID})
			} else {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"data": map[string]any{
						"id":        msgID,
						"sessionID": sid,
						"type":      "user",
						"payload":   map[string]any{"text": req.Text},
						"delivery":  "steer",
					},
				})
			}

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

func (f *fakeOpenCodeServer) broadcast(eventType string, data map[string]any) {
	if data == nil {
		data = map[string]any{}
	}
	var frame string
	if f.legacy {
		data["type"] = eventType
		raw, _ := json.Marshal(data)
		frame = fmt.Sprintf("event: %s\ndata: %s\n\n", eventType, string(raw))
	} else {
		envelope := map[string]any{
			"id":      fmt.Sprintf("evt_%d", f.eventSeq.Add(1)),
			"created": float64(time.Now().UnixMilli()),
			"type":    eventType,
			"data":    data,
		}
		raw, _ := json.Marshal(envelope)
		frame = fmt.Sprintf("data: %s\n\n", string(raw))
	}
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
	now := float64(time.Now().UnixMilli())
	f.messages[sessionID] = append(f.messages[sessionID], fakeMessage{
		ID:       fmt.Sprintf("asst_%d", f.promptSeq.Add(1)),
		Role:     "assistant",
		ParentID: parentPromptMsgID,
		Text:     text,
		Created:  now,
	})
	if !f.legacy {
		f.messages[sessionID] = append(f.messages[sessionID], fakeMessage{
			ID:      fmt.Sprintf("idle_%d", f.promptSeq.Add(1)),
			Role:    "idle",
			Created: now + 1,
		})
	}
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
		// 模拟 v2.6.7 工具调用与步骤事件序列
		for i := 1; i <= 2; i++ {
			callID := fmt.Sprintf("call_%d_%d", n, i)
			emit("session.tool.input.started", map[string]any{
				"sessionID":          sid,
				"assistantMessageID": fmt.Sprintf("asst_step_%d", n),
				"id":                 callID,
				"name":               "read",
			})
			emit("session.tool.called", map[string]any{
				"sessionID":          sid,
				"assistantMessageID": fmt.Sprintf("asst_step_%d", n),
				"id":                 callID,
				"executed":           true,
			})
		}
		emit("session.step.ended", map[string]any{
			"sessionID":          sid,
			"assistantMessageID": fmt.Sprintf("asst_step_%d", n),
			"finish":             "stop",
			"tokens": map[string]any{
				"input":     100,
				"output":    50,
				"reasoning": 0,
				"cache":     map[string]any{"read": 40, "write": 0},
			},
		})
		emit("session.usage.updated", map[string]any{
			"sessionID": sid,
			"tokens": map[string]any{
				"input":     int(n) * 100,
				"output":    int(n) * 50,
				"reasoning": 0,
				"cache":     map[string]any{"read": int(n) * 40, "write": 0},
			},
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
	if !hc.Available || hc.InstanceGen != 7 || hc.Version != "2.6.7" {
		t.Fatalf("HealthCheck 异常: %+v", hc)
	}

	// 2. 同会话逐槽位生成并即时回调持久化
	var persistedSlots []string
	var toolNames []string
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
	}, func(ev agent.AgentEvent) {
		if ev.Type == "tool" {
			toolNames = append(toolNames, ev.ToolName)
		}
	})
	if err != nil {
		t.Fatalf("RunDocument 失败: %v", err)
	}
	if len(res.Slots) != 2 || len(persistedSlots) != 2 {
		t.Fatalf("期望逐槽位落盘 2 个非锁定槽位，实际 slots=%+v persisted=%v", res.Slots, persistedSlots)
	}
	if res.SessionID == "" || res.InstanceGen != 7 {
		t.Fatalf("返回会话坐标异常: %+v", res)
	}
	// 用量去重防双计：2 步 × 100 = 200（绝不是 200 + 200 = 400），CachedPromptTokens=80，ToolCalls=4
	if res.Usage.PromptTokens != 200 || res.Usage.CachedPromptTokens != 80 || res.Usage.CompletionTokens != 100 || res.Usage.ToolCalls != 4 {
		t.Fatalf("用量去重统计异常: %+v", res.Usage)
	}
	if len(toolNames) == 0 || toolNames[0] != "read" {
		t.Fatalf("期望通过 tool.input.started 解析出工具名 read，实际: %v", toolNames)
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

func TestOpenCodeServeClient_LegacyV241Compatibility(t *testing.T) {
	srv, fake := newFakeOpenCodeServerWithMode(t, "secret-pass", true)

	fake.onPrompt = func(sid, promptMsgID, text string, emit func(string, map[string]any)) {
		emit("session.step.completed", map[string]any{
			"sessionID": sid,
			"stepID":    "step-1",
			"usage":     map[string]any{"input": 80, "cache_read": 20, "output": 30},
			"toolCalls": 1,
		})
		emit("message.delta", map[string]any{"sessionID": sid, "delta": "LEGACY_"})
		fake.appendAssistantMessage(sid, promptMsgID, "LEGACY_REPLY_OK")
		emit("session.execution.succeeded", map[string]any{"sessionID": sid})
	}

	client := opencode.NewServeClient(opencode.ClientConfig{
		BaseURL:     srv.URL,
		Password:    "secret-pass",
		InstanceGen: 3,
	})
	defer client.Close()

	hc := client.HealthCheck(context.Background())
	if !hc.Available || hc.Version != "2.4.1" {
		t.Fatalf("旧版 v2.4.1 兼容 HealthCheck 失败: %+v", hc)
	}
	var gotDelta string
	res, err := client.SendChatTurn(context.Background(), agent.ChatTurnRequest{
		RunAttemptID: "legacy-1",
		WorkDir:      "/tmp/repo-legacy",
		Model:        agent.ModelRef{ProviderID: "p", ModelID: "m"},
		Prompt:       "兼容性检查",
	}, func(ev agent.AgentEvent) {
		if ev.Type == "delta" {
			gotDelta += ev.DeltaText
		}
	})
	if err != nil {
		t.Fatalf("旧版 v2.4.1 SendChatTurn 失败: %v", err)
	}
	if res.AnswerText != "LEGACY_REPLY_OK" || gotDelta != "LEGACY_" {
		t.Fatalf("旧版响应/事件异常: res=%+v delta=%q", res, gotDelta)
	}
	if res.Usage.PromptTokens != 80 || res.Usage.CachedPromptTokens != 20 || res.Usage.CompletionTokens != 30 || res.Usage.ToolCalls != 1 {
		t.Fatalf("旧版用量异常: %+v", res.Usage)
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

func TestOpenCodeServeClient_StructuredFailureAndCursorPagination(t *testing.T) {
	srv, fake := newFakeOpenCodeServer(t, "secret-pass")
	fake.pageSize = 2

	var call atomic.Int32
	fake.onPrompt = func(sid, promptMsgID, text string, emit func(string, map[string]any)) {
		if call.Add(1) == 1 {
			emit("session.execution.failed", map[string]any{
				"sessionID": sid,
				"error": map[string]any{
					"type":    "ProviderError",
					"message": "upstream 502 bad gateway",
				},
			})
			return
		}
		// 故意塞入多条无文本助手/idle 噪声，触发分页（且 cursor 查询不得带 order）
		fake.mu.Lock()
		base := float64(time.Now().UnixMilli())
		fake.messages[sid] = append(fake.messages[sid],
			fakeMessage{ID: "asst_target", Role: "assistant", Text: "PAGED_ANSWER_OK", Created: base + 1},
			fakeMessage{ID: "idle_1", Role: "idle", Created: base + 2},
			fakeMessage{ID: "idle_2", Role: "idle", Created: base + 3},
		)
		fake.mu.Unlock()
		emit("session.execution.succeeded", map[string]any{"sessionID": sid})
	}

	client := opencode.NewServeClient(opencode.ClientConfig{
		BaseURL:     srv.URL,
		Password:    "secret-pass",
		InstanceGen: 5,
	})
	defer client.Close()

	_, err := client.SendChatTurn(context.Background(), agent.ChatTurnRequest{
		RunAttemptID: "fail-1",
		WorkDir:      "/tmp/repo-page",
		Model:        agent.ModelRef{ProviderID: "p", ModelID: "m"},
		Prompt:       "触发错误",
	}, nil)
	if err == nil || !strings.Contains(err.Error(), "upstream 502 bad gateway") {
		t.Fatalf("应提取结构化 session.execution.failed 错误消息，实际: %v", err)
	}

	res, err := client.SendChatTurn(context.Background(), agent.ChatTurnRequest{
		RunAttemptID: "page-1",
		WorkDir:      "/tmp/repo-page",
		Model:        agent.ModelRef{ProviderID: "p", ModelID: "m"},
		Prompt:       "触发分页对账",
	}, nil)
	if err != nil {
		t.Fatalf("分页对账失败: %v", err)
	}
	if res.AnswerText != "PAGED_ANSWER_OK" {
		t.Fatalf("期望 PAGED_ANSWER_OK，实际: %q", res.AnswerText)
	}
	fake.mu.Lock()
	queries := append([]string(nil), fake.lastMsgQueries...)
	fake.mu.Unlock()
	if len(queries) < 2 {
		t.Fatalf("期望触发多页 cursor 查询，实际 queries=%v", queries)
	}
	if strings.Contains(queries[1], "order=") {
		t.Fatalf("携带 cursor 时不得同时传递 order 参数: %q", queries[1])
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
			UserAgent:  "archdoc-ua/1.0",
			Models:     []string{"DeepSeek-V3"},
		},
	}, []string{"/tmp/archdoc-ref-123"})
	if err != nil {
		t.Fatalf("BuildServeConfigJSON 失败: %v", err)
	}
	raw := string(cfgBytes)
	for _, mustContain := range []string{
		`"agents"`,
		`"providers"`,
		`"aisdk:@ai-sdk/openai-compatible"`,
		`"settings"`,
		`"headers"`,
		`"archdoc-ua/1.0"`,
		"archdoc-readonly-docgen",
		"*.env",
		"external_directory",
		"/tmp/archdoc-ref-123/*",
		"edit",
		"shell",
		"webfetch",
	} {
		if !strings.Contains(raw, mustContain) {
			t.Fatalf("opencode.json 缺少关键 v2.6.7 配置/安全策略 %q:\n%s", mustContain, raw)
		}
	}
	for _, forbidden := range []string{`"agent":`, `"provider":`, `"options":`, `"npm":`} {
		if strings.Contains(raw, forbidden) {
			t.Fatalf("opencode.json 不应再使用旧版 v1 键名 %q:\n%s", forbidden, raw)
		}
	}

	// 验证相对路径会被规范化为绝对路径 <abs>/* 且自动去重
	relCfgBytes, err := opencode.BuildServeConfigJSON(nil, []string{"./data/ref_views", "data/ref_views"})
	if err != nil {
		t.Fatalf("BuildServeConfigJSON(rel) 失败: %v", err)
	}
	absExpected, absErr := filepath.Abs("./data/ref_views")
	if absErr != nil {
		t.Fatal(absErr)
	}
	wantRule := strings.TrimRight(filepath.ToSlash(absExpected), "/") + "/*"
	var parsedRel struct {
		Permissions []struct {
			Action   string `json:"action"`
			Resource string `json:"resource"`
			Effect   string `json:"effect"`
		} `json:"permissions"`
		Agents map[string]struct {
			Permissions []struct {
				Action   string `json:"action"`
				Resource string `json:"resource"`
				Effect   string `json:"effect"`
			} `json:"permissions"`
		} `json:"agents"`
	}
	if err := json.Unmarshal(relCfgBytes, &parsedRel); err != nil {
		t.Fatalf("解析 relCfgBytes 失败: %v", err)
	}
	topHits := 0
	for _, p := range parsedRel.Permissions {
		if p.Action == "external_directory" && p.Resource == wantRule && p.Effect == "allow" {
			topHits++
		}
	}
	agentHits := 0
	for _, p := range parsedRel.Agents["archdoc-readonly-docgen"].Permissions {
		if p.Action == "external_directory" && p.Resource == wantRule && p.Effect == "allow" {
			agentHits++
		}
	}
	if topHits != 1 || agentHits != 1 {
		t.Fatalf("相对路径 allowedRefDirs 应规范化为顶层与 Agent 各 1 条规则 %q（top=%d agent=%d）:\n%s", wantRule, topHits, agentHits, string(relCfgBytes))
	}
}

func TestOpenCodeServeClient_StreamSecretBlockingAndInstanceGenRebuild(t *testing.T) {
	srv, fake := newFakeOpenCodeServer(t, "secret-pass")

	// 1. 跨 SSE 分片明文凭据实时阻断（使用 v2.6.7 session.text.delta）：必须调用 /interrupt 并返回 ErrSecretBlocked
	fake.onPrompt = func(sid, promptMsgID, text string, emit func(string, map[string]any)) {
		emit("session.text.delta", map[string]any{"sessionID": sid, "assistantMessageID": "a1", "ordinal": 0, "delta": "配置如下 api_key = \"sk-1234567890"})
		emit("session.text.delta", map[string]any{"sessionID": sid, "assistantMessageID": "a1", "ordinal": 0, "delta": "abcdef1234567890abcdef\" 请保存"})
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

func TestManagedServer_EarlyExitAndProbeReasonDiagnostics(t *testing.T) {
	tmp := t.TempDir()

	// 1. 子进程带 stderr 立即退出：应立即失败（远小于 10s）并包含 stderr 信息
	earlyBin := filepath.Join(tmp, "fake-early-exit.sh")
	script := "#!/bin/sh\necho 'boom: bad config schema' >&2\nexit 2\n"
	if err := os.WriteFile(earlyBin, []byte(script), 0755); err != nil {
		t.Fatal(err)
	}
	msEarly := opencode.NewManagedServer(opencode.ServerOptions{
		BinaryPath:          earlyBin,
		RestartGraceTimeout: time.Second,
	})
	defer msEarly.Close()

	start := time.Now()
	err := msEarly.Start(context.Background())
	elapsed := time.Since(start)
	if err == nil {
		t.Fatal("子进程提前退出应返回错误")
	}
	if elapsed > 3*time.Second {
		t.Fatalf("子进程提前退出不应傻等超时，实际耗时 %v", elapsed)
	}
	if !strings.Contains(err.Error(), "boom: bad config schema") {
		t.Fatalf("错误应包含子进程 stderr 摘要，实际: %v", err)
	}

	// 2. 子进程监听但 /api/agent 返回非法对象（缺少 data 数组）：ctx 到期后应保留探活失败原因
	badAgentBin := filepath.Join(tmp, "fake-bad-agent.py")
	pyScript := `#!/usr/bin/env python3
import sys, json
from http.server import HTTPServer, BaseHTTPRequestHandler
args = sys.argv
port = int(args[args.index("--port") + 1])
host = args[args.index("--hostname") + 1]
class H(BaseHTTPRequestHandler):
    def log_message(self, *a): pass
    def do_GET(self):
        self.send_response(200)
        self.send_header("Content-Type", "application/json")
        self.end_headers()
        if self.path == "/api/info":
            self.wfile.write(b'{"version":"9.9.9"}')
        else:
            self.wfile.write(b'{"unexpected":true}')
HTTPServer((host, port), H).serve_forever()
`
	if err := os.WriteFile(badAgentBin, []byte(pyScript), 0755); err != nil {
		t.Fatal(err)
	}
	msBad := opencode.NewManagedServer(opencode.ServerOptions{
		BinaryPath:          badAgentBin,
		RestartGraceTimeout: time.Second,
	})
	defer msBad.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 600*time.Millisecond)
	defer cancel()
	err2 := msBad.Start(ctx)
	if err2 == nil {
		t.Fatal("/api/agent 响应非法应导致启动失败")
	}
	if !strings.Contains(err2.Error(), "探测 /api/agent 失败") {
		t.Fatalf("超时错误应保留最后探活失败原因，实际: %v", err2)
	}
}

func TestBuildOverlayConfigWithoutProviders(t *testing.T) {
	cfgBytes, err := opencode.BuildServeConfigJSON(nil, []string{"/tmp/archdoc-ref-views"})
	if err != nil {
		t.Fatalf("BuildServeConfigJSON(nil) 失败: %v", err)
	}
	raw := string(cfgBytes)
	for _, must := range []string{`"default_agent"`, `"archdoc-readonly-docgen"`, `"agents"`, `"permissions"`, "/tmp/archdoc-ref-views/*"} {
		if !strings.Contains(raw, must) {
			t.Fatalf("纯 Overlay opencode.json 缺少 %q:\n%s", must, raw)
		}
	}
	for _, forbidden := range []string{`"providers"`, `"model"`} {
		if strings.Contains(raw, forbidden) {
			t.Fatalf("纯 Overlay opencode.json 不应包含 %q:\n%s", forbidden, raw)
		}
	}
}

func TestServeClient_ListAvailableModelsSanitizedAndSlashModelID(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/api/model", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"location": map[string]any{"directory": "/tmp"},
			"data": []map[string]any{
				{
					"id":         "/model",
					"modelID":    "/model",
					"providerID": "vllm_local",
					"name":       "Local vLLM",
					"type":       "chat",
					"enabled":    true,
					"settings":   map[string]any{"apiKey": "SECRET_KEY_MUST_NOT_LEAK"},
					"limit":      map[string]any{"context": 131072, "output": 8192},
				},
				{
					"id":         "glm-5.3-flash",
					"modelID":    "glm-5.3-flash",
					"providerID": "zhipuai",
					"name":       "GLM 5.3 Flash",
					"type":       "chat",
					"enabled":    true,
					"settings":   map[string]any{"apiKey": "SECRET_KEY_2"},
					"limit":      map[string]any{"context": 1000000, "output": 65536},
				},
				{
					"id":         "embed-1",
					"modelID":    "embed-1",
					"providerID": "zhipuai",
					"type":       "embedding",
					"enabled":    true,
				},
				{
					"id":         "disabled-1",
					"modelID":    "disabled-1",
					"providerID": "zhipuai",
					"type":       "chat",
					"enabled":    false,
				},
			},
		})
	})
	mux.HandleFunc("/api/model/default", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"location": map[string]any{"directory": "/tmp"},
			"data": map[string]any{
				"id":         "glm-5.3-flash",
				"modelID":    "glm-5.3-flash",
				"providerID": "zhipuai",
				"settings":   map[string]any{"apiKey": "SECRET_DEFAULT_KEY"},
			},
		})
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	cli := opencode.NewServeClient(opencode.ClientConfig{BaseURL: srv.URL, InstanceGen: 1})
	defer cli.Close()

	cat, err := cli.ListAvailableModels(context.Background())
	if err != nil {
		t.Fatalf("ListAvailableModels 失败: %v", err)
	}
	if !cat.Available || cat.DefaultModel != "zhipuai/glm-5.3-flash" {
		t.Fatalf("模型目录状态异常: %+v", cat)
	}
	if len(cat.Models) != 2 {
		t.Fatalf("应过滤掉 embedding 和 disabled 模型，期望 2 个，实际 %+v", cat.Models)
	}
	if cat.Models[0].ID != "zhipuai/glm-5.3-flash" || !cat.Models[0].IsDefault {
		t.Fatalf("默认模型应排在首位: %+v", cat.Models[0])
	}
	if cat.Models[1].ID != "vllm_local//model" || cat.Models[1].ContextLimit != 131072 {
		t.Fatalf("含前导斜杠模型解析异常: %+v", cat.Models[1])
	}
	serialized, _ := json.Marshal(cat)
	if strings.Contains(string(serialized), "SECRET_") || strings.Contains(string(serialized), "apiKey") {
		t.Fatalf("返回给前端的模型目录严禁泄露 API Key: %s", string(serialized))
	}
}

func TestServeClient_CreateSessionOmitsModelWhenEmptyAndPreservesSlashModel(t *testing.T) {
	var seenBodies []string
	var mu sync.Mutex
	mux := http.NewServeMux()
	mux.HandleFunc("/api/session", func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		b, _ := json.Marshal(body)
		mu.Lock()
		seenBodies = append(seenBodies, string(b))
		mu.Unlock()
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id":       "ses-m1",
			"location": map[string]any{"directory": "/tmp/ws"},
		})
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	cli := opencode.NewServeClient(opencode.ClientConfig{BaseURL: srv.URL, InstanceGen: 1})
	defer cli.Close()

	if _, err := cli.CreateSession(context.Background(), "/tmp/ws", agent.ModelRef{}); err != nil {
		t.Fatalf("空 ModelRef 创建会话失败: %v", err)
	}
	if _, err := cli.CreateSession(context.Background(), "/tmp/ws", agent.ModelRef{OpenCodeModel: "vllm_local//model"}); err != nil {
		t.Fatalf("vllm_local//model 创建会话失败: %v", err)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(seenBodies) != 2 {
		t.Fatalf("期望 2 次 CreateSession 请求，实际 %d", len(seenBodies))
	}
	if strings.Contains(seenBodies[0], `"model"`) {
		t.Fatalf("未指定模型时应省略 model 字段以跟随宿主机默认: %s", seenBodies[0])
	}
	if !strings.Contains(seenBodies[1], `"providerID":"vllm_local"`) || !strings.Contains(seenBodies[1], `"id":"/model"`) {
		t.Fatalf("含前导斜杠模型应拆分为 providerID=vllm_local id=/model: %s", seenBodies[1])
	}
}

func TestServeClient_AllowInitialLockedSeedOnlyWhenEmpty(t *testing.T) {
	srv, fake := newFakeOpenCodeServer(t, "secret-pass")
	defer srv.Close()

	var prompted []string
	var mu sync.Mutex
	fake.onPrompt = func(sid, promptMsgID, text string, emit func(string, map[string]any)) {
		mu.Lock()
		prompted = append(prompted, text)
		mu.Unlock()
		switch {
		case strings.Contains(text, "slot_seed_empty"):
			fake.appendAssistantMessage(sid, promptMsgID, `{"slots":{"slot_seed_empty":{"markdown":"首次种子内容"}}}`)
		default:
			fake.appendAssistantMessage(sid, promptMsgID, `{"slots":{"slot_unexpected":{"markdown":"不应出现"}}}`)
		}
		emit("session.execution.succeeded", map[string]any{"sessionID": sid})
	}

	client := opencode.NewServeClient(opencode.ClientConfig{
		BaseURL:     srv.URL,
		Password:    "secret-pass",
		InstanceGen: 9,
	})
	defer client.Close()

	res, err := client.RunDocument(context.Background(), agent.DocGenRequest{
		RunAttemptID: "attempt-seed",
		WorkDir:      "/tmp/repo-seed",
		Model:        agent.ModelRef{ProviderID: "archdoc_ep", ModelID: "model-a"},
		DocTypeSlug:  "data-and-contract",
		DocTypeName:  "数据模型与接口契约",
		BatchSize:    1,
		Slots: []agent.SlotPromptSpec{
			{SlotID: "slot_seed_empty", Title: "1. 首次种子锁定槽位", Ownership: "locked", AllowInitialLockedSeed: true, ExistingMarkdown: ""},
			{SlotID: "slot_locked_default", Title: "2. 默认锁定槽位", Ownership: "locked", AllowInitialLockedSeed: false, ExistingMarkdown: ""},
			{SlotID: "slot_locked_with_prior", Title: "3. 已有正文锁定槽位", Ownership: "locked", AllowInitialLockedSeed: true, ExistingMarkdown: "人工内容"},
		},
	}, nil)
	if err != nil {
		t.Fatalf("RunDocument 失败: %v", err)
	}
	if len(res.Slots) != 1 || res.Slots["slot_seed_empty"].Markdown != "首次种子内容" {
		t.Fatalf("仅允许下发 AllowInitialLockedSeed=true 且无既有正文的 locked 槽位，实际: %+v", res.Slots)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(prompted) != 1 || !strings.Contains(prompted[0], "默认人工锁定槽位的首次草稿生成") {
		t.Fatalf("期望仅发送 1 次 prompt 且包含首次草稿生成说明，实际 count=%d text=%v", len(prompted), prompted)
	}
}

func TestServeClient_ProbeSessionCompatAndWarmHandoffBootstrapSplit(t *testing.T) {
	for _, legacy := range []bool{false, true} {
		name := "wrapped_data"
		if legacy {
			name = "bare_json"
		}
		t.Run(name, func(t *testing.T) {
			srv, fake := newFakeOpenCodeServer(t, "pass-123")
			fake.legacy = legacy
			defer srv.Close()

			var mu sync.Mutex
			var prompted []string
			fake.onPrompt = func(sid, promptMsgID, text string, emit func(string, map[string]any)) {
				mu.Lock()
				prompted = append(prompted, text)
				mu.Unlock()
				fake.appendAssistantMessage(sid, promptMsgID, `{"slots":{"overview":{"markdown":"温会话生成内容"}}}`)
				emit("session.execution.succeeded", map[string]any{"sessionID": sid})
			}

			client := opencode.NewServeClient(opencode.ClientConfig{
				BaseURL:     srv.URL,
				Password:    "pass-123",
				InstanceGen: 5,
			})
			defer client.Close()

			warmSID, err := client.CreateSession(context.Background(), "/tmp/repo-warm", agent.ModelRef{})
			if err != nil {
				t.Fatalf("CreateSession failed: %v", err)
			}
			// 1. ProbeSession 正常匹配（包括默认空模型场景）
			if err := client.ProbeSession(context.Background(), warmSID, "/tmp/repo-warm"); err != nil {
				t.Fatalf("ProbeSession 期望成功，实际: %v", err)
			}
			// 2. ProbeSession 目录不一致必须报错
			if err := client.ProbeSession(context.Background(), warmSID, "/tmp/other-repo"); err == nil {
				t.Fatal("ProbeSession 目录不匹配应返回错误")
			}
			// 3. ProbeSession 会话不存在必须报错
			if err := client.ProbeSession(context.Background(), "ses_not_exists", "/tmp/repo-warm"); err == nil {
				t.Fatal("ProbeSession 不存在会话应返回错误")
			}

			// 4. 命中温会话交接：跳过环境导览层 (RepoMap/RefDocs)，但强制注入正式写作契约层 (SystemPrompt/Brief/ModuleDigests/ReviewGuidance)
			res, err := client.RunDocument(context.Background(), agent.DocGenRequest{
				RunAttemptID:           "attempt-warm",
				WorkDir:                "/tmp/repo-warm",
				Model:                  agent.ModelRef{}, // 默认模型下 SwitchModel 为空操作，依赖 ProbeSession 真实探活
				WarmSessionID:          warmSID,
				WarmInstanceGen:        5,
				SkipWorkspaceBootstrap: true,
				DocTypeSlug:            "system-architecture",
				DocTypeName:            "系统架构",
				SystemPrompt:           "STRICT_WRITING_CONTRACT_PROMPT",
				RepoMapSummary:         "ENV_TOUR_REPOMAP_SUMMARY",
				RefDocsContext:         "ENV_TOUR_REFDOCS_LIST",
				ModuleDigestsContext:   "WRITING_CONTRACT_MODULE_DIGEST",
				ReviewGuidance:         "WRITING_CONTRACT_REVIEW_RULE",
				GenerationBriefContext: "WRITING_CONTRACT_FROZEN_BLUEPRINT",
				Slots: []agent.SlotPromptSpec{
					{SlotID: "overview", Title: "1. 概览", Ownership: "auto", Required: true},
				},
			}, nil)
			if err != nil {
				t.Fatalf("Warm RunDocument 失败: %v", err)
			}
			if res.SessionID != warmSID {
				t.Fatalf("期望复用温会话 %q，实际 %q", warmSID, res.SessionID)
			}
			mu.Lock()
			firstPrompt := prompted[0]
			mu.Unlock()
			if strings.Contains(firstPrompt, "ENV_TOUR_REPOMAP_SUMMARY") || strings.Contains(firstPrompt, "ENV_TOUR_REFDOCS_LIST") {
				t.Fatalf("命中温会话应跳过环境导览层，实际 prompt:\n%s", firstPrompt)
			}
			for _, must := range []string{
				"STRICT_WRITING_CONTRACT_PROMPT",
				"WRITING_CONTRACT_MODULE_DIGEST",
				"WRITING_CONTRACT_REVIEW_RULE",
				"WRITING_CONTRACT_FROZEN_BLUEPRINT",
			} {
				if !strings.Contains(firstPrompt, must) {
					t.Fatalf("命中温会话首槽位必须强制注入正式写作契约 %q，实际 prompt:\n%s", must, firstPrompt)
				}
			}

			// 5. 删除会话后温会话探测失败 -> 自动安全回退为新建会话且注入全量环境导览层
			if err := client.DeleteSession(context.Background(), warmSID); err != nil {
				t.Fatalf("DeleteSession 失败: %v", err)
			}
			resFallback, err := client.RunDocument(context.Background(), agent.DocGenRequest{
				RunAttemptID:           "attempt-fallback",
				WorkDir:                "/tmp/repo-warm",
				Model:                  agent.ModelRef{},
				WarmSessionID:          warmSID,
				WarmInstanceGen:        5,
				SkipWorkspaceBootstrap: true,
				DocTypeSlug:            "system-architecture",
				DocTypeName:            "系统架构",
				SystemPrompt:           "STRICT_WRITING_CONTRACT_PROMPT",
				RepoMapSummary:         "ENV_TOUR_REPOMAP_SUMMARY",
				Slots: []agent.SlotPromptSpec{
					{SlotID: "overview", Title: "1. 概览", Ownership: "auto", Required: true},
				},
			}, nil)
			if err != nil {
				t.Fatalf("Fallback RunDocument 失败: %v", err)
			}
			if resFallback.SessionID == warmSID {
				t.Fatalf("探测失效后应无感新建会话，实际仍返回 %q", resFallback.SessionID)
			}
			mu.Lock()
			secondPrompt := prompted[1]
			mu.Unlock()
			if !strings.Contains(secondPrompt, "ENV_TOUR_REPOMAP_SUMMARY") {
				t.Fatalf("回退新建会话后必须重新注入环境导览层，实际 prompt:\n%s", secondPrompt)
			}
		})
	}
}
