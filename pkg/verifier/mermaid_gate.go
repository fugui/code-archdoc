package verifier

import (
	"fmt"
	"regexp"
	"strings"

	"code-archdoc/pkg/doctype"
)

// MermaidIssue 表示 Gate 3 检出的 Mermaid 语法、类型白名单或复杂度告警。
type MermaidIssue struct {
	SlotID      string `json:"slot_id"`
	BlockIndex  int    `json:"block_index"`
	DiagramType string `json:"diagram_type"`
	IssueCode   string `json:"issue_code"` // mermaid_syntax_error | mermaid_disallowed_type | mermaid_complexity_warning
	Severity    string `json:"severity"`   // error | warning
	NodeCount   int    `json:"node_count"`
	EdgeCount   int    `json:"edge_count"`
	Message     string `json:"message"`
}

var (
	reMermaidFence  = regexp.MustCompile("(?s)```mermaid[ \t]*\r?\n(.*?)```")
	reFlowEdge      = regexp.MustCompile(`(-->|---|-\.->|==>|-->\|[^|]*\||--[^-\n]+-->|<-->)`)
	reFlowEdgeSplit = regexp.MustCompile(`\s*(?:-->\|[^|]*\||--[^-\n]+-->|-->|---|-\.->|==>|<-->)\s*`)
	reSeqEdge       = regexp.MustCompile(`^\s*([A-Za-z0-9_.-]+)\s*(?:->>|-->>|->|-->|-x|--x|-\)|--\))\s*([A-Za-z0-9_.-]+)\s*:`)
	reSeqPart       = regexp.MustCompile(`^\s*(?:participant|actor)\s+([A-Za-z0-9_.-]+)`)
	reNodeIDPrefix  = regexp.MustCompile(`^([A-Za-z0-9_.-]+)`)
)

// RunMermaidGate 执行 Gate 3：Mermaid 图类型白名单、基础语法与节点/边数复杂度门禁。
func RunMermaidGate(slotID, markdown string, policy doctype.VerifyPolicy) []MermaidIssue {
	allowed := make(map[string]bool, len(policy.AllowedMermaidTypes))
	for _, t := range policy.AllowedMermaidTypes {
		allowed[strings.TrimSpace(t)] = true
	}
	maxNodes := policy.MaxMermaidNodes
	if maxNodes <= 0 {
		maxNodes = 35
	}
	maxEdges := policy.MaxMermaidEdges
	if maxEdges <= 0 {
		maxEdges = 60
	}

	matches := reMermaidFence.FindAllStringSubmatch(markdown, -1)
	if len(matches) == 0 {
		return nil
	}

	var issues []MermaidIssue
	for idx, m := range matches {
		body := m[1]
		blockIssues := validateMermaidBlock(slotID, idx, body, allowed, maxNodes, maxEdges)
		issues = append(issues, blockIssues...)
	}
	return issues
}

func validateMermaidBlock(slotID string, blockIdx int, body string, allowed map[string]bool, maxNodes, maxEdges int) []MermaidIssue {
	lines := strings.Split(body, "\n")
	diagramType := ""
	firstLineIdx := -1
	for i, raw := range lines {
		line := strings.TrimSpace(raw)
		if line == "" || strings.HasPrefix(line, "%%") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) > 0 {
			diagramType = fields[0]
			firstLineIdx = i
			break
		}
	}

	if diagramType == "" {
		return []MermaidIssue{{
			SlotID:      slotID,
			BlockIndex:  blockIdx,
			DiagramType: "",
			IssueCode:   "mermaid_syntax_error",
			Severity:    "error",
			Message:     "Mermaid 代码块为空或缺少首行图类型声明",
		}}
	}

	if !allowed[diagramType] {
		return []MermaidIssue{{
			SlotID:      slotID,
			BlockIndex:  blockIdx,
			DiagramType: diagramType,
			IssueCode:   "mermaid_disallowed_type",
			Severity:    "error",
			Message:     fmt.Sprintf("不支持的 Mermaid 图类型 %q（不在白名单中）", diagramType),
		}}
	}

	// 语法校验：引号配对、括号配对（忽略引号内文字与箭头字符）、subgraph/块结构配对
	if synErr := checkMermaidSyntax(diagramType, lines[firstLineIdx+1:]); synErr != "" {
		return []MermaidIssue{{
			SlotID:      slotID,
			BlockIndex:  blockIdx,
			DiagramType: diagramType,
			IssueCode:   "mermaid_syntax_error",
			Severity:    "error",
			Message:     synErr,
		}}
	}

	nodes, edges := countMermaidGraphComplexity(diagramType, lines[firstLineIdx+1:])
	var issues []MermaidIssue
	if nodes > maxNodes || edges > maxEdges {
		issues = append(issues, MermaidIssue{
			SlotID:      slotID,
			BlockIndex:  blockIdx,
			DiagramType: diagramType,
			IssueCode:   "mermaid_complexity_warning",
			Severity:    "warning",
			NodeCount:   nodes,
			EdgeCount:   edges,
			Message:     fmt.Sprintf("Mermaid 图复杂度超限：节点 %d/%d，边 %d/%d，建议拆分为多张子图", nodes, maxNodes, edges, maxEdges),
		})
	}
	return issues
}

func checkMermaidSyntax(diagramType string, bodyLines []string) string {
	blockDepth := 0
	contentLines := 0
	// 跨行花括号块深度：classDiagram 的 `class X { ... }` 与 stateDiagram 的 `state X { ... }` 允许
	// 块体分多行书写（开括号留在行尾、闭括号独占一行），不能套用"单行括号必须闭合"的检查。
	braceBlockDepth := 0

	for lineNo, raw := range bodyLines {
		line := strings.TrimSpace(raw)
		if line == "" || strings.HasPrefix(line, "%%") {
			continue
		}
		contentLines++

		scanLine := line
		// 行首闭括号逐个抵消此前开启的跨行块
		for braceBlockDepth > 0 && strings.HasPrefix(scanLine, "}") {
			braceBlockDepth--
			scanLine = strings.TrimSpace(scanLine[1:])
		}
		// 检查双引号与括号配对
		if errMsg := checkLineDelimiters(diagramType, scanLine, lineNo+2); errMsg != "" {
			// 行尾未闭合的单个 '{' 视为跨行块开括号（classDiagram / stateDiagram）
			if (diagramType == "classDiagram" || diagramType == "stateDiagram" || diagramType == "stateDiagram-v2") &&
				isOpenBraceBlock(scanLine, errMsg) {
				braceBlockDepth++
			} else {
				return errMsg
			}
		}

		lower := strings.ToLower(line)
		switch {
		case strings.HasPrefix(lower, "subgraph ") || lower == "subgraph":
			blockDepth++
		case diagramType == "sequenceDiagram" && isSequenceBlockStart(lower):
			blockDepth++
		case lower == "end":
			blockDepth--
			if blockDepth < 0 {
				return fmt.Sprintf("第 %d 行出现多余的 'end' 关键字", lineNo+2)
			}
		}
	}

	if contentLines == 0 {
		return "Mermaid 图表缺少任何节点或边定义"
	}
	if blockDepth != 0 {
		return fmt.Sprintf("Mermaid 块结构未闭合（缺少 %d 个 'end'）", blockDepth)
	}
	if braceBlockDepth != 0 {
		return fmt.Sprintf("Mermaid 花括号块未闭合（缺少 %d 个 '}'）", braceBlockDepth)
	}
	return ""
}

// isSequenceBlockStart 判断序列图块关键字（含 break 分支块，其与 loop/alt 一样以 end 结束）。
// Mermaid 允许省略块标题（如单独一行的 `critical`、`par`、`alt`），故关键字后可无标签。
func isSequenceBlockStart(lower string) bool {
	for _, kw := range []string{"alt", "opt", "loop", "par", "rect", "critical", "break"} {
		if lower == kw || strings.HasPrefix(lower, kw+" ") {
			return true
		}
	}
	return false
}

// isOpenBraceBlock 判断该行是否是多行花括号块的开头：去掉引号内容后以 '{' 结尾，且未闭合错误仅由该 '{' 引起。
func isOpenBraceBlock(line, errMsg string) bool {
	if !strings.Contains(errMsg, "未闭合的括号 '{'") {
		return false
	}
	var b strings.Builder
	inDoubleQuote := false
	for _, ch := range line {
		if ch == '"' {
			inDoubleQuote = !inDoubleQuote
			continue
		}
		if inDoubleQuote {
			continue
		}
		b.WriteRune(ch)
	}
	return strings.HasSuffix(strings.TrimSpace(b.String()), "{")
}

// needsBalancedDelimiters 判断图类型是否需要做单行括号/引号配对检查：
//   - sequenceDiagram：消息文本中的 {lotId}、input[...] 等是业务字面量，不是语法括号；只校验双引号配对与块结构
//   - erDiagram：||--o{、}|..|{ 是基数记法，不是括号配对
//   - gantt / xychart-beta：任务/坐标标签为纯文本行，不做括号配对
func needsBalancedDelimiters(diagramType string) bool {
	switch diagramType {
	case "sequenceDiagram", "erDiagram", "gantt", "xychart-beta":
		return false
	default:
		return true
	}
}

func checkLineDelimiters(diagramType, line string, lineNo int) string {
	inDoubleQuote := false
	var stack []rune

	for i, ch := range line {
		if ch == '"' {
			inDoubleQuote = !inDoubleQuote
			continue
		}
		if inDoubleQuote {
			continue
		}
		if !needsBalancedDelimiters(diagramType) {
			continue
		}
		// 忽略序列图异步箭头 -) / --)
		if ch == ')' && i > 0 && line[i-1] == '-' {
			continue
		}
		switch ch {
		case '(', '[', '{':
			stack = append(stack, ch)
		case ')', ']', '}':
			if len(stack) == 0 {
				return fmt.Sprintf("第 %d 行存在未匹配的闭合括号 %q", lineNo, ch)
			}
			top := stack[len(stack)-1]
			if !matchingPair(top, ch) {
				return fmt.Sprintf("第 %d 行括号不匹配：%q 与 %q", lineNo, top, ch)
			}
			stack = stack[:len(stack)-1]
		}
	}

	if inDoubleQuote {
		return fmt.Sprintf("第 %d 行存在未闭合的双引号", lineNo)
	}
	if len(stack) > 0 {
		return fmt.Sprintf("第 %d 行存在未闭合的括号 %q", lineNo, stack[len(stack)-1])
	}
	return ""
}

func matchingPair(open, close rune) bool {
	return (open == '(' && close == ')') ||
		(open == '[' && close == ']') ||
		(open == '{' && close == '}')
}

func countMermaidGraphComplexity(diagramType string, bodyLines []string) (int, int) {
	nodes := make(map[string]bool)
	edges := 0

	for _, raw := range bodyLines {
		line := strings.TrimSpace(raw)
		if line == "" || strings.HasPrefix(line, "%%") {
			continue
		}
		lower := strings.ToLower(line)
		if strings.HasPrefix(lower, "subgraph") || lower == "end" || strings.HasPrefix(lower, "classdef ") ||
			strings.HasPrefix(lower, "style ") || strings.HasPrefix(lower, "direction ") || strings.HasPrefix(lower, "note ") {
			continue
		}

		if diagramType == "sequenceDiagram" {
			if pm := reSeqPart.FindStringSubmatch(line); len(pm) == 2 {
				nodes[pm[1]] = true
				continue
			}
			if sm := reSeqEdge.FindStringSubmatch(line); len(sm) == 3 {
				nodes[sm[1]] = true
				nodes[sm[2]] = true
				edges++
			}
			continue
		}

		// flowchart / graph / stateDiagram / classDiagram / erDiagram
		edgeHits := reFlowEdge.FindAllString(line, -1)
		if len(edgeHits) > 0 {
			edges += len(edgeHits)
			parts := reFlowEdgeSplit.Split(line, -1)
			for _, p := range parts {
				if id := extractNodeID(p); id != "" {
					nodes[id] = true
				}
			}
		} else {
			if id := extractNodeID(line); id != "" {
				nodes[id] = true
			}
		}
	}
	return len(nodes), edges
}

func extractNodeID(expr string) string {
	trimmed := strings.TrimSpace(expr)
	if trimmed == "" || strings.HasPrefix(trimmed, "[*]") {
		return ""
	}
	m := reNodeIDPrefix.FindStringSubmatch(trimmed)
	if len(m) < 2 {
		return ""
	}
	id := m[1]
	lower := strings.ToLower(id)
	if lower == "class" || lower == "state" || lower == "linkstyle" {
		return ""
	}
	return id
}
