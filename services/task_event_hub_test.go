package services

import (
	"strings"
	"testing"

	"code-archdoc/pkg/agent"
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

func TestTaskEventHubBlocksRepeatedSecretAndCleansScannerOnTerminal(t *testing.T) {
	hub := NewTaskEventHub()
	_, ch, unsub := hub.Subscribe(88)
	defer unsub()

	const secret = "ghp_1234567890abcdef1234567890abcdef123456"

	// 连续两次发送同一明文凭据，两次都必须被 Gate 4 阻断，严禁第二次放行泄漏
	hub.Publish(TaskEventVO{TaskID: 88, Type: "delta", Summary: "first=" + secret})
	hub.Publish(TaskEventVO{TaskID: 88, Type: "delta", Summary: "second=" + secret})
	ev1 := <-ch
	ev2 := <-ch
	if strings.Contains(ev1.Summary, secret) || !strings.Contains(ev1.Summary, "Gate 4") {
		t.Fatalf("首次明文凭据必须被 Gate 4 阻断: %q", ev1.Summary)
	}
	if strings.Contains(ev2.Summary, secret) || !strings.Contains(ev2.Summary, "Gate 4") {
		t.Fatalf("重复出现的同一明文凭据必须再次被 Gate 4 阻断，实际泄漏: %q", ev2.Summary)
	}

	// 紧随其后的良性分片不应误报
	hub.Publish(TaskEventVO{TaskID: 88, Type: "delta", Summary: " benign tail"})
	evBenign := <-ch
	if strings.Contains(evBenign.Summary, "Gate 4") {
		t.Fatalf("良性分片不应误报 Gate 4: %q", evBenign.Summary)
	}

	// 同一凭据再次被拆分成两片发送时仍必须阻断
	hub.Publish(TaskEventVO{TaskID: 88, Type: "delta", Summary: " third=ghp_1234567890"})
	hub.Publish(TaskEventVO{TaskID: 88, Type: "delta", Summary: "abcdef1234567890abcdef123456 end"})
	_ = <-ch
	evSplit2 := <-ch
	if strings.Contains(evSplit2.Summary, secret) || !strings.Contains(evSplit2.Summary, "Gate 4") {
		t.Fatalf("重复拆分出现的明文凭据必须被 Gate 4 阻断，实际: %q", evSplit2.Summary)
	}

	// 终态事件应释放 scanners 缓冲但保留 recent 供晚到 SSE 客户端回放
	hub.Publish(TaskEventVO{TaskID: 88, Type: "succeeded", Summary: "done"})
	_ = <-ch
	hub.mu.RLock()
	_, hasScanner := hub.scanners[88]
	recentCount := len(hub.recent[88])
	hub.mu.RUnlock()
	if hasScanner {
		t.Fatal("终态事件后应自动清理任务 scanners 缓冲")
	}
	if recentCount == 0 {
		t.Fatal("终态事件后应保留 recent 历史供晚到 SSE 客户端回放")
	}
}

func TestTaskEventHub_PublishFromAgentEventIsolatesTurnLifecycleAndFiltersNoise(t *testing.T) {
	hub := NewTaskEventHub()
	_, ch, unsub := hub.Subscribe(99)
	defer unsub()

	// 先向 scanners 写入一段敏感前缀，确认单轮 succeeded 不会误清任务级扫描器
	hub.Publish(TaskEventVO{TaskID: 99, Type: "step", Summary: "prefix ghp_1234567890"})
	first := <-ch
	if first.Seq != 1 {
		t.Fatalf("期望首条事件 Seq=1，实际 %d", first.Seq)
	}

	// 高频 delta 与 usage 碎片事件应被过滤，不冲刷缓冲也不推送给任务监控 SSE
	hub.PublishFromAgentEvent(99, 0, 3, agent.AgentEvent{Type: "delta", DeltaText: "chunk-1"})
	hub.PublishFromAgentEvent(99, 0, 3, agent.AgentEvent{Type: "usage"})
	select {
	case ev := <-ch:
		t.Fatalf("delta/usage 噪音事件不应推送给任务监控订阅者: %+v", ev)
	default:
	}

	// 单轮 step / tool / succeeded 事件应保留有效摘要、递增 Seq，且单轮 succeeded 降级为 step 不关闭流
	hub.PublishFromAgentEvent(99, 0, 3, agent.AgentEvent{Type: "step", SlotID: "s1", Usage: &agent.StepUsage{ToolCalls: 2}})
	hub.PublishFromAgentEvent(99, 0, 3, agent.AgentEvent{Type: "tool", SlotID: "s1", ToolName: "read"})
	hub.PublishFromAgentEvent(99, 0, 3, agent.AgentEvent{Type: "succeeded", SlotID: "s1"})
	hub.PublishFromAgentEvent(99, 1, 3, agent.AgentEvent{Type: "slot_done", SlotID: "s1", Summary: "章节 s1 完成"})
	// 模拟第 2 轮事件仍正常推送
	hub.PublishFromAgentEvent(99, 1, 3, agent.AgentEvent{Type: "tool", SlotID: "s2", ToolName: "grep"})

	var received []TaskEventVO
	for i := 0; i < 5; i++ {
		received = append(received, <-ch)
	}
	if received[0].Type != "step" || !strings.Contains(received[0].Summary, "2") || received[0].Seq != 2 {
		t.Fatalf("step 事件摘要或序号异常: %+v", received[0])
	}
	if received[1].Type != "tool" || received[1].Summary != "调用只读工具: read" || received[1].Seq != 3 {
		t.Fatalf("tool 事件摘要或序号异常: %+v", received[1])
	}
	if received[2].Type != "step" || !strings.Contains(received[2].Summary, "单轮生成完成") || received[2].Seq != 4 {
		t.Fatalf("单轮 succeeded 必须降级为 step 防止中断 SSE: %+v", received[2])
	}
	if received[3].Type != "slot_done" || received[3].Seq != 5 {
		t.Fatalf("slot_done 事件异常: %+v", received[3])
	}
	if received[4].Type != "tool" || received[4].SlotID != "s2" || received[4].Seq != 6 {
		t.Fatalf("第 2 轮 tool 事件必须继续送达: %+v", received[4])
	}

	// 单轮 succeeded 后任务级 scanners 必须仍存在
	hub.mu.RLock()
	_, stillHasScanner := hub.scanners[99]
	hub.mu.RUnlock()
	if !stillHasScanner {
		t.Fatal("单轮 succeeded 不应清理任务级 scanners")
	}

	// 只有编排器显式发布的任务级 succeeded 才应清理 scanners
	hub.Publish(TaskEventVO{TaskID: 99, Type: "succeeded", Summary: "全部完成"})
	term := <-ch
	if term.Type != "succeeded" || term.Seq != 7 {
		t.Fatalf("任务级终态事件异常: %+v", term)
	}
	hub.mu.RLock()
	_, hasScannerAfterTerm := hub.scanners[99]
	hub.mu.RUnlock()
	if hasScannerAfterTerm {
		t.Fatal("任务级终态事件后应清理 scanners")
	}
}
