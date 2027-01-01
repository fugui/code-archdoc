package services

import (
	"fmt"
	"log"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
	"unicode"

	"code-archdoc/config"
	"code-archdoc/models"
	"code-archdoc/pkg/refdoc"
	"code-archdoc/pkg/sandbox"
)

const (
	maxFrontmatterTOCSections = 40
	maxInlineRefDocItems      = 15
	maxInlineRefDocTokens     = 2000
	maxInlineRefSummaryRunes  = 120
	maxSanitizedTitleRunes    = 48
)

var refViewScopeOrder = []string{
	models.RefDocScopeModule,
	models.RefDocScopeRepo,
	models.RefDocScopeGroup,
	models.RefDocScopeSubsystem,
	models.RefDocScopeProduct,
	models.RefDocScopeSystem,
	"other",
}

// ExportReadOnlyRefView 按内容寻址导出当前任务/会话锁定的参考文档只读检索视图：
//   - 根目录：<data>/ref_views/v1_<digest>/
//   - 每篇文件带标准 YAML Frontmatter（含 ref_doc:<id>@v<ver> 与偏移后实际行号的 sec-N 映射）
//   - 生成轻量 INDEX.md 索引供 OpenCode 用 grep/glob/read 按需自主检索
func (s *RefDocService) ExportReadOnlyRefView(snaps []models.TaskReferenceDocSnapshot) (string, map[uint]string, error) {
	if s == nil || len(snaps) == 0 {
		return "", nil, nil
	}

	digest := ComputeRefDocsDigest(snaps)
	if digest == "" {
		return "", nil, nil
	}

	viewsBase := filepath.Join(filepath.Dir(s.refDocsDir), "ref_views")
	if err := os.MkdirAll(viewsBase, 0o750); err != nil {
		return "", nil, fmt.Errorf("创建 ref_views 根目录失败: %w", err)
	}

	targetDir, err := sandbox.SafeJoin(viewsBase, "v1_"+digest)
	if err != nil {
		return "", nil, err
	}

	sortedSnaps := sortRefDocSnapshotsNearestFirst(snaps)
	exportedPaths := make(map[uint]string, len(sortedSnaps))
	usedRel := make(map[string]bool, len(sortedSnaps))
	for _, snap := range sortedSnaps {
		rel := buildRefDocViewRelPath(snap, usedRel)
		exportedPaths[snap.DocID] = rel
	}

	indexPath := filepath.Join(targetDir, "INDEX.md")
	if st, statErr := os.Stat(targetDir); statErr == nil && st.IsDir() {
		if idxSt, idxErr := os.Stat(indexPath); idxErr == nil && !idxSt.IsDir() {
			now := time.Now()
			_ = os.Chtimes(targetDir, now, now)
			return canonicalizeRefViewPath(targetDir), exportedPaths, nil
		}
	}

	stageDir, err := os.MkdirTemp(viewsBase, ".v1_"+digest+".tmp-*")
	if err != nil {
		return "", nil, fmt.Errorf("创建 ref_views 临时目录失败: %w", err)
	}
	cleanupStage := true
	defer func() {
		if cleanupStage {
			_ = os.RemoveAll(stageDir)
		}
	}()

	exportedSnaps := make([]models.TaskReferenceDocSnapshot, 0, len(sortedSnaps))
	finalPaths := make(map[uint]string, len(sortedSnaps))
	for _, snap := range sortedSnaps {
		content, readErr := s.ReadVersionContent(snap.DocID, snap.VersionNo)
		if readErr != nil {
			log.Printf("[%s] 导出参考文档视图跳过 ref_doc:%d@v%d（读取版本失败）: %v", config.ServiceName, snap.DocID, snap.VersionNo, readErr)
			continue
		}
		rel := exportedPaths[snap.DocID]
		dstPath, joinErr := sandbox.SafeJoin(stageDir, rel)
		if joinErr != nil {
			log.Printf("[%s] 导出参考文档视图跳过 ref_doc:%d@v%d（路径非法 %q）: %v", config.ServiceName, snap.DocID, snap.VersionNo, rel, joinErr)
			continue
		}
		if mkErr := os.MkdirAll(filepath.Dir(dstPath), 0o750); mkErr != nil {
			return "", nil, fmt.Errorf("创建参考文档视图子目录失败: %w", mkErr)
		}
		docBytes := []byte(renderRefViewMarkdown(snap, content))
		if wrErr := os.WriteFile(dstPath, docBytes, 0o440); wrErr != nil {
			return "", nil, fmt.Errorf("写入参考文档视图文件 %s 失败: %w", rel, wrErr)
		}
		exportedSnaps = append(exportedSnaps, snap)
		finalPaths[snap.DocID] = rel
	}

	indexContent := buildRefViewIndexMarkdown(exportedSnaps, finalPaths)
	if wrErr := os.WriteFile(filepath.Join(stageDir, "INDEX.md"), []byte(indexContent), 0o440); wrErr != nil {
		return "", nil, fmt.Errorf("写入参考文档视图 INDEX.md 失败: %w", wrErr)
	}

	if renErr := os.Rename(stageDir, targetDir); renErr != nil {
		if idxSt, idxErr := os.Stat(indexPath); idxErr == nil && !idxSt.IsDir() {
			return canonicalizeRefViewPath(targetDir), finalPaths, nil
		}
		// 目标存在但不完整时，清理后重试一次原子落位
		if rmErr := os.RemoveAll(targetDir); rmErr == nil {
			if retryErr := os.Rename(stageDir, targetDir); retryErr == nil {
				cleanupStage = false
				return canonicalizeRefViewPath(targetDir), finalPaths, nil
			}
		}
		return "", nil, fmt.Errorf("原子落位 ref_views 目录失败: %w", renErr)
	}
	cleanupStage = false
	return canonicalizeRefViewPath(targetDir), finalPaths, nil
}

func canonicalizeRefViewPath(dir string) string {
	absDir, err := filepath.Abs(dir)
	if err != nil {
		absDir = filepath.Clean(dir)
	}
	if canon, symErr := filepath.EvalSymlinks(absDir); symErr == nil && canon != "" {
		return canon
	}
	return absDir
}

func normalizeRefViewScope(scope string) string {
	switch strings.TrimSpace(scope) {
	case models.RefDocScopeModule,
		models.RefDocScopeRepo,
		models.RefDocScopeGroup,
		models.RefDocScopeSubsystem,
		models.RefDocScopeProduct,
		models.RefDocScopeSystem:
		return strings.TrimSpace(scope)
	default:
		return "other"
	}
}

func normalizeRefViewKind(kind string) string {
	cleaned := sanitizePathSegment(kind, 32)
	if cleaned == "" {
		return "other"
	}
	return cleaned
}

func buildRefDocViewRelPath(snap models.TaskReferenceDocSnapshot, used map[string]bool) string {
	scope := normalizeRefViewScope(snap.ScopeLevel)
	suffix := fmt.Sprintf("__ref%d.md", snap.DocID)

	var baseRel string
	if sp := cleanSourceRelPath(snap.SourcePath); sp != "" {
		ext := strings.ToLower(filepath.Ext(sp))
		if ext == ".md" || ext == ".markdown" {
			sp = sp[:len(sp)-len(ext)]
		}
		baseRel = scope + "/" + sp + suffix
	} else {
		kind := normalizeRefViewKind(snap.DocKind)
		titleSlug := sanitizePathSegment(snap.Title, maxSanitizedTitleRunes)
		if titleSlug == "" {
			titleSlug = "doc"
		}
		baseRel = scope + "/" + kind + "/" + titleSlug + suffix
	}

	rel := filepath.ToSlash(filepath.Clean(baseRel))
	if !used[rel] {
		used[rel] = true
		return rel
	}
	// 极端重名兜底
	ext := ".md"
	stem := strings.TrimSuffix(rel, ext)
	for i := 2; ; i++ {
		cand := fmt.Sprintf("%s_%d%s", stem, i, ext)
		if !used[cand] {
			used[cand] = true
			return cand
		}
	}
}

func cleanSourceRelPath(raw string) string {
	s := strings.TrimSpace(strings.ReplaceAll(raw, "\\", "/"))
	s = strings.TrimPrefix(s, "/")
	if s == "" {
		return ""
	}
	parts := strings.Split(s, "/")
	clean := make([]string, 0, len(parts))
	for _, p := range parts {
		p = strings.TrimSpace(p)
		if p == "" || p == "." || p == ".." {
			continue
		}
		clean = append(clean, p)
	}
	return strings.Join(clean, "/")
}

func sanitizePathSegment(raw string, maxRunes int) string {
	var b strings.Builder
	lastSep := false
	for _, r := range strings.TrimSpace(raw) {
		switch {
		case unicode.IsLetter(r) || unicode.IsDigit(r) || r == '-' || r == '_':
			b.WriteRune(r)
			lastSep = false
		default:
			if !lastSep && b.Len() > 0 {
				b.WriteByte('-')
				lastSep = true
			}
		}
	}
	out := strings.Trim(b.String(), "-_")
	if maxRunes > 0 {
		rs := []rune(out)
		if len(rs) > maxRunes {
			out = strings.Trim(string(rs[:maxRunes]), "-_")
		}
	}
	return out
}

func renderRefViewMarkdown(snap models.TaskReferenceDocSnapshot, content string) string {
	normalized := strings.ReplaceAll(content, "\r\n", "\n")

	toc := snap.TOC
	if len(toc) == 0 && strings.TrimSpace(normalized) != "" {
		refTOC := refdoc.ParseTOC(normalized)
		toc = make([]models.HeadingNode, 0, len(refTOC))
		for _, n := range refTOC {
			toc = append(toc, models.HeadingNode{
				SectionID: n.SectionID,
				Title:     n.Title,
				Level:     n.Level,
				StartLine: n.StartLine,
				EndLine:   n.EndLine,
				RuneCount: n.RuneCount,
				IsChunk:   n.IsChunk,
			})
		}
	}

	var fmLines []string
	fmLines = append(fmLines, "---")
	fmLines = append(fmLines, fmt.Sprintf("ref_doc: ref_doc:%d@v%d", snap.DocID, snap.VersionNo))
	fmLines = append(fmLines, fmt.Sprintf("title: %s", singleLineText(snap.Title)))
	scopeLabel := strings.TrimSpace(snap.SourceScopeLabel)
	if scopeLabel != "" {
		fmLines = append(fmLines, fmt.Sprintf("scope: %s / %s", normalizeRefViewScope(snap.ScopeLevel), singleLineText(scopeLabel)))
	} else {
		fmLines = append(fmLines, fmt.Sprintf("scope: %s", normalizeRefViewScope(snap.ScopeLevel)))
	}
	fmLines = append(fmLines, fmt.Sprintf("kind: %s", singleLineText(snap.DocKind)))

	secLines := make([]string, 0)
	if len(toc) > 0 {
		secLines = append(secLines, "sections:")
		limit := len(toc)
		if limit > maxFrontmatterTOCSections {
			limit = maxFrontmatterTOCSections
		}
		for i := 0; i < limit; i++ {
			secLines = append(secLines, "")
		}
		if len(toc) > maxFrontmatterTOCSections {
			secLines = append(secLines, fmt.Sprintf("  # ... 共 %d 节", len(toc)))
		}
	}
	// 总行数 = len(fmLines) + len(secLines) + 2（"---" + 空行分隔）
	lineOffset := len(fmLines) + len(secLines) + 2
	if len(toc) > 0 {
		fmLines = append(fmLines, "sections:")
		limit := len(toc)
		if limit > maxFrontmatterTOCSections {
			limit = maxFrontmatterTOCSections
		}
		for i := 0; i < limit; i++ {
			n := toc[i]
			start := n.StartLine + lineOffset
			end := n.EndLine + lineOffset
			fmLines = append(fmLines, fmt.Sprintf("  - %s: %s (L%d-L%d)", n.SectionID, singleLineText(n.Title), start, end))
		}
		if len(toc) > maxFrontmatterTOCSections {
			fmLines = append(fmLines, fmt.Sprintf("  # ... 共 %d 节", len(toc)))
		}
	}
	fmLines = append(fmLines, "---")
	fmLines = append(fmLines, "")

	return strings.Join(fmLines, "\n") + "\n" + normalized
}

func buildRefViewIndexMarkdown(snaps []models.TaskReferenceDocSnapshot, paths map[uint]string) string {
	var sb strings.Builder
	scopeCounts := countRefDocScopes(snaps)
	dirCounts := make(map[string]int)
	grouped := make(map[string][]models.TaskReferenceDocSnapshot)

	for _, snap := range snaps {
		sc := normalizeRefViewScope(snap.ScopeLevel)
		grouped[sc] = append(grouped[sc], snap)
		if rel, ok := paths[snap.DocID]; ok {
			dir := filepath.ToSlash(filepath.Dir(rel))
			dirCounts[dir]++
		}
	}

	sb.WriteString("# 架构参考文档只读检索索引\n\n")
	fmt.Fprintf(&sb, "- 总篇数：%d\n", len(snaps))
	fmt.Fprintf(&sb, "- 层级分布：%s\n\n", formatScopeCountSummary(scopeCounts))

	if len(dirCounts) > 0 {
		dirs := make([]string, 0, len(dirCounts))
		for d := range dirCounts {
			dirs = append(dirs, d)
		}
		sort.Strings(dirs)
		sb.WriteString("## 目录概览\n\n")
		for _, d := range dirs {
			fmt.Fprintf(&sb, "- `%s/` (%d 篇)\n", d, dirCounts[d])
		}
		sb.WriteString("\n")
	}

	sb.WriteString("## 文档清单（按作用域由近及远）\n\n")
	for _, sc := range refViewScopeOrder {
		items := grouped[sc]
		if len(items) == 0 {
			continue
		}
		fmt.Fprintf(&sb, "### %s (%d 篇)\n\n", sc, len(items))
		for _, snap := range items {
			rel := paths[snap.DocID]
			line := fmt.Sprintf("- `%s` | `ref_doc:%d@v%d` | %s | %s",
				rel, snap.DocID, snap.VersionNo, singleLineText(snap.Title), singleLineText(snap.DocKind))
			if len(snap.DeclaredTerms) > 0 {
				limit := len(snap.DeclaredTerms)
				if limit > 5 {
					limit = 5
				}
				terms := make([]string, 0, limit)
				for i := 0; i < limit; i++ {
					if t := singleLineText(snap.DeclaredTerms[i]); t != "" {
						terms = append(terms, t)
					}
				}
				if len(terms) > 0 {
					line += " | 术语: " + strings.Join(terms, ", ")
				}
			}
			sb.WriteString(line + "\n")
		}
		sb.WriteString("\n")
	}
	return sb.String()
}

// buildAgentRefDocsContext 构建严格受预算封顶的 Agent-First 参考文档目录指引与贴身索引。
// 优先按作用域由近及远披露（module > repo > group > subsystem > product > system），
// 其余长尾文档仅通过 RefDir + INDEX.md 引导 OpenCode 按需自主检索。
func buildAgentRefDocsContext(snaps []models.TaskReferenceDocSnapshot, refDir string, exportedPaths map[uint]string) string {
	if len(snaps) == 0 {
		return ""
	}
	sorted := sortRefDocSnapshotsNearestFirst(snaps)
	scopeCounts := countRefDocScopes(sorted)

	var sb strings.Builder
	fmt.Fprintf(&sb, "共绑定生效参考文档 %d 篇（层级分布：%s）。\n", len(sorted), formatScopeCountSummary(scopeCounts))
	if trimmedDir := strings.TrimSpace(refDir); trimmedDir != "" {
		fmt.Fprintf(&sb, "只读参考文档目录：`%s`\n", trimmedDir)
		fmt.Fprintf(&sb, "总索引文件：`%s/INDEX.md`\n", trimmedDir)
		sb.WriteString("检索与引用指引：\n")
		sb.WriteString("1. 先阅读目标源码建立事实，再按需查阅参考文档补充业务背景、上位架构约束与领域术语。\n")
		fmt.Fprintf(&sb, "2. 优先在 `%s` 中使用 `grep` 按服务名/模块名/符号/表名定向搜索，或用 `grep`/`read` 查阅 `%s/INDEX.md` 定位后再 `read` 目标文档相关行区间；禁止批量通读全部文档。\n", trimmedDir, trimmedDir)
		fmt.Fprintf(&sb, "3. 引用参考文档时必须按文件顶部 Frontmatter 写入 `cited_anchors`（`scope: \"ref_doc\"`, `file_path: \"ref_doc:<id>@v<ver>#<sec-id>\"` 或省略 `#<sec-id>` 写 `ref_doc:<id>@v<ver>`, `symbol_kind: \"ref_doc\"`, `fq_symbol: \"\"`），严禁将 `%s` 物理路径当作代码锚点。\n\n", trimmedDir)
	} else {
		sb.WriteString("\n")
	}

	usedTokens := refdoc.EstimateTextTokens(sb.String())
	shown := 0
	for _, s := range sorted {
		if shown >= maxInlineRefDocItems {
			break
		}
		line := formatInlineRefDocLine(s, exportedPaths[s.DocID])
		lineTokens := refdoc.EstimateTextTokens(line)
		// 至少保留首条高优贴身记录，避免单篇/极小集合丢失引用提示
		if shown > 0 && usedTokens+lineTokens > maxInlineRefDocTokens {
			break
		}
		sb.WriteString(line)
		usedTokens += lineTokens
		shown++
	}

	omitted := len(sorted) - shown
	if omitted > 0 {
		if trimmedDir := strings.TrimSpace(refDir); trimmedDir != "" {
			fmt.Fprintf(&sb, "- ... 其余 %d 篇上位/长尾参考文档已完整挂载于 `%s`（总索引见 `%s/INDEX.md`），请按需使用 `grep`/`glob`/`read` 检索。\n", omitted, trimmedDir, trimmedDir)
		} else {
			fmt.Fprintf(&sb, "- ... 其余 %d 篇参考文档已省略（当前只读视图不可用）。\n", omitted)
		}
	}
	return sb.String()
}

func formatInlineRefDocLine(s models.TaskReferenceDocSnapshot, relPath string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "- [ref_doc:%d@v%d] %s (%s / %s)",
		s.DocID, s.VersionNo, singleLineText(s.Title), singleLineText(s.DocKind), singleLineText(s.SourceScopeLabel))
	if relPath != "" {
		fmt.Fprintf(&b, " | path: `%s`", relPath)
	}
	if sum := truncateRunes(singleLineText(s.SummaryMD), maxInlineRefSummaryRunes); sum != "" {
		fmt.Fprintf(&b, " — %s", sum)
	}
	b.WriteByte('\n')
	return b.String()
}

func sortRefDocSnapshotsNearestFirst(snaps []models.TaskReferenceDocSnapshot) []models.TaskReferenceDocSnapshot {
	out := make([]models.TaskReferenceDocSnapshot, len(snaps))
	copy(out, snaps)
	sort.Slice(out, func(i, j int) bool {
		ri := models.RefDocScopeRank(out[i].ScopeLevel)
		rj := models.RefDocScopeRank(out[j].ScopeLevel)
		if ri != rj {
			return ri > rj
		}
		return out[i].DocID < out[j].DocID
	})
	return out
}

func countRefDocScopes(snaps []models.TaskReferenceDocSnapshot) map[string]int {
	counts := make(map[string]int)
	for _, s := range snaps {
		counts[normalizeRefViewScope(s.ScopeLevel)]++
	}
	return counts
}

func formatScopeCountSummary(counts map[string]int) string {
	var parts []string
	for _, sc := range refViewScopeOrder {
		if n := counts[sc]; n > 0 {
			parts = append(parts, fmt.Sprintf("%s %d", sc, n))
		}
	}
	if len(parts) == 0 {
		return "无"
	}
	return strings.Join(parts, " / ")
}

func singleLineText(raw string) string {
	cleaned := strings.ReplaceAll(raw, "\r\n", " ")
	cleaned = strings.ReplaceAll(cleaned, "\n", " ")
	cleaned = strings.ReplaceAll(cleaned, "\r", " ")
	return strings.Join(strings.Fields(cleaned), " ")
}
