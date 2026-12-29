package verifier

import (
	"sync"
	"unicode/utf8"

	"code-archdoc/pkg/security"
)

// SecretFinding 表示 Gate 4 独立凭据扫描命中的阻断性安全告警（MatchedMask 严禁含明文）。
type SecretFinding struct {
	SlotID      string `json:"slot_id"`
	RuleID      string `json:"rule_id"`
	MatchedMask string `json:"matched_mask"`
	LineOffset  int    `json:"line_offset"`
	Severity    string `json:"severity"` // 固定 "blocker"
}

// RunSecretGate 执行 Gate 4：独立于 LLM 的凭据/私钥/高熵 Token 全量扫描门禁（命中即 blocker，强制不可关闭）。
func RunSecretGate(redactor *security.SecretRedactor, slotID, markdown string) []SecretFinding {
	if redactor == nil {
		redactor = security.NewSecretRedactor()
	}
	rawFindings := redactor.ScanText(markdown)
	if len(rawFindings) == 0 {
		return nil
	}
	out := make([]SecretFinding, 0, len(rawFindings))
	for _, f := range rawFindings {
		out = append(out, SecretFinding{
			SlotID:      slotID,
			RuleID:      f.RuleID,
			MatchedMask: f.MatchedMask,
			LineOffset:  f.LineOffset,
			Severity:    "blocker",
		})
	}
	return out
}

// ScanChannelText 为全通道（文档生成、人工直编、Chat 问答、未采纳提案、参考文档保存、发布落盘）提供统一的不可关闭 Gate 4 检查入口。
func ScanChannelText(redactor *security.SecretRedactor, channel, text string) []SecretFinding {
	return RunSecretGate(redactor, channel, text)
}

const defaultStreamOverlapBytes = 256

// StreamSecretScanner 为 SSE 实时流式输出提供跨片段滑动窗口 Gate 4 凭据阻断扫描（ADR-15 D-4）。
type StreamSecretScanner struct {
	mu           sync.Mutex
	redactor     *security.SecretRedactor
	overlapBytes int
	tail         string
	blocked      bool
	findings     []SecretFinding
	seenMask     map[string]bool
}

// NewStreamSecretScanner 创建跨 SSE 分片的实时凭据扫描器。
func NewStreamSecretScanner(redactor *security.SecretRedactor) *StreamSecretScanner {
	if redactor == nil {
		redactor = security.NewSecretRedactor()
	}
	return &StreamSecretScanner{
		redactor:     redactor,
		overlapBytes: defaultStreamOverlapBytes,
		seenMask:     make(map[string]bool),
	}
}

func sliceTailBytesUTF8Safe(s string, maxBytes int) string {
	if len(s) <= maxBytes {
		return s
	}
	idx := len(s) - maxBytes
	for idx < len(s) && !utf8.RuneStart(s[idx]) {
		idx++
	}
	return s[idx:]
}

func countSecretKeys(findings []SecretFinding) map[string]int {
	if len(findings) == 0 {
		return nil
	}
	counts := make(map[string]int, len(findings))
	for _, f := range findings {
		counts[f.RuleID+"::"+f.MatchedMask]++
	}
	return counts
}

// Feed 送入一段实时流文本，结合上一分片尾部滑动窗口执行 Gate 4 扫描，返回本分片新增的阻断项。
// 通过对比 prevTail 与 window 内同指纹出现次数，既避免紧随良性分片被尾部残留重复误报，
// 也确保同一凭据在后续分片中再次出现（含再次跨分片拆分）时仍会被可靠阻断。
func (s *StreamSecretScanner) Feed(chunk string) []SecretFinding {
	if chunk == "" {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	prevTail := s.tail
	window := prevTail + chunk
	found := RunSecretGate(s.redactor, "sse_stream", window)
	var newly []SecretFinding
	if len(found) > 0 {
		tailCounts := countSecretKeys(RunSecretGate(s.redactor, "sse_stream", prevTail))
		seenInWindow := make(map[string]int, len(found))
		for _, f := range found {
			key := f.RuleID + "::" + f.MatchedMask
			seenInWindow[key]++
			if seenInWindow[key] > tailCounts[key] {
				newly = append(newly, f)
				if !s.seenMask[key] {
					s.seenMask[key] = true
					s.blocked = true
					s.findings = append(s.findings, f)
				}
			}
		}
	}

	s.tail = sliceTailBytesUTF8Safe(window, s.overlapBytes)
	return newly
}

// Flush 在流结束时复扫剩余尾部缓冲，确保末尾无漏检。
func (s *StreamSecretScanner) Flush() []SecretFinding {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.tail == "" {
		return nil
	}
	found := RunSecretGate(s.redactor, "sse_stream", s.tail)
	var newly []SecretFinding
	for _, f := range found {
		key := f.RuleID + "::" + f.MatchedMask
		if !s.seenMask[key] {
			s.seenMask[key] = true
			s.blocked = true
			s.findings = append(s.findings, f)
			newly = append(newly, f)
		}
	}
	s.tail = ""
	return newly
}

// HasBlocked 返回整个流是否已触发 Gate 4 凭据阻断。
func (s *StreamSecretScanner) HasBlocked() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.blocked
}

// Findings 返回累计命中的所有脱敏凭据告警。
func (s *StreamSecretScanner) Findings() []SecretFinding {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]SecretFinding(nil), s.findings...)
}
