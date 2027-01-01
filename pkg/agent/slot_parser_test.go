package agent_test

import (
	"errors"
	"testing"

	"code-archdoc/pkg/agent"
)

func TestParseSlotBatchOutputStrictDuplicateKeyRejection(t *testing.T) {
	allowed := map[string]agent.SlotPromptSpec{
		"s1": {SlotID: "s1", Title: "1. 系统边界", Ownership: "auto"},
		"s2": {SlotID: "s2", Title: "2. 核心约束", Ownership: "locked"},
	}

	// 1. 合法单槽位载荷（含重复 H2 标题自动剥离与 fenced JSON）
	validRaw := "```json\n{\"slots\": {\"s1\": {\"markdown\": \"## 1. 系统边界\\n真实正文内容。\", \"cited_anchors\": [{\"file_path\": \"main.go\", \"fq_symbol\": \"main\", \"line_start\": 1, \"line_end\": 10}]}}}\n```"
	parsed, err := agent.ParseSlotBatchOutput(validRaw, allowed)
	if err != nil {
		t.Fatalf("合法载荷解析失败: %v", err)
	}
	if len(parsed) != 1 || parsed["s1"].Markdown != "真实正文内容。" {
		t.Fatalf("解析结果或重复标题剥离异常: %+v", parsed)
	}

	// 2. 严格拒绝对象内重复 slot_id 键（严禁 map 静默覆盖）
	dupRaw := `{"slots": {"s1": {"markdown": "第一份"}, "s1": {"markdown": "第二份覆盖"}}}`
	if _, err := agent.ParseSlotBatchOutput(dupRaw, allowed); !errors.Is(err, agent.ErrDuplicateSlotID) {
		t.Fatalf("重复 slot_id 必须返回 ErrDuplicateSlotID，实际: %v", err)
	}

	// 3. 严格拒绝顶层重复 slot_id 键
	dupTopRaw := `{"s1": {"markdown": "A"}, "s1": {"markdown": "B"}}`
	if _, err := agent.ParseSlotBatchOutput(dupTopRaw, allowed); !errors.Is(err, agent.ErrDuplicateSlotID) {
		t.Fatalf("顶层重复 slot_id 必须返回 ErrDuplicateSlotID，实际: %v", err)
	}

	// 4. 忽略未知槽位与默认 locked 槽位（严禁覆盖锁定正文）
	lockedAndUnknown := `{"slots": {"s1": {"markdown": "正常正文"}, "s2": {"markdown": "企图篡改锁定槽位"}, "unknown_x": {"markdown": "未知槽位"}}}`
	parsedFiltered, err := agent.ParseSlotBatchOutput(lockedAndUnknown, allowed)
	if err != nil {
		t.Fatalf("过滤未知/锁定槽位不应报错: %v", err)
	}
	if len(parsedFiltered) != 1 || parsedFiltered["s1"].Markdown != "正常正文" {
		t.Fatalf("未知槽位与 locked 槽位必须被忽略，实际: %+v", parsedFiltered)
	}

	// 5. 显式开启 AllowInitialLockedSeed 且无既有正文时允许解析 locked 槽位初始草稿
	seedAllowed := map[string]agent.SlotPromptSpec{
		"s2": {SlotID: "s2", Title: "2. 核心约束", Ownership: "locked", AllowInitialLockedSeed: true, ExistingMarkdown: ""},
	}
	parsedSeed, err := agent.ParseSlotBatchOutput(`{"slots": {"s2": {"markdown": "初始约束草稿内容"}}}`, seedAllowed)
	if err != nil {
		t.Fatalf("首次种子生成 locked 槽位不应报错: %v", err)
	}
	if len(parsedSeed) != 1 || parsedSeed["s2"].Markdown != "初始约束草稿内容" {
		t.Fatalf("AllowInitialLockedSeed=true 且无既有正文时应允许解析 locked 槽位，实际: %+v", parsedSeed)
	}

	// 6. 即使开启 AllowInitialLockedSeed，只要存在非空既有正文仍严格拒绝覆盖
	seedWithPrior := map[string]agent.SlotPromptSpec{
		"s2": {SlotID: "s2", Title: "2. 核心约束", Ownership: "locked", AllowInitialLockedSeed: true, ExistingMarkdown: "人工已维护正文"},
	}
	parsedBlocked, err := agent.ParseSlotBatchOutput(`{"slots": {"s2": {"markdown": "企图覆盖人工正文"}}}`, seedWithPrior)
	if err != nil {
		t.Fatalf("拒绝覆盖既有 locked 正文不应报错: %v", err)
	}
	if len(parsedBlocked) != 0 {
		t.Fatalf("存在既有正文时即使 AllowInitialLockedSeed=true 也必须拒绝覆盖 locked 槽位，实际: %+v", parsedBlocked)
	}
}

func TestUsageAccumulatorDeduplicatesAndNeverDoubleCounts(t *testing.T) {
	acc := agent.NewUsageAccumulator("run-1")
	// 步骤 1 与步骤 2 正常上报 + 重复上报步骤 1（应按 stepKey 去重）
	acc.RecordStep(agent.StepUsage{StepKey: "step-1", PromptTokens: 80, CachedPromptTokens: 20, CompletionTokens: 30, ToolCalls: 2})
	acc.RecordStep(agent.StepUsage{StepKey: "step-1", PromptTokens: 80, CachedPromptTokens: 20, CompletionTokens: 30, ToolCalls: 2})
	acc.RecordStep(agent.StepUsage{StepKey: "step-2", PromptTokens: 80, CachedPromptTokens: 40, CompletionTokens: 50, ToolCalls: 0})
	// 同时收到会话累计读数（160），绝不能与步骤读数相加成 320！
	acc.RecordSessionCumulative(80, 20, 30)
	acc.RecordSessionCumulative(160, 60, 80)

	sum := acc.Summary()
	if sum.PromptTokens != 160 || sum.CachedPromptTokens != 60 || sum.CompletionTokens != 80 || sum.Steps != 2 || sum.ToolCalls != 2 {
		t.Fatalf("用量去重或防双计异常: %+v", sum)
	}

	// 缺步时退化为起止累计差值核对
	accFallback := agent.NewUsageAccumulator("run-2")
	accFallback.SetBaselineCumulative(100, 10, 20)
	accFallback.RecordSessionCumulative(260, 70, 90)
	sum2 := accFallback.Summary()
	if sum2.PromptTokens != 160 || sum2.CachedPromptTokens != 60 || sum2.CompletionTokens != 70 {
		t.Fatalf("缺步起止差值核对异常: %+v", sum2)
	}
}
