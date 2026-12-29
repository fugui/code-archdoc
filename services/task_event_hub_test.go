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
