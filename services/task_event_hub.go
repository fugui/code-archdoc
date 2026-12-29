package services

import (
	"sync"
	"time"

	"code-archdoc/pkg/agent"
	"code-archdoc/pkg/security"
	"code-archdoc/pkg/verifier"
)

// TaskEventVO 推送给 TaskCenterPage 与 SSE 客户端的实时任务进度事件（经 Gate 4 凭据脱敏阻断过滤）。
type TaskEventVO struct {
	TaskID         uint      `json:"task_id"`
	Type           string    `json:"type"` // step | tool | delta | slot_done | usage | succeeded | failed | interrupted
	SlotID         string    `json:"slot_id,omitempty"`
	ToolName       string    `json:"tool_name,omitempty"`
	Summary        string    `json:"summary,omitempty"`
	CompletedSlots int       `json:"completed_slots,omitempty"`
	TotalSlots     int       `json:"total_slots,omitempty"`
	Timestamp      time.Time `json:"timestamp"`
}

// TaskEventHub 管理运行中任务的内存 SSE 广播订阅，并强制应用 Gate 4 凭据过滤（ADR-15 D-4）。
type TaskEventHub struct {
	mu       sync.RWMutex
	subs     map[uint]map[chan TaskEventVO]struct{}
	recent   map[uint][]TaskEventVO
	redactor *security.SecretRedactor
}

func NewTaskEventHub() *TaskEventHub {
	return &TaskEventHub{
		subs:     make(map[uint]map[chan TaskEventVO]struct{}),
		recent:   make(map[uint][]TaskEventVO),
		redactor: security.NewSecretRedactor(),
	}
}

// Publish 广播单条任务实时事件；若文本命中 Gate 4 明文凭据则强制替换为安全拦截提示。
func (h *TaskEventHub) Publish(ev TaskEventVO) {
	if h == nil || ev.TaskID == 0 {
		return
	}
	if ev.Timestamp.IsZero() {
		ev.Timestamp = time.Now()
	}
	if ev.Summary != "" {
		if findings := verifier.ScanChannelText(h.redactor, "task_sse", ev.Summary); len(findings) > 0 {
			ev.Summary = "[安全拦截] 实时事件片段命中 Gate 4 凭据保护规则已阻断输出"
		}
	}

	h.mu.Lock()
	hist := h.recent[ev.TaskID]
	hist = append(hist, ev)
	if len(hist) > 100 {
		hist = hist[len(hist)-100:]
	}
	h.recent[ev.TaskID] = hist

	var targets []chan TaskEventVO
	for ch := range h.subs[ev.TaskID] {
		targets = append(targets, ch)
	}
	h.mu.Unlock()

	for _, ch := range targets {
		select {
		case ch <- ev:
		default:
		}
	}
}

// PublishFromAgentEvent 将 pkg/agent 实时事件转换为 TaskEventVO 并广播。
func (h *TaskEventHub) PublishFromAgentEvent(taskID uint, completedSlots, totalSlots int, ev agent.AgentEvent) {
	if h == nil || taskID == 0 {
		return
	}
	summary := ev.Summary
	if summary == "" && ev.ToolName != "" {
		summary = "调用只读工具: " + ev.ToolName
	}
	h.Publish(TaskEventVO{
		TaskID:         taskID,
		Type:           ev.Type,
		SlotID:         ev.SlotID,
		ToolName:       ev.ToolName,
		Summary:        summary,
		CompletedSlots: completedSlots,
		TotalSlots:     totalSlots,
		Timestamp:      ev.Timestamp,
	})
}

// Subscribe 订阅指定任务的实时事件流，并立即返回近期历史缓冲快照。
func (h *TaskEventHub) Subscribe(taskID uint) (history []TaskEventVO, ch <-chan TaskEventVO, unsubscribe func()) {
	c := make(chan TaskEventVO, 64)
	h.mu.Lock()
	history = append([]TaskEventVO(nil), h.recent[taskID]...)
	if h.subs[taskID] == nil {
		h.subs[taskID] = make(map[chan TaskEventVO]struct{})
	}
	h.subs[taskID][c] = struct{}{}
	h.mu.Unlock()

	unsub := func() {
		h.mu.Lock()
		if set, ok := h.subs[taskID]; ok {
			if _, exists := set[c]; exists {
				delete(set, c)
				close(c)
			}
			if len(set) == 0 {
				delete(h.subs, taskID)
			}
		}
		h.mu.Unlock()
	}
	return history, c, unsub
}

// CleanupTask 释放已终态任务的近期事件历史（保留短时后可按需清理）。
func (h *TaskEventHub) CleanupTask(taskID uint) {
	if h == nil {
		return
	}
	h.mu.Lock()
	delete(h.recent, taskID)
	h.mu.Unlock()
}
