package doctype

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

// BlueprintBlockKind 区分静态 Markdown 块与槽位块。
type BlueprintBlockKind string

const (
	BlockKindStatic BlueprintBlockKind = "static"
	BlockKindSlot   BlueprintBlockKind = "slot"
)

// BlueprintBlock 表示融合蓝图中的单个有序块（静态骨架或章节槽位）。
type BlueprintBlock struct {
	Kind         BlueprintBlockKind
	Content      string   // Kind == BlockKindStatic 时有效
	EmitHeading  bool     // Kind == BlockKindSlot 时：是否与紧邻 ##~#### 标题绑定
	HeadingLevel int      // 2 | 3 | 4
	Slot         SlotSpec // Kind == BlockKindSlot 时有效
}

// Blueprint 是 template.md 与 meta.slots[] 统一收敛的双模中间表示（IR）。
type Blueprint struct {
	Blocks []BlueprintBlock
}

// BlueprintDiagnostic 描述蓝图 DSL 解析中的行号级错误或告警。
type BlueprintDiagnostic struct {
	Line     int    `json:"line"`
	Severity string `json:"severity"` // "error" | "warning"
	Message  string `json:"message"`
}

var (
	slotMarkerLineRe  = regexp.MustCompile(`^\s*<!--\s*slot:([a-z][a-z0-9_]{1,48})\s*-->\s*$`)
	headingBindLineRe = regexp.MustCompile(`^(#{2,4})\s+(.+?)\s*$`)
	slotFenceOpenRe   = regexp.MustCompile("^```slot\\s+([^\\s]+)\\s*$")
	genericFenceRe    = regexp.MustCompile("^(`{3,}|~{3,})")
)

// DecompileBlueprint 将 (template.md, slots[]) 无损反编译为 Blueprint IR。
func DecompileBlueprint(templateMD string, slots []SlotSpec) Blueprint {
	normalized := strings.ReplaceAll(templateMD, "\r\n", "\n")
	lines := strings.Split(normalized, "\n")
	// 去除末尾因 trailing newline 产生的多余空切片，编译时再统一补尾换行
	if len(lines) > 0 && lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}

	slotByID := make(map[string]SlotSpec, len(slots))
	for _, sl := range slots {
		slotByID[sl.SlotID] = cloneSlotSpec(sl)
	}

	var blocks []BlueprintBlock
	var staticLines []string
	emitted := make(map[string]bool, len(slots))

	flushStatic := func() {
		// 保留静态块内容（去除首尾多余空白行，但保留有效静态正文）
		for len(staticLines) > 0 && strings.TrimSpace(staticLines[0]) == "" {
			staticLines = staticLines[1:]
		}
		for len(staticLines) > 0 && strings.TrimSpace(staticLines[len(staticLines)-1]) == "" {
			staticLines = staticLines[:len(staticLines)-1]
		}
		if len(staticLines) > 0 {
			blocks = append(blocks, BlueprintBlock{
				Kind:    BlockKindStatic,
				Content: strings.Join(staticLines, "\n"),
			})
		}
		staticLines = nil
	}

	inFence := false
	fenceChar := byte(0)
	fenceLen := 0

	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if !inFence {
			if m := genericFenceRe.FindStringSubmatch(trimmed); m != nil {
				inFence = true
				fenceChar = m[1][0]
				fenceLen = len(m[1])
				staticLines = append(staticLines, line)
				continue
			}
		} else {
			if isClosingFence(trimmed, fenceChar, fenceLen) {
				inFence = false
			}
			staticLines = append(staticLines, line)
			continue
		}

		if m := slotMarkerLineRe.FindStringSubmatch(line); m != nil {
			slotID := m[1]
			sl, ok := slotByID[slotID]
			if ok && !emitted[slotID] {
				emitHeading := false
				headingLevel := 2

				// 向上跳过空行检查紧邻非空行是否为 ##~#### 绑定标题
				idx := len(staticLines) - 1
				for idx >= 0 && strings.TrimSpace(staticLines[idx]) == "" {
					idx--
				}
				if idx >= 0 {
					if hm := headingBindLineRe.FindStringSubmatch(staticLines[idx]); hm != nil {
						emitHeading = true
						headingLevel = len(hm[1])
						sl.Title = strings.TrimSpace(hm[2])
						staticLines = staticLines[:idx]
					}
				}
				flushStatic()
				emitted[slotID] = true
				blocks = append(blocks, BlueprintBlock{
					Kind:         BlockKindSlot,
					EmitHeading:  emitHeading,
					HeadingLevel: headingLevel,
					Slot:         sl,
				})
				continue
			}
		}
		staticLines = append(staticLines, line)
	}
	flushStatic()

	// 兜底：保留声明在 slots 中但模板里未出现的槽位
	for _, sl := range slots {
		if !emitted[sl.SlotID] {
			blocks = append(blocks, BlueprintBlock{
				Kind:         BlockKindSlot,
				EmitHeading:  true,
				HeadingLevel: 2,
				Slot:         cloneSlotSpec(sl),
			})
		}
	}

	return Blueprint{Blocks: blocks}
}

// CompileBlueprint 将 Blueprint IR 编译为同步一致的 (template.md, slots[])。
func CompileBlueprint(bp Blueprint) (string, []SlotSpec) {
	var parts []string
	slots := make([]SlotSpec, 0)

	for _, blk := range bp.Blocks {
		switch blk.Kind {
		case BlockKindStatic:
			content := strings.Trim(blk.Content, "\n")
			if strings.TrimSpace(content) != "" {
				parts = append(parts, content)
			}
		case BlockKindSlot:
			sl := cloneSlotSpec(blk.Slot)
			slots = append(slots, sl)
			marker := fmt.Sprintf("<!-- slot:%s -->", sl.SlotID)
			if blk.EmitHeading {
				lvl := blk.HeadingLevel
				if lvl < 2 || lvl > 4 {
					lvl = 2
				}
				heading := strings.Repeat("#", lvl) + " " + strings.TrimSpace(sl.Title)
				parts = append(parts, heading+"\n\n"+marker)
			} else {
				parts = append(parts, marker)
			}
		}
	}

	if len(parts) == 0 {
		return "", slots
	}
	return strings.Join(parts, "\n\n") + "\n", slots
}

// SerializeBlueprintDSL 将 Blueprint IR 序列化为 ADR-15 蓝图 v2 参数化源码 DSL。
func SerializeBlueprintDSL(bp Blueprint) string {
	var parts []string
	for _, blk := range bp.Blocks {
		switch blk.Kind {
		case BlockKindStatic:
			content := strings.Trim(blk.Content, "\n")
			if strings.TrimSpace(content) != "" {
				parts = append(parts, content)
			}
		case BlockKindSlot:
			var sb strings.Builder
			if blk.EmitHeading {
				lvl := blk.HeadingLevel
				if lvl < 2 || lvl > 4 {
					lvl = 2
				}
				sb.WriteString(strings.Repeat("#", lvl))
				sb.WriteString(" ")
				sb.WriteString(strings.TrimSpace(blk.Slot.Title))
				sb.WriteString("\n\n")
			}
			sb.WriteString("```slot ")
			sb.WriteString(blk.Slot.SlotID)
			sb.WriteString("\n")
			if !blk.EmitHeading && strings.TrimSpace(blk.Slot.Title) != "" {
				sb.WriteString("title: ")
				sb.WriteString(encodeDSLString(blk.Slot.Title))
				sb.WriteString("\n")
			}
			sb.WriteString("ownership: ")
			sb.WriteString(blk.Slot.Ownership)
			sb.WriteString("\n")
			sb.WriteString("required: ")
			sb.WriteString(strconv.FormatBool(blk.Slot.Required))
			sb.WriteString("\n")
			if blk.Slot.MinChars > 0 {
				sb.WriteString("min_chars: ")
				sb.WriteString(strconv.Itoa(blk.Slot.MinChars))
				sb.WriteString("\n")
			}
			if len(blk.Slot.FocusGlobs) > 0 {
				rawGlobs, _ := json.Marshal(blk.Slot.FocusGlobs)
				sb.WriteString("focus_globs: ")
				sb.Write(rawGlobs)
				sb.WriteString("\n")
			}
			instr := blk.Slot.EffectiveInstruction()
			if instr != "" {
				if strings.Contains(instr, "\n") {
					sb.WriteString("instruction: |\n")
					for _, il := range strings.Split(instr, "\n") {
						sb.WriteString("  ")
						sb.WriteString(il)
						sb.WriteString("\n")
					}
				} else {
					sb.WriteString("instruction: ")
					sb.WriteString(encodeDSLString(instr))
					sb.WriteString("\n")
				}
			}
			if len(blk.Slot.AcceptanceCriteria) > 0 {
				sb.WriteString("acceptance_criteria:\n")
				for _, ac := range blk.Slot.AcceptanceCriteria {
					sb.WriteString("  - ")
					sb.WriteString(encodeDSLString(ac))
					sb.WriteString("\n")
				}
			}
			sb.WriteString("```")
			parts = append(parts, sb.String())
		}
	}
	if len(parts) == 0 {
		return ""
	}
	return strings.Join(parts, "\n\n") + "\n"
}

// ParseBlueprintDSL 解析 ADR-15 蓝图 v2 参数化源码 DSL，并输出精确行号诊断。
func ParseBlueprintDSL(source string) (Blueprint, []BlueprintDiagnostic) {
	normalized := strings.ReplaceAll(source, "\r\n", "\n")
	lines := strings.Split(normalized, "\n")
	if len(lines) > 0 && lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}

	var blocks []BlueprintBlock
	var diags []BlueprintDiagnostic
	var staticLines []string
	seenSlots := make(map[string]int)

	flushStatic := func() {
		for len(staticLines) > 0 && strings.TrimSpace(staticLines[0]) == "" {
			staticLines = staticLines[1:]
		}
		for len(staticLines) > 0 && strings.TrimSpace(staticLines[len(staticLines)-1]) == "" {
			staticLines = staticLines[:len(staticLines)-1]
		}
		if len(staticLines) > 0 {
			blocks = append(blocks, BlueprintBlock{
				Kind:    BlockKindStatic,
				Content: strings.Join(staticLines, "\n"),
			})
		}
		staticLines = nil
	}

	inGenericFence := false
	fenceChar := byte(0)
	fenceLen := 0

	i := 0
	for i < len(lines) {
		line := lines[i]
		trimmed := strings.TrimSpace(line)

		if inGenericFence {
			staticLines = append(staticLines, line)
			if isClosingFence(trimmed, fenceChar, fenceLen) {
				inGenericFence = false
			}
			i++
			continue
		}

		if sm := slotFenceOpenRe.FindStringSubmatch(trimmed); sm != nil {
			openLineNo := i + 1
			slotID := strings.TrimSpace(sm[1])
			if !SlotIDPattern.MatchString(slotID) {
				diags = append(diags, BlueprintDiagnostic{
					Line:     openLineNo,
					Severity: "error",
					Message:  fmt.Sprintf("非法 slot_id %q（须匹配 ^[a-z][a-z0-9_]{1,48}$）", slotID),
				})
			}
			if prevLine, dup := seenSlots[slotID]; dup {
				diags = append(diags, BlueprintDiagnostic{
					Line:     openLineNo,
					Severity: "error",
					Message:  fmt.Sprintf("重复的 slot_id %q（此前已在第 %d 行声明）", slotID, prevLine),
				})
			} else {
				seenSlots[slotID] = openLineNo
			}

			// 寻找闭合 ```
			bodyStart := i + 1
			closeIdx := -1
			for j := bodyStart; j < len(lines); j++ {
				if strings.TrimSpace(lines[j]) == "```" {
					closeIdx = j
					break
				}
			}
			if closeIdx == -1 {
				diags = append(diags, BlueprintDiagnostic{
					Line:     openLineNo,
					Severity: "error",
					Message:  fmt.Sprintf("槽位围栏 ```slot %s 未闭合", slotID),
				})
				break
			}

			// 吸附紧邻上方 ##~#### 标题行
			emitHeading := false
			headingLevel := 2
			headingTitle := ""
			idx := len(staticLines) - 1
			for idx >= 0 && strings.TrimSpace(staticLines[idx]) == "" {
				idx--
			}
			if idx >= 0 {
				if hm := headingBindLineRe.FindStringSubmatch(staticLines[idx]); hm != nil {
					emitHeading = true
					headingLevel = len(hm[1])
					headingTitle = strings.TrimSpace(hm[2])
					staticLines = staticLines[:idx]
				}
			}
			flushStatic()

			sl, slotDiags := parseSlotDSLBody(slotID, headingTitle, lines[bodyStart:closeIdx], bodyStart+1)
			diags = append(diags, slotDiags...)
			blocks = append(blocks, BlueprintBlock{
				Kind:         BlockKindSlot,
				EmitHeading:  emitHeading,
				HeadingLevel: headingLevel,
				Slot:         sl,
			})
			i = closeIdx + 1
			continue
		}

		if gm := genericFenceRe.FindStringSubmatch(trimmed); gm != nil {
			inGenericFence = true
			fenceChar = gm[1][0]
			fenceLen = len(gm[1])
			staticLines = append(staticLines, line)
			i++
			continue
		}

		staticLines = append(staticLines, line)
		i++
	}
	flushStatic()

	return Blueprint{Blocks: blocks}, diags
}

var deprecatedSlotDSLKeys = map[string]bool{
	"ir_facets":           true,
	"facets":              true,
	"token_budget":        true,
	"budget":              true,
	"enable_source_tools": true,
	"source_tools":        true,
	"max_tool_rounds":     true,
	"tool_rounds":         true,
}

func parseSlotDSLBody(slotID, headingTitle string, bodyLines []string, startLineNo int) (SlotSpec, []BlueprintDiagnostic) {
	sl := SlotSpec{
		SlotID:    slotID,
		Title:     headingTitle,
		Ownership: "auto",
		Required:  true,
		MinChars:  40,
	}
	var diags []BlueprintDiagnostic

	i := 0
	for i < len(bodyLines) {
		raw := bodyLines[i]
		lineNo := startLineNo + i
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			i++
			continue
		}
		colonIdx := strings.IndexByte(raw, ':')
		if colonIdx <= 0 {
			diags = append(diags, BlueprintDiagnostic{
				Line:     lineNo,
				Severity: "error",
				Message:  fmt.Sprintf("无法解析槽位属性行: %q", trimmed),
			})
			i++
			continue
		}
		key := strings.TrimSpace(raw[:colonIdx])
		val := strings.TrimSpace(raw[colonIdx+1:])

		if deprecatedSlotDSLKeys[key] {
			diags = append(diags, BlueprintDiagnostic{
				Line:     lineNo,
				Severity: "error",
				Message:  fmt.Sprintf("v2 蓝图已废弃字段 %q（请移除）", key),
			})
			i++
			continue
		}

		switch key {
		case "title":
			sl.Title = decodeDSLString(val)
			i++
		case "ownership":
			own := decodeDSLString(val)
			if own != "auto" && own != "hybrid" && own != "locked" {
				diags = append(diags, BlueprintDiagnostic{
					Line:     lineNo,
					Severity: "error",
					Message:  fmt.Sprintf("非法 ownership %q（仅支持 auto | hybrid | locked）", own),
				})
			} else {
				sl.Ownership = own
			}
			i++
		case "required":
			b, err := strconv.ParseBool(strings.ToLower(val))
			if err != nil {
				diags = append(diags, BlueprintDiagnostic{
					Line:     lineNo,
					Severity: "error",
					Message:  fmt.Sprintf("required 须为布尔值，实际 %q", val),
				})
			} else {
				sl.Required = b
			}
			i++
		case "min_chars":
			n, err := strconv.Atoi(val)
			if err != nil || n < 0 {
				diags = append(diags, BlueprintDiagnostic{
					Line:     lineNo,
					Severity: "error",
					Message:  fmt.Sprintf("min_chars 须为非负整数，实际 %q", val),
				})
			} else {
				sl.MinChars = n
			}
			i++
		case "focus_globs":
			globs, consumed, err := parseDSLStringList(val, bodyLines, i)
			if err != nil {
				diags = append(diags, BlueprintDiagnostic{
					Line:     lineNo,
					Severity: "error",
					Message:  fmt.Sprintf("focus_globs 格式错误: %v", err),
				})
				i += consumed
				continue
			}
			for _, g := range globs {
				if vErr := ValidateFocusGlob(g); vErr != nil {
					diags = append(diags, BlueprintDiagnostic{
						Line:     lineNo,
						Severity: "error",
						Message:  vErr.Error(),
					})
				}
			}
			sl.FocusGlobs = globs
			i += consumed
		case "instruction":
			if val == "|" {
				var block []string
				j := i + 1
				for j < len(bodyLines) {
					l := bodyLines[j]
					if strings.HasPrefix(l, "  ") {
						block = append(block, l[2:])
						j++
						continue
					}
					if strings.TrimSpace(l) == "" {
						block = append(block, "")
						j++
						continue
					}
					break
				}
				for len(block) > 0 && block[len(block)-1] == "" {
					block = block[:len(block)-1]
				}
				sl.Instruction = strings.Join(block, "\n")
				i = j
			} else {
				sl.Instruction = decodeDSLString(val)
				i++
			}
		case "acceptance_criteria":
			items, consumed, err := parseDSLStringList(val, bodyLines, i)
			if err != nil {
				diags = append(diags, BlueprintDiagnostic{
					Line:     lineNo,
					Severity: "error",
					Message:  fmt.Sprintf("acceptance_criteria 格式错误: %v", err),
				})
				i += consumed
				continue
			}
			sl.AcceptanceCriteria = items
			i += consumed
		default:
			diags = append(diags, BlueprintDiagnostic{
				Line:     lineNo,
				Severity: "error",
				Message:  fmt.Sprintf("未知槽位属性键 %q", key),
			})
			i++
		}
	}

	if strings.TrimSpace(sl.Title) == "" {
		diags = append(diags, BlueprintDiagnostic{
			Line:     startLineNo - 1,
			Severity: "error",
			Message:  fmt.Sprintf("槽位 %q 缺少标题（请在上方添加 ## 标题或在块内声明 title）", slotID),
		})
	}
	return sl, diags
}

func parseDSLStringList(inlineVal string, bodyLines []string, idx int) ([]string, int, error) {
	if inlineVal != "" {
		var list []string
		if err := json.Unmarshal([]byte(inlineVal), &list); err != nil {
			return nil, 1, err
		}
		return list, 1, nil
	}
	var out []string
	j := idx + 1
	for j < len(bodyLines) {
		l := bodyLines[j]
		trimmed := strings.TrimSpace(l)
		if trimmed == "" {
			j++
			continue
		}
		if strings.HasPrefix(trimmed, "- ") {
			item := decodeDSLString(strings.TrimSpace(trimmed[2:]))
			out = append(out, item)
			j++
			continue
		}
		break
	}
	return out, j - idx, nil
}

func encodeDSLString(s string) string {
	trimmed := strings.TrimSpace(s)
	if trimmed == "" {
		return `""`
	}
	if strings.ContainsAny(trimmed, "\n\"\\") || strings.HasPrefix(trimmed, "[") || strings.HasPrefix(trimmed, "{") {
		raw, _ := json.Marshal(trimmed)
		return string(raw)
	}
	return trimmed
}

func decodeDSLString(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if len(trimmed) >= 2 && trimmed[0] == '"' && trimmed[len(trimmed)-1] == '"' {
		var s string
		if err := json.Unmarshal([]byte(trimmed), &s); err == nil {
			return s
		}
	}
	if len(trimmed) >= 2 && trimmed[0] == '\'' && trimmed[len(trimmed)-1] == '\'' {
		return trimmed[1 : len(trimmed)-1]
	}
	return trimmed
}

func isClosingFence(trimmed string, fenceChar byte, fenceLen int) bool {
	if len(trimmed) < fenceLen {
		return false
	}
	for i := 0; i < len(trimmed); i++ {
		if trimmed[i] != fenceChar {
			return false
		}
	}
	return true
}

func cloneSlotSpec(sl SlotSpec) SlotSpec {
	cp := sl
	if len(sl.AcceptanceCriteria) > 0 {
		cp.AcceptanceCriteria = append([]string(nil), sl.AcceptanceCriteria...)
	}
	if len(sl.FocusGlobs) > 0 {
		cp.FocusGlobs = append([]string(nil), sl.FocusGlobs...)
	}
	if len(sl.IRFacets) > 0 {
		cp.IRFacets = append([]string(nil), sl.IRFacets...)
	}
	return cp
}
