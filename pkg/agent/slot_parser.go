package agent

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"regexp"
	"sort"
	"strings"
	"sync"

	"code-archdoc/pkg/verifier"
)

var reJSONFence = regexp.MustCompile("(?s)```(?:json)?\\s*(\\{.*?\\})\\s*```")

type rawSlotPayload struct {
	SlotID       string                          `json:"slot_id,omitempty"`
	Markdown     string                          `json:"markdown"`
	CitedAnchors []verifier.CitedAnchorCandidate `json:"cited_anchors,omitempty"`
}

// ParseSlotBatchOutput 采用流式 json.Decoder 逐键解析每批槽位输出（ADR-15 P0-3）：
// 1. 严格检测并拒绝重复 slot_id 键（返回 ErrDuplicateSlotID，严禁 map 静默覆盖）；
// 2. 忽略未知槽位与 locked 槽位（绝不覆盖锁定正文）；
// 3. 自动剥离与 slot.Title 重复的前导 #/## 标题。
func ParseSlotBatchOutput(rawText string, allowedSlots map[string]SlotPromptSpec) (map[string]SlotOutput, error) {
	jsonStr := extractJSONObject(rawText)
	if strings.TrimSpace(jsonStr) == "" {
		return nil, fmt.Errorf("未在助手输出中找到有效 JSON 对象")
	}

	dec := json.NewDecoder(strings.NewReader(jsonStr))
	tok, err := dec.Token()
	if err != nil {
		return nil, fmt.Errorf("解析 JSON 起始失败: %w", err)
	}
	if delim, ok := tok.(json.Delim); !ok || delim != '{' {
		return nil, fmt.Errorf("期望 JSON 顶层为对象 '{'，实际 %v", tok)
	}

	out := make(map[string]SlotOutput)
	seenTopKeys := make(map[string]bool)
	seenSlotIDs := make(map[string]bool)

	recordSlot := func(slotID string, payload rawSlotPayload) error {
		slotID = strings.TrimSpace(slotID)
		if slotID == "" {
			return nil
		}
		if seenSlotIDs[slotID] {
			return fmt.Errorf("%w: %q", ErrDuplicateSlotID, slotID)
		}
		seenSlotIDs[slotID] = true

		spec, ok := allowedSlots[slotID]
		if !ok || IsLockedSlotProtected(spec) {
			// 未知槽位与受保护的 locked 槽位一律禁止覆盖既有正文
			return nil
		}
		md := stripDuplicateLeadingHeading(payload.Markdown, spec.Title)
		out[slotID] = SlotOutput{
			SlotID:       slotID,
			Markdown:     md,
			CitedAnchors: payload.CitedAnchors,
		}
		return nil
	}

	for dec.More() {
		keyTok, kErr := dec.Token()
		if kErr != nil {
			return nil, fmt.Errorf("解析顶层键失败: %w", kErr)
		}
		key, ok := keyTok.(string)
		if !ok {
			return nil, fmt.Errorf("期望字符串键，实际 %T", keyTok)
		}
		if seenTopKeys[key] {
			if _, isSlot := allowedSlots[key]; isSlot {
				return nil, fmt.Errorf("%w: %q", ErrDuplicateSlotID, key)
			}
			return nil, fmt.Errorf("%w: 重复键 %q", ErrDuplicateSlotID, key)
		}
		seenTopKeys[key] = true

		if key == "slots" {
			var rawSlots json.RawMessage
			if err := dec.Decode(&rawSlots); err != nil {
				return nil, fmt.Errorf("解析 slots 字段失败: %w", err)
			}
			trimmed := bytes.TrimSpace(rawSlots)
			if len(trimmed) == 0 {
				continue
			}
			if trimmed[0] == '{' {
				if err := decodeSlotObjectStrict(trimmed, recordSlot); err != nil {
					return nil, err
				}
			} else if trimmed[0] == '[' {
				var arr []rawSlotPayload
				if err := json.Unmarshal(trimmed, &arr); err != nil {
					return nil, fmt.Errorf("解析 slots 数组失败: %w", err)
				}
				for _, item := range arr {
					if err := recordSlot(item.SlotID, item); err != nil {
						return nil, err
					}
				}
			} else {
				return nil, fmt.Errorf("slots 字段须为对象或数组")
			}
			continue
		}

		// 兼容顶层直接映射 { "<slot_id>": { "markdown": "...", ... } }
		var rawVal json.RawMessage
		if err := dec.Decode(&rawVal); err != nil {
			return nil, fmt.Errorf("解析字段 %q 失败: %w", key, err)
		}
		trimmed := bytes.TrimSpace(rawVal)
		if len(trimmed) > 0 && trimmed[0] == '{' {
			var item rawSlotPayload
			if err := json.Unmarshal(trimmed, &item); err == nil {
				if err := recordSlot(key, item); err != nil {
					return nil, err
				}
			}
		}
	}

	// 消费闭合 '}'
	if _, err := dec.Token(); err != nil && err != io.EOF {
		return nil, fmt.Errorf("JSON 结束符异常: %w", err)
	}
	return out, nil
}

func decodeSlotObjectStrict(raw []byte, record func(string, rawSlotPayload) error) error {
	dec := json.NewDecoder(bytes.NewReader(raw))
	tok, err := dec.Token()
	if err != nil {
		return err
	}
	if d, ok := tok.(json.Delim); !ok || d != '{' {
		return fmt.Errorf("期望 slots 为对象")
	}
	seenKeys := make(map[string]bool)
	for dec.More() {
		kTok, err := dec.Token()
		if err != nil {
			return err
		}
		slotID, ok := kTok.(string)
		if !ok {
			return fmt.Errorf("slots 键须为字符串")
		}
		if seenKeys[slotID] {
			return fmt.Errorf("%w: %q", ErrDuplicateSlotID, slotID)
		}
		seenKeys[slotID] = true

		var item rawSlotPayload
		if err := dec.Decode(&item); err != nil {
			return fmt.Errorf("解析槽位 %q 内容失败: %w", slotID, err)
		}
		if err := record(slotID, item); err != nil {
			return err
		}
	}
	_, _ = dec.Token()
	return nil
}

func extractJSONObject(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	if strings.HasPrefix(trimmed, "{") && strings.HasSuffix(trimmed, "}") {
		return trimmed
	}
	if m := reJSONFence.FindStringSubmatch(trimmed); len(m) == 2 {
		return strings.TrimSpace(m[1])
	}
	start := strings.IndexByte(trimmed, '{')
	end := strings.LastIndexByte(trimmed, '}')
	if start >= 0 && end > start {
		return strings.TrimSpace(trimmed[start : end+1])
	}
	return ""
}

func stripDuplicateLeadingHeading(md, title string) string {
	norm := strings.ReplaceAll(strings.TrimSpace(md), "\r\n", "\n")
	if norm == "" || strings.TrimSpace(title) == "" {
		return norm
	}
	lines := strings.Split(norm, "\n")
	first := strings.TrimSpace(lines[0])
	if strings.HasPrefix(first, "#") {
		headingText := strings.TrimSpace(strings.TrimLeft(first, "#"))
		if strings.EqualFold(headingText, strings.TrimSpace(title)) {
			return strings.TrimSpace(strings.Join(lines[1:], "\n"))
		}
	}
	return norm
}

// UsageAccumulator 实现 ADR-15 §5.1 去重防双计用量归集器：
// - 按 stepKey 去重已完成步骤（绝不重复累加）；
// - session.usage.updated 累计读数仅覆盖当前快照值，绝不与步骤读数相加；
// - 仅当无步骤明细时，使用 (最新累计 - 起始基线累计) 作为回退核对值。
type UsageAccumulator struct {
	mu           sync.Mutex
	runAttemptID string
	steps        map[string]StepUsage
	basePrompt   int
	baseCached   int
	baseComp     int
	hasCum       bool
	cumPrompt    int
	cumCached    int
	cumComp      int
}

func NewUsageAccumulator(runAttemptID string) *UsageAccumulator {
	return &UsageAccumulator{
		runAttemptID: runAttemptID,
		steps:        make(map[string]StepUsage),
	}
}

func (u *UsageAccumulator) SetBaselineCumulative(prompt, cached, completion int) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.basePrompt = maxZero(prompt)
	u.baseCached = maxZero(cached)
	u.baseComp = maxZero(completion)
}

func (u *UsageAccumulator) RecordStep(st StepUsage) {
	u.mu.Lock()
	defer u.mu.Unlock()
	key := strings.TrimSpace(st.StepKey)
	if key == "" {
		key = fmt.Sprintf("%s:step-%d", u.runAttemptID, len(u.steps)+1)
	}
	st.StepKey = key
	st.PromptTokens = maxZero(st.PromptTokens)
	st.CachedPromptTokens = minInt(maxZero(st.CachedPromptTokens), st.PromptTokens)
	st.CompletionTokens = maxZero(st.CompletionTokens)
	st.ToolCalls = maxZero(st.ToolCalls)
	// 同 stepKey 幂等覆盖而非累加，防 SSE 断线重连双计
	u.steps[key] = st
}

func (u *UsageAccumulator) RecordSessionCumulative(prompt, cached, completion int) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.hasCum = true
	u.cumPrompt = maxZero(prompt)
	u.cumCached = minInt(maxZero(cached), u.cumPrompt)
	u.cumComp = maxZero(completion)
}

func (u *UsageAccumulator) Summary() UsageSummary {
	u.mu.Lock()
	defer u.mu.Unlock()

	if len(u.steps) > 0 {
		keys := make([]string, 0, len(u.steps))
		for k := range u.steps {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		var out UsageSummary
		out.StepDetails = make([]StepUsage, 0, len(keys))
		for _, k := range keys {
			st := u.steps[k]
			out.PromptTokens += st.PromptTokens
			out.CachedPromptTokens += st.CachedPromptTokens
			out.CompletionTokens += st.CompletionTokens
			out.ToolCalls += st.ToolCalls
			out.Steps++
			out.StepDetails = append(out.StepDetails, st)
		}
		return out
	}

	if u.hasCum {
		p := maxZero(u.cumPrompt - u.basePrompt)
		c := minInt(maxZero(u.cumCached-u.baseCached), p)
		o := maxZero(u.cumComp - u.baseComp)
		return UsageSummary{
			PromptTokens:       p,
			CachedPromptTokens: c,
			CompletionTokens:   o,
		}
	}
	return UsageSummary{}
}

func maxZero(v int) int {
	if v < 0 {
		return 0
	}
	return v
}

func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}
