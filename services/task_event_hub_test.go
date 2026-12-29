package services

import (
	"strings"
	"testing"
)

func TestTaskEventHubBlocksCrossChunkSecret(t *testing.T) {
	hub := NewTaskEventHub()
	_, ch, unsub := hub.Subscribe(42)
	defer unsub()

	hub.Publish(TaskEventVO{
		TaskID:  42,
		Type:    "delta",
		Summary: "配置示例 token = \"ghp_1234567890",
	})
	hub.Publish(TaskEventVO{
		TaskID:  42,
		Type:    "delta",
		Summary: "abcdef1234567890abcdef123456\" 结束",
	})

	ev1 := <-ch
	ev2 := <-ch
	if strings.Contains(ev1.Summary+ev2.Summary, "ghp_1234567890abcdef1234567890abcdef123456") {
		t.Fatalf("跨分片明文凭据未被 TaskEventHub 阻断: ev1=%q ev2=%q", ev1.Summary, ev2.Summary)
	}
	if !strings.Contains(ev2.Summary, "Gate 4") {
		t.Fatalf("期望第二个分片被替换为 Gate 4 拦截提示，实际 %q", ev2.Summary)
	}

	hub.CleanupTask(42)
	hub.mu.RLock()
	_, hasScanner := hub.scanners[42]
	_, hasRecent := hub.recent[42]
	hub.mu.RUnlock()
	if hasScanner || hasRecent {
		t.Fatalf("CleanupTask 应同时清理 recent 与 scanners 缓冲: scanner=%v recent=%v", hasScanner, hasRecent)
	}
}

func TestTaskEventHubIsolatesScannerByEventType(t *testing.T) {
	hub := NewTaskEventHub()
	_, ch, unsub := hub.Subscribe(77)
	defer unsub()

	// 不同事件类型各自携带半段片段，不应跨事件类型拼接误报
	hub.Publish(TaskEventVO{
		TaskID:  77,
		Type:    "step",
		Summary: "prefix ghp_1234567890",
	})
	hub.Publish(TaskEventVO{
		TaskID:  77,
		Type:    "tool",
		Summary: "abcdef1234567890abcdef123456 suffix",
	})

	evStep := <-ch
	evTool := <-ch
	if strings.Contains(evStep.Summary, "Gate 4") || strings.Contains(evTool.Summary, "Gate 4") {
		t.Fatalf("不同事件类型不应共享滑动窗口导致误报: step=%q tool=%q", evStep.Summary, evTool.Summary)
	}

	// 同类型事件跨分片拼接依然必须拦截，且互不影响其他类型
	hub.Publish(TaskEventVO{
		TaskID:  77,
		Type:    "step",
		Summary: "abcdef1234567890abcdef123456 done",
	})
	evStep2 := <-ch
	if !strings.Contains(evStep2.Summary, "Gate 4") {
		t.Fatalf("同一事件类型 (step) 跨分片凭据必须被 Gate 4 阻断，实际 %q", evStep2.Summary)
	}

	// 不同任务间互不干扰
	hub.CleanupTask(77)
	hub.mu.RLock()
	_, hasScanner := hub.scanners[77]
	_, hasRecent := hub.recent[77]
	hub.mu.RUnlock()
	if hasScanner || hasRecent {
		t.Fatalf("CleanupTask 应清理任务下所有 eventType 的扫描器缓冲: scanner=%v recent=%v", hasScanner, hasRecent)
	}
}
