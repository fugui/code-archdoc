package drift

import (
	"context"
	"path"
	"sort"
	"strings"

	"code-common/backend/gitsync"
)

// AnchorEvidenceInput 描述章节关联的单个稳定证据锚点（零数据库耦合；支持 ADR-15 四级证据与 snippet_hash）。
type AnchorEvidenceInput struct {
	Scope              string // "" (默认 module) | "repo"
	FilePath           string
	SymbolKind         string
	FQSymbol           string
	EvidenceLevel      string // exact_contract | text_match | file_exists | unverified
	SnippetHash        string // 归一化原文片段哈希（ADR-15 D-4/D-5）
	SnippetHashAlgo    string // sha256_lf_v1
	ContentFingerprint string
	LineStart          int
	LineEnd            int
}

// SectionEvidenceInput 描述已发布文档中单个章节及其全部证据锚点。
type SectionEvidenceInput struct {
	SlotID    string
	SlotTitle string
	Ownership string
	Evidences []AnchorEvidenceInput
}

// AffectedSlot 描述受 Code Drift 或 Spec Drift 影响的单个章节槽位明细。
type AffectedSlot struct {
	SlotID         string   `json:"slot_id"`
	SlotTitle      string   `json:"slot_title"`
	Ownership      string   `json:"ownership"`
	Reason         string   `json:"reason"`
	ChangeKind     string   `json:"change_kind"` // added | modified | removed
	ChangedSymbols []string `json:"changed_symbols,omitempty"`
	ChangedFiles   []string `json:"changed_files,omitempty"`
}

// FileBlobReader 按提交哈希与仓库相对路径读取单文件字节流。
type FileBlobReader func(ctx context.Context, commitSHA, repoRelPath string) ([]byte, error)

// SingleFileSymbolExtractor 对单个变更源码文件运行轻量 L1 抽取，返回 fq_symbol -> content_fingerprint 映射。
type SingleFileSymbolExtractor func(ctx context.Context, relPath string, content []byte) (map[string]string, error)

// CodeDriftInput 定义章节级无 AST Code Drift 纯计算引擎入参。
type CodeDriftInput struct {
	PublishedCommitSHA string
	RemoteHeadSHA      string
	Subdirectory       string
	ChangedFiles       []gitsync.ChangedFile
	Sections           []SectionEvidenceInput
	ReadBlob           FileBlobReader
	ReadDiffU0         DiffU0Reader              // ADR-15 D-5：读取单文件 git diff -U0
	ExtractSymbols     SingleFileSymbolExtractor // Deprecated(ADR-15): 仅作旧无 snippet_hash 锚点过渡兼容，Wave B3 清理
}

// CodeDriftResult 输出章节级 Code Drift 检测结果与实际解析文件计数。
type CodeDriftResult struct {
	HasDrift      bool           `json:"has_drift"`
	Precision     string         `json:"precision"` // section_level | repo_level
	AffectedSlots []AffectedSlot `json:"affected_slots"`
	ParsedFiles   int            `json:"parsed_files"`
}

// DetectCodeDrift 执行两阶段章节级 Code Drift 精确定位（03-doctype-drift-and-publishing.md §4.2 / SC-11）：
// 阶段 1：快速路径比较 SHA -> 构建变更文件索引，零开销跳过未触及任何证据锚点的变更文件；
// 阶段 2：仅对触及证据锚点的变更文件读取新版 blob 运行单文件 L1 提取器，按 fq_symbol + content_fingerprint
// 精准区分 file_removed_or_renamed / symbol_removed / symbol_modified；仅行号平移（指纹一致）判定无漂移。
func DetectCodeDrift(ctx context.Context, in CodeDriftInput) CodeDriftResult {
	if ctx == nil {
		ctx = context.Background()
	}

	pubSHA := strings.TrimSpace(in.PublishedCommitSHA)
	headSHA := strings.TrimSpace(in.RemoteHeadSHA)
	if pubSHA == headSHA || headSHA == "" {
		return CodeDriftResult{
			HasDrift:      false,
			Precision:     "section_level",
			AffectedSlots: []AffectedSlot{},
			ParsedFiles:   0,
		}
	}

	if len(in.ChangedFiles) == 0 || len(in.Sections) == 0 {
		return CodeDriftResult{
			HasDrift:      false,
			Precision:     "section_level",
			AffectedSlots: []AffectedSlot{},
			ParsedFiles:   0,
		}
	}

	// 构建文件变更索引（对重命名同时索引 OldPath，确保旧证据路径被精准识别为 file_removed_or_renamed）
	changedMap := make(map[string]gitsync.ChangedFile, len(in.ChangedFiles)*2)
	for _, cf := range in.ChangedFiles {
		normPath := normalizeRelPath(cf.Path)
		if normPath != "" {
			changedMap[normPath] = cf
		}
		if strings.ToUpper(cf.Status) == "R" && strings.TrimSpace(cf.OldPath) != "" {
			normOld := normalizeRelPath(cf.OldPath)
			if normOld != "" {
				changedMap[normOld] = cf
			}
		}
	}

	normSubdir := normalizeRelPath(in.Subdirectory)

	// 按需单文件读取/解析缓存，避免同一文件多个证据锚点重复读取/解析
	type parsedFileCache struct {
		blob        []byte
		blobOK      bool
		hunks       []DiffHunk
		hunksLoaded bool
		protoSyms   map[string]string
		protoLoaded bool
		protoOK     bool
		symbols     map[string]string
		symsLoaded  bool
		symsOK      bool
	}
	fileCache := make(map[string]*parsedFileCache)
	parsedCount := 0

	getFileCache := func(repoRel string) *parsedFileCache {
		if c, ok := fileCache[repoRel]; ok {
			return c
		}
		c := &parsedFileCache{}
		if in.ReadBlob != nil {
			if blob, err := in.ReadBlob(ctx, headSHA, repoRel); err == nil {
				c.blob = blob
				c.blobOK = true
				parsedCount++
			}
		}
		fileCache[repoRel] = c
		return c
	}

	loadHunks := func(c *parsedFileCache, repoRel string) []DiffHunk {
		if !c.hunksLoaded {
			c.hunksLoaded = true
			if in.ReadDiffU0 != nil {
				if diffText, err := in.ReadDiffU0(ctx, pubSHA, headSHA, repoRel); err == nil {
					c.hunks = ParseUnifiedDiffU0Hunks(diffText)
				}
			}
		}
		return c.hunks
	}

	affected := make([]AffectedSlot, 0)

	for _, sec := range in.Sections {
		if len(sec.Evidences) == 0 {
			continue
		}

		slotReason := ""
		slotChangeKind := ""
		symSet := make(map[string]bool)
		fileSet := make(map[string]bool)

		recordImpact := func(reason, changeKind, symbol, filePath string) {
			if slotReason == "" || reasonPriority(reason) > reasonPriority(slotReason) {
				slotReason = reason
				slotChangeKind = changeKind
			}
			if symbol != "" {
				symSet[symbol] = true
			}
			if filePath != "" {
				fileSet[filePath] = true
			}
		}

		// 统计本章节已具备细粒度符号级锚点的文件集合：
		// 若同一文件同时存在 file 级提及与精确符号锚点（如 cpp_func），文件修改时仅以细粒度符号指纹判定漂移，
		// 避免修改同文件内其他无关函数导致整文件级 file_modified 误报（ADR-03 / SC-11）。
		// ADR-16 D-5.1：两处循环均统一跳过 proposed_design / scope="proposed" 拟新增契约，避免对未落地文件误报漂移。
		symbolCoveredFiles := make(map[string]bool)
		for _, anchor := range sec.Evidences {
			if isProposedDesignAnchor(anchor) {
				continue
			}
			hasSnippet := strings.TrimSpace(anchor.SnippetHash) != "" && anchor.LineStart > 0
			if hasSnippet || (anchor.SymbolKind != "file" && strings.TrimSpace(anchor.FQSymbol) != "") {
				if rel := normalizeRelPath(anchor.FilePath); rel != "" {
					symbolCoveredFiles[rel] = true
				}
			}
		}

		for _, anchor := range sec.Evidences {
			if isProposedDesignAnchor(anchor) || anchor.SymbolKind == "module_doc" {
				// module_doc 锚点由 ModuleDigestDrift 独立评估并与 Git Diff 漂移合并
				continue
			}
			anchorRel := normalizeRelPath(anchor.FilePath)
			if anchorRel == "" {
				continue
			}
			isRepoScopeAnchor := strings.TrimSpace(anchor.Scope) == "repo"
			repoRel := anchorRel
			if !isRepoScopeAnchor && normSubdir != "" {
				repoRel = normalizeRelPath(path.Join(normSubdir, anchorRel))
			}

			cf, touched := changedMap[repoRel]
			if !touched && !isRepoScopeAnchor && normSubdir != "" {
				// 兜底兼容锚点中已自带子目录前缀的历史数据
				cf, touched = changedMap[anchorRel]
				if touched {
					repoRel = anchorRel
				}
			}
			if !touched {
				continue
			}

			removedReason := "file_removed_or_renamed"
			symRemovedReason := "symbol_removed"
			symModifiedReason := "symbol_modified"
			fileModifiedReason := "file_modified"
			if isRepoScopeAnchor {
				removedReason = "external_contract_removed"
				symRemovedReason = "external_contract_removed"
				symModifiedReason = "external_contract_modified"
				fileModifiedReason = "external_contract_modified"
			}

			status := strings.ToUpper(strings.TrimSpace(cf.Status))
			if status == "D" || (status == "R" && normalizeRelPath(cf.OldPath) == repoRel) {
				recordImpact(removedReason, "removed", anchor.FQSymbol, anchorRel)
				continue
			}

			// 统计本章节已具备细粒度（符号或原文 snippet_hash）锚点的文件集合
			hasSnippet := strings.TrimSpace(anchor.SnippetHash) != "" && anchor.LineStart > 0
			if !hasSnippet && (anchor.SymbolKind == "file" || strings.TrimSpace(anchor.FQSymbol) == "") {
				if symbolCoveredFiles[anchorRel] {
					continue
				}
				recordImpact(fileModifiedReason, "modified", "", anchorRel)
				continue
			}

			// ADR-15 D-5 无 AST 精确定位：
			// 1. 精确 Proto 契约 -> 纯 Go repomap.ParseProtoFile 结构化比对（零 CGO）
			isProtoContract := anchor.EvidenceLevel == "exact_contract" || strings.HasPrefix(anchor.SymbolKind, "proto_")
			if isProtoContract && strings.HasSuffix(strings.ToLower(anchorRel), ".proto") {
				targetBlobPath := repoRel
				if status == "R" && normalizeRelPath(cf.Path) != "" {
					targetBlobPath = normalizeRelPath(cf.Path)
				}
				fc := getFileCache(targetBlobPath)
				if !fc.blobOK {
					recordImpact(fileModifiedReason, "modified", anchor.FQSymbol, anchorRel)
					continue
				}
				if !fc.protoLoaded {
					fc.protoLoaded = true
					fc.protoSyms, fc.protoOK = extractProtoContractFingerprints(ctx, anchorRel, fc.blob)
				}
				if !fc.protoOK {
					recordImpact("relocation_ambiguous", "modified", anchor.FQSymbol, anchorRel)
					continue
				}
				newFP, exists := lookupSymbolFingerprint(fc.protoSyms, anchor.FQSymbol)
				if !exists {
					if isRepoScopeAnchor {
						recordImpact("external_contract_removed", "removed", anchor.FQSymbol, anchorRel)
					} else {
						recordImpact("proto_contract_changed", "removed", anchor.FQSymbol, anchorRel)
					}
					continue
				}
				if anchor.ContentFingerprint != "" && newFP != "" && newFP != anchor.ContentFingerprint {
					if isRepoScopeAnchor {
						recordImpact("external_contract_modified", "modified", anchor.FQSymbol, anchorRel)
					} else {
						recordImpact("proto_contract_changed", "modified", anchor.FQSymbol, anchorRel)
					}
				}
				continue
			}

			// 2. 无 AST 文本锚点：git diff -U0 行偏移重定位 + snippet_hash 比对
			if strings.TrimSpace(anchor.SnippetHash) != "" {
				fc := getFileCache(repoRel)
				if !fc.blobOK {
					recordImpact(fileModifiedReason, "modified", anchor.FQSymbol, anchorRel)
					continue
				}
				hunks := loadHunks(fc, repoRel)
				outcome := RelocateAndCompareSnippet(anchor.LineStart, anchor.LineEnd, anchor.SnippetHash, hunks, fc.blob)
				switch outcome {
				case RelocationUnchanged:
					// 纯行号移动、原文未变 -> 零漂移！
				case RelocationRemoved:
					if isRepoScopeAnchor {
						recordImpact("external_contract_removed", "removed", anchor.FQSymbol, anchorRel)
					} else {
						recordImpact("snippet_removed", "removed", anchor.FQSymbol, anchorRel)
					}
				case RelocationAmbiguous:
					if isRepoScopeAnchor {
						recordImpact("external_contract_modified", "modified", anchor.FQSymbol, anchorRel)
					} else {
						recordImpact("relocation_ambiguous", "modified", anchor.FQSymbol, anchorRel)
					}
				default:
					if isRepoScopeAnchor {
						recordImpact("external_contract_modified", "modified", anchor.FQSymbol, anchorRel)
					} else {
						recordImpact("snippet_modified", "modified", anchor.FQSymbol, anchorRel)
					}
				}
				continue
			}

			// 3. 兼容路径：旧无 snippet_hash 的符号锚点（Wave B3 清理后彻底退场）
			fc := getFileCache(repoRel)
			if !fc.symsLoaded {
				fc.symsLoaded = true
				if fc.blobOK && in.ExtractSymbols != nil {
					parsedCount++
					if syms, exErr := in.ExtractSymbols(ctx, anchorRel, fc.blob); exErr == nil {
						fc.symbols = syms
						fc.symsOK = true
					}
				}
			}
			if !fc.symsOK {
				recordImpact(fileModifiedReason, "modified", anchor.FQSymbol, anchorRel)
				continue
			}

			newFP, exists := lookupSymbolFingerprint(fc.symbols, anchor.FQSymbol)
			if !exists {
				recordImpact(symRemovedReason, "removed", anchor.FQSymbol, anchorRel)
				continue
			}
			if anchor.ContentFingerprint != "" && newFP != "" && newFP != anchor.ContentFingerprint {
				recordImpact(symModifiedReason, "modified", anchor.FQSymbol, anchorRel)
			}
		}

		if slotReason != "" {
			syms := mapKeysSorted(symSet)
			files := mapKeysSorted(fileSet)
			affected = append(affected, AffectedSlot{
				SlotID:         sec.SlotID,
				SlotTitle:      sec.SlotTitle,
				Ownership:      sec.Ownership,
				Reason:         slotReason,
				ChangeKind:     slotChangeKind,
				ChangedSymbols: syms,
				ChangedFiles:   files,
			})
		}
	}

	return CodeDriftResult{
		HasDrift:      len(affected) > 0,
		Precision:     "section_level",
		AffectedSlots: affected,
		ParsedFiles:   parsedCount,
	}
}

func lookupSymbolFingerprint(symMap map[string]string, fqSymbol string) (string, bool) {
	if len(symMap) == 0 {
		return "", false
	}
	if fp, ok := symMap[fqSymbol]; ok {
		return fp, true
	}
	// 兜底处理无命名空间前缀的短符号（仅当唯一命中时才匹配，防止同名误判）
	suffix1 := "::" + fqSymbol
	suffix2 := "." + fqSymbol
	var matchedFP string
	matchCount := 0
	for k, fp := range symMap {
		if strings.HasSuffix(k, suffix1) || strings.HasSuffix(k, suffix2) {
			matchedFP = fp
			matchCount++
		}
	}
	if matchCount == 1 {
		return matchedFP, true
	}
	return "", false
}

func reasonPriority(reason string) int {
	switch reason {
	case "file_removed_or_renamed", "file_removed":
		return 8
	case "symbol_removed", "snippet_removed":
		return 7
	case "proto_contract_changed":
		return 6
	case "symbol_modified", "snippet_modified":
		return 5
	case "relocation_ambiguous":
		return 4
	case "file_modified":
		return 3
	case "external_contract_removed":
		return 2
	case "external_contract_modified":
		return 1
	default:
		return 0
	}
}

func normalizeRelPath(p string) string {
	trimmed := strings.TrimSpace(p)
	if trimmed == "" {
		return ""
	}
	trimmed = strings.ReplaceAll(trimmed, "\\", "/")
	cleaned := path.Clean(strings.TrimPrefix(trimmed, "./"))
	cleaned = strings.TrimPrefix(cleaned, "/")
	if cleaned == "." {
		return ""
	}
	return cleaned
}

func isProposedDesignAnchor(a AnchorEvidenceInput) bool {
	return strings.EqualFold(strings.TrimSpace(a.EvidenceLevel), "proposed_design") ||
		strings.EqualFold(strings.TrimSpace(a.Scope), "proposed")
}

func mapKeysSorted(m map[string]bool) []string {
	if len(m) == 0 {
		return nil
	}
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
