package verifier

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"strings"

	"code-archdoc/pkg/doctype"
	"code-archdoc/pkg/repomap"
	"code-archdoc/pkg/sandbox"
)

const (
	// 五级证据等级常量（ADR-15 D-4 + ADR-16 D-5.1 新增 proposed_design）
	EvidenceLevelExactContract  = "exact_contract"
	EvidenceLevelTextMatch      = "text_match"
	EvidenceLevelFileExists     = "file_exists"
	EvidenceLevelProposedDesign = "proposed_design"
	EvidenceLevelUnverified     = "unverified"

	// SnippetHashAlgoV1 归一化片段哈希算法版本：统一 CRLF->LF，保留缩进与空行，取 sha256 前 16 位十六进制。
	SnippetHashAlgoV1 = "sha256_lf_v1"
)

// ModuleDigestSpec 描述供整仓汇总核验的模块摘要元数据（零 pkg/codeir 依赖）。
type ModuleDigestSpec struct {
	Subdirectory  string
	DocTypeSlug   string
	SlotID        string
	Source        string
	ContentSHA256 string
}

// ComputeSnippetHash 计算引用源码原文的归一化哈希（统一 CRLF->LF，保留缩进与空行）。
func ComputeSnippetHash(snippet string) string {
	norm := strings.ReplaceAll(snippet, "\r\n", "\n")
	sum := sha256.Sum256([]byte(norm))
	return "sha256:" + hex.EncodeToString(sum[:])[:16]
}

type protoContractIndex struct {
	diagFiles map[string]bool
	byKey     map[string]protoExactHit
}

type protoExactHit struct {
	filePath    string
	symbolKind  string
	fqSymbol    string
	lineStart   int
	lineEnd     int
	fingerprint string
}

func buildProtoContractIndex(rm *repomap.RepoMap) *protoContractIndex {
	idx := &protoContractIndex{
		diagFiles: make(map[string]bool),
		byKey:     make(map[string]protoExactHit),
	}
	if rm == nil {
		return idx
	}
	for _, d := range rm.ParseDiagnostics {
		fp := normalizeCleanRel(d.FilePath)
		if fp != "" {
			idx.diagFiles[fp] = true
		}
	}
	for _, pf := range rm.ProtoContracts {
		fp := normalizeCleanRel(pf.FilePath)
		if idx.diagFiles[fp] {
			continue
		}
		for _, svc := range pf.Services {
			hit := protoExactHit{
				filePath:    fp,
				symbolKind:  "proto_service",
				fqSymbol:    svc.FullName,
				lineStart:   svc.Span.LineStart,
				lineEnd:     svc.Span.LineEnd,
				fingerprint: svc.ContentFingerprint,
			}
			idx.byKey[svc.FullName] = hit
			idx.byKey[fp+"#"+svc.FullName] = hit
			idx.byKey[fp+"#"+svc.Name] = hit
			for _, rpc := range svc.RPCs {
				rpcFQ := svc.FullName + "/" + rpc.MethodName
				rpcHit := protoExactHit{
					filePath:    fp,
					symbolKind:  "proto_rpc",
					fqSymbol:    rpcFQ,
					lineStart:   rpc.Span.LineStart,
					lineEnd:     rpc.Span.LineEnd,
					fingerprint: rpc.ContentFingerprint,
				}
				idx.byKey[rpcFQ] = rpcHit
				idx.byKey[fp+"#"+rpcFQ] = rpcHit
				idx.byKey[fp+"#"+rpc.MethodName] = rpcHit
			}
		}
		for _, msg := range pf.Messages {
			hit := protoExactHit{
				filePath:    fp,
				symbolKind:  "proto_message",
				fqSymbol:    msg.FullName,
				lineStart:   msg.Span.LineStart,
				lineEnd:     msg.Span.LineEnd,
				fingerprint: msg.ContentFingerprint,
			}
			idx.byKey[msg.FullName] = hit
			idx.byKey[fp+"#"+msg.FullName] = hit
			idx.byKey[fp+"#"+msg.Name] = hit
		}
		for _, en := range pf.Enums {
			hit := protoExactHit{
				filePath:    fp,
				symbolKind:  "proto_enum",
				fqSymbol:    en.FullName,
				lineStart:   en.Span.LineStart,
				lineEnd:     en.Span.LineEnd,
				fingerprint: en.ContentFingerprint,
			}
			idx.byKey[en.FullName] = hit
			idx.byKey[fp+"#"+en.FullName] = hit
			idx.byKey[fp+"#"+en.Name] = hit
		}
	}
	return idx
}

func verifySectionWithRepoMap(
	input VerifyInput,
	sec SectionInput,
	codeCands []CitedAnchorCandidate,
	policy doctype.VerifyPolicy,
	declaredTerms map[string]bool,
) ([]EvidenceAnchor, []UnverifiedRef) {
	defaultSev := "warning"
	if policy.StrictSymbolCheck {
		defaultSev = "error"
	}

	protoIdx := buildProtoContractIndex(input.RepoMap)

	// 构建授权仓库白名单（scope="repo"）
	authRepoFiles := make(map[string]bool)
	for _, f := range input.AuthorizedRepoFiles {
		if nf := normalizeCleanRel(f); nf != "" {
			authRepoFiles[nf] = true
		}
	}
	if input.RepoMap != nil && input.RepoMap.CrossModuleBoundary != nil {
		for _, f := range input.RepoMap.CrossModuleBoundary.AuthorizedRepoFiles {
			if nf := normalizeCleanRel(f); nf != "" {
				authRepoFiles[nf] = true
			}
		}
	}

	// 构建范围已知文件索引
	knownScopeFiles := make(map[string]bool)
	if input.RepoMap != nil {
		for _, f := range input.RepoMap.Files {
			if nf := normalizeCleanRel(f.RelPath); nf != "" {
				knownScopeFiles[nf] = true
			}
		}
	}

	// 模块摘要索引（支持 symbol_kind="module_doc"）
	digestBySub := make(map[string]ModuleDigestSpec)
	for _, d := range input.ModuleDigestsV2 {
		if ns := normalizeCleanRel(d.Subdirectory); ns != "" {
			digestBySub[ns] = d
		}
	}

	// ADR-16 D-5.1：feature_design 拟新增契约白名单索引（仅在目标物理不存在时豁免；真实存在时优先转正）
	// 精确区分「整文件拟新增 (FQSymbol=="")」与「已有文件内指定符号拟新增 (file_path + fq_symbol)」，
	// 避免因某已有文件声明了一个拟新增符号而掩盖同文件内其他未声明的幻觉符号。
	isFeatureDesign := strings.TrimSpace(input.IntentKind) == "feature_design"
	proposedPaths := make(map[string]bool, len(input.ProposedItems))
	proposedWholeFiles := make(map[string]bool, len(input.ProposedItems))
	proposedFileSymbols := make(map[string]map[string]bool, len(input.ProposedItems))
	sectionProposedPaths := make(map[string]bool)
	if isFeatureDesign {
		for _, item := range input.ProposedItems {
			np := normalizeCleanRel(item.FilePath)
			sym := strings.TrimSpace(item.FQSymbol)
			if np == "" || isSensitiveEnvPath(np) {
				continue
			}
			proposedPaths[np] = true
			if sym == "" {
				proposedWholeFiles[np] = true
			} else {
				if proposedFileSymbols[np] == nil {
					proposedFileSymbols[np] = make(map[string]bool)
				}
				proposedFileSymbols[np][sym] = true
			}
		}
	}

	var anchors []EvidenceAnchor
	var unverified []UnverifiedRef
	seenAnchor := make(map[string]bool)
	seenIssue := make(map[string]bool)

	addAnchor := func(a EvidenceAnchor) {
		if a.AnchorKey == "" {
			a.AnchorKey = buildAnchorKey(a.Scope, a.FilePath, a.SymbolKind, a.FQSymbol)
		}
		if a.AnchorID == "" {
			a.AnchorID = hashShort(a.AnchorKey)
		}
		if !seenAnchor[a.AnchorKey] {
			seenAnchor[a.AnchorKey] = true
			anchors = append(anchors, a)
		}
	}
	addIssue := func(refKind, val, sev, reason, msg string) {
		key := refKind + "::" + val
		if seenIssue[key] {
			return
		}
		seenIssue[key] = true
		unverified = append(unverified, UnverifiedRef{
			SlotID:   sec.SlotID,
			RefKind:  refKind,
			Value:    val,
			Severity: sev,
			Reason:   reason,
			Message:  msg,
		})
	}

	// 1. 逐条核验模型输出的候选证据锚点
	for _, cand := range codeCands {
		scope := strings.TrimSpace(cand.Scope)
		symKind := strings.TrimSpace(cand.SymbolKind)
		fqSym := strings.TrimSpace(cand.FQSymbol)
		rawPath := strings.TrimSpace(cand.FilePath)

		// 1a. 模块摘要引用（module_doc）
		if symKind == "module_doc" {
			sub := normalizeCleanRel(fqSym)
			if sub == "" {
				sub = normalizeCleanRel(rawPath)
			}
			if d, ok := digestBySub[sub]; ok {
				addAnchor(EvidenceAnchor{
					Scope:              "module_doc",
					FilePath:           sub,
					SymbolKind:         "module_doc",
					FQSymbol:           sub,
					EvidenceLevel:      EvidenceLevelExactContract,
					ContentFingerprint: d.ContentSHA256,
					CommitSHA:          input.CommitSHA,
					Confidence:         "exact",
				})
			} else {
				targetMod := nonEmpty(fqSym, rawPath)
				addIssue("symbol", targetMod, "error", "module_doc_not_found", fmt.Sprintf("未找到子模块「%s」的已归档摘要", targetMod))
			}
			continue
		}

		// 1b. 路径安全与越权边界检查（SafeJoin + EvalSymlinks；feature_design 下同样硬阻断 path_escape 与 *.env*）
		if strings.Contains(rawPath, "..") || strings.HasPrefix(rawPath, "/") || strings.ContainsRune(rawPath, '\\') || strings.ContainsRune(rawPath, '\x00') {
			addIssue("file_path", rawPath, "error", "path_escape", fmt.Sprintf("路径 %q 包含非法目录穿越或越界符号链接", rawPath))
			continue
		}
		cleanPath := normalizeCleanRel(rawPath)
		if cleanPath == "" {
			if fqSym != "" {
				addIssue("symbol", fqSym, defaultSev, "missing_file_path", fmt.Sprintf("仅声明了符号 %q，未提供对应源码文件路径", fqSym))
			}
			continue
		}
		if isSensitiveEnvPath(cleanPath) {
			addIssue("file_path", cleanPath, "error", "path_escape", fmt.Sprintf("路径 %q 命中敏感环境文件保护规则，禁止引用", cleanPath))
			continue
		}

		// ADR-16 D-5.1：精确判断是否满足 feature_design 拟新增候选条件（仅当 scope != "repo"）：
		// - 物理文件尚未存在时：显式 scope=="proposed" 或命中任一 ProposedItems.file_path；
		// - 物理文件已存在但符号未命中时：仅当显式 scope=="proposed"、整文件拟新增，或精确命中 (cleanPath, fqSym) 对。
		isProposedForMissingFile := isFeatureDesign && scope != "repo" && (scope == "proposed" || proposedPaths[cleanPath])
		isProposedForExistingFileSymbol := isFeatureDesign && scope != "repo" && (scope == "proposed" || proposedWholeFiles[cleanPath] || (fqSym != "" && proposedFileSymbols[cleanPath][fqSym]))
		effectiveScope := scope
		if effectiveScope == "proposed" {
			// 先按真实代码路径核验：若文件/符号已真实落地，自动转正为真实证据（scope 归一化为空）
			effectiveScope = ""
		}

		// scope="repo" 必须命中授权白名单；若模型误将当前作用域内的真实文件标为 repo，则安全归一化为模块级引用
		baseRoot := input.ScopeRoot
		if effectiveScope == "repo" {
			if !authRepoFiles[cleanPath] {
				isWholeRepo := strings.TrimSpace(input.RepoRoot) != "" &&
					strings.TrimSpace(input.ScopeRoot) != "" &&
					filepath.Clean(input.ScopeRoot) == filepath.Clean(input.RepoRoot)
				inCurrentScope := false
				if !isWholeRepo || len(authRepoFiles) == 0 {
					if knownScopeFiles[cleanPath] {
						inCurrentScope = true
					} else if strings.TrimSpace(input.ScopeRoot) != "" {
						if _, exists, escaped := safeResolveRegularFileInRoot(input.ScopeRoot, cleanPath); exists && !escaped {
							inCurrentScope = true
						}
					}
				}
				if inCurrentScope {
					effectiveScope = ""
				} else {
					val := nonEmpty(fqSym, cleanPath)
					kind := "file_path"
					if fqSym != "" {
						kind = "symbol"
					}
					addIssue(kind, val, "error", "unauthorized_repo_scope", fmt.Sprintf("跨模块路径 %q 不在当前模块授权白名单内", cleanPath))
					continue
				}
			} else if strings.TrimSpace(input.RepoRoot) != "" {
				baseRoot = input.RepoRoot
			}
		}

		emitProposedAnchor := func() {
			sectionProposedPaths[cleanPath] = true
			addAnchor(EvidenceAnchor{
				Scope:         "proposed",
				FilePath:      cleanPath,
				SymbolKind:    nonEmpty(symKind, "file"),
				FQSymbol:      fqSym,
				EvidenceLevel: EvidenceLevelProposedDesign,
				CommitSHA:     input.CommitSHA,
				LineStart:     cand.LineStart,
				LineEnd:       cand.LineEnd,
				Confidence:    "exact",
			})
		}

		// 若有物理根目录，执行 SafeJoin + EvalSymlinks 验证真实存在且无符号链接逃逸
		var fileLines []string
		fileReadable := false
		if strings.TrimSpace(baseRoot) != "" {
			realFile, exists, escaped := safeResolveRegularFileInRoot(baseRoot, cleanPath)
			if escaped {
				addIssue("file_path", cleanPath, "error", "path_escape", fmt.Sprintf("路径 %q 包含非法目录穿越或越界符号链接", cleanPath))
				continue
			}
			if !exists {
				if isProposedForMissingFile {
					emitProposedAnchor()
					continue
				}
				val := nonEmpty(fqSym, cleanPath)
				kind := "file_path"
				if fqSym != "" {
					kind = "symbol"
				}
				sev := defaultSev
				if effectiveScope == "repo" {
					sev = "error"
				}
				addIssue(kind, val, sev, "file_not_found", fmt.Sprintf("当前代码快照中未找到文件 %q", cleanPath))
				continue
			}
			rawBytes, readErr := os.ReadFile(realFile)
			if readErr == nil {
				fileReadable = true
				normContent := strings.ReplaceAll(string(rawBytes), "\r\n", "\n")
				fileLines = strings.Split(normContent, "\n")
			}
		} else {
			// 无物理目录时回退到 RepoMap 文件清单核查
			if effectiveScope != "repo" && !knownScopeFiles[cleanPath] {
				if isProposedForMissingFile {
					emitProposedAnchor()
					continue
				}
				addIssue("file_path", cleanPath, defaultSev, "file_not_found", fmt.Sprintf("当前代码快照中未找到文件 %q", cleanPath))
				continue
			}
		}

		// 1c. Level 1: 精确 Proto 契约核查（解析有诊断时严禁报 exact_contract；代码已落地时优先自动转正）
		if fqSym != "" && !protoIdx.diagFiles[cleanPath] {
			if hit, ok := lookupProtoExact(protoIdx, cleanPath, fqSym); ok {
				snippetHash := ""
				snippetAlgo := ""
				if fileReadable && hit.lineStart >= 1 && hit.lineEnd >= hit.lineStart && hit.lineEnd <= len(fileLines) {
					snippetHash = ComputeSnippetHash(strings.Join(fileLines[hit.lineStart-1:hit.lineEnd], "\n"))
					snippetAlgo = SnippetHashAlgoV1
				}
				addAnchor(EvidenceAnchor{
					Scope:              effectiveScope,
					FilePath:           cleanPath,
					SymbolKind:         hit.symbolKind,
					FQSymbol:           hit.fqSymbol,
					EvidenceLevel:      EvidenceLevelExactContract,
					SnippetHash:        snippetHash,
					SnippetHashAlgo:    snippetAlgo,
					ContentFingerprint: hit.fingerprint,
					CommitSHA:          input.CommitSHA,
					LineStart:          hit.lineStart,
					LineEnd:            hit.lineEnd,
					Confidence:         "exact",
				})
				continue
			}
		}

		// 1d. Level 3: 纯文件级引用（无符号；文件真实存在即自动转正为 file_exists）
		if fqSym == "" {
			addAnchor(EvidenceAnchor{
				Scope:         effectiveScope,
				FilePath:      cleanPath,
				SymbolKind:    "file",
				FQSymbol:      "",
				EvidenceLevel: EvidenceLevelFileExists,
				CommitSHA:     input.CommitSHA,
				LineStart:     cand.LineStart,
				LineEnd:       cand.LineEnd,
				Confidence:    "exact",
			})
			continue
		}

		// 1e. Level 2: 文本命中核查（含显式行区间或唯一命中检索；文件已存在但拟新增符号尚未落地时，仍允许保留 proposed_design）
		if fileReadable {
			matchedStart, matchedEnd, snippet, reason := matchTextEvidenceInLines(fileLines, fqSym, cand.LineStart, cand.LineEnd)
			if reason == "" {
				addAnchor(EvidenceAnchor{
					Scope:           effectiveScope,
					FilePath:        cleanPath,
					SymbolKind:      nonEmpty(symKind, "symbol"),
					FQSymbol:        fqSym,
					EvidenceLevel:   EvidenceLevelTextMatch,
					SnippetHash:     ComputeSnippetHash(snippet),
					SnippetHashAlgo: SnippetHashAlgoV1,
					CommitSHA:       input.CommitSHA,
					LineStart:       matchedStart,
					LineEnd:         matchedEnd,
					Confidence:      "heuristic",
				})
				continue
			}
			if isProposedForExistingFileSymbol {
				emitProposedAnchor()
				continue
			}
			// 明确原因未通过 -> unverified（若命中 DeclaredTerms 降级 warning）
			if declaredTerms != nil && declaredTerms[fqSym] {
				addIssue("external_term", fqSym, "warning", "declared_external_term", fmt.Sprintf("命中参考文档声明的外部领域术语 %q（非本仓定义）", fqSym))
			} else {
				var msg string
				switch reason {
				case "empty_file":
					msg = fmt.Sprintf("文件 %q 内容为空，无法验证符号 %q", cleanPath, fqSym)
				case "line_range_out_of_bounds":
					endLN := cand.LineEnd
					if endLN <= 0 {
						endLN = cand.LineStart
					}
					msg = fmt.Sprintf("声明的行区间 L%d-L%d 超出文件 %q 实际行数（共 %d 行）", cand.LineStart, endLN, cleanPath, len(fileLines))
				case "text_not_found_in_range":
					endLN := cand.LineEnd
					if endLN <= 0 {
						endLN = cand.LineStart
					}
					msg = fmt.Sprintf("文件 %q 第 L%d-L%d 行内未找到符号 %q", cleanPath, cand.LineStart, endLN, fqSym)
				case "ambiguous_multiple_matches":
					msg = fmt.Sprintf("文件 %q 中存在多处 %q 匹配，请补充精确行号区间", cleanPath, fqSym)
				default:
					msg = fmt.Sprintf("文件 %q 中未找到符号 %q", cleanPath, fqSym)
				}
				addIssue("symbol", fqSym, defaultSev, reason, msg)
			}
			continue
		}

		// 无物理内容可读且非精确契约 -> proposed_design 豁免或 unverified
		if isProposedForExistingFileSymbol {
			emitProposedAnchor()
			continue
		}
		if declaredTerms != nil && declaredTerms[fqSym] {
			addIssue("external_term", fqSym, "warning", "declared_external_term", fmt.Sprintf("命中参考文档声明的外部领域术语 %q（非本仓定义）", fqSym))
		} else {
			addIssue("symbol", fqSym, defaultSev, "text_not_found", fmt.Sprintf("文件 %q 中未找到符号 %q", cleanPath, fqSym))
		}
	}

	// 2. 正文内联反引号文件路径扫描（真实存在优先转正；feature_design 下未落地且命中 ProposedItems / 邻近 [拟新增]/[PROPOSED] 标记归入 proposed_design）
	cleanedMD := reFencedBlock.ReplaceAllString(sec.Markdown, "")
	for _, loc := range reInlineCode.FindAllStringSubmatchIndex(cleanedMD, -1) {
		if len(loc) < 4 {
			continue
		}
		matchStart, matchEnd := loc[0], loc[1]
		tok := strings.TrimSpace(cleanedMD[loc[2]:loc[3]])
		if tok == "" || strings.ContainsAny(tok, " \t") ||
			strings.HasPrefix(tok, "http://") || strings.HasPrefix(tok, "https://") ||
			strings.HasPrefix(tok, "-") || strings.HasPrefix(tok, "/") ||
			strings.HasPrefix(tok, "[REDACTED") || strings.HasPrefix(tok, "${") ||
			strings.Contains(tok, "://") {
			continue
		}
		normPath := strings.TrimPrefix(tok, "./")
		if pOnly, hasLine := splitPathLineSuffix(normPath); hasLine {
			normPath = pOnly
		}
		if reKnownFilePath.MatchString(normPath) {
			if strings.Contains(normPath, "..") || strings.HasPrefix(normPath, "/") || strings.ContainsRune(normPath, '\\') || isSensitiveEnvPath(normPath) {
				addIssue("file_path", normPath, "error", "path_escape", fmt.Sprintf("路径 %q 包含非法目录穿越或敏感环境文件", normPath))
				continue
			}
			cleanInline := normalizeCleanRel(normPath)
			if knownScopeFiles[cleanInline] {
				addAnchor(EvidenceAnchor{
					FilePath:      cleanInline,
					SymbolKind:    "file",
					EvidenceLevel: EvidenceLevelFileExists,
					CommitSHA:     input.CommitSHA,
					Confidence:    "exact",
				})
				continue
			}
			if authRepoFiles[cleanInline] {
				addAnchor(EvidenceAnchor{
					Scope:         "repo",
					FilePath:      cleanInline,
					SymbolKind:    "file",
					EvidenceLevel: EvidenceLevelFileExists,
					CommitSHA:     input.CommitSHA,
					Confidence:    "exact",
				})
				continue
			}
			if strings.TrimSpace(input.ScopeRoot) != "" {
				if _, exists, escaped := safeResolveRegularFileInRoot(input.ScopeRoot, cleanInline); escaped {
					addIssue("file_path", cleanInline, "error", "path_escape", fmt.Sprintf("路径 %q 包含非法目录穿越或越界符号链接", cleanInline))
					continue
				} else if exists {
					addAnchor(EvidenceAnchor{
						FilePath:      cleanInline,
						SymbolKind:    "file",
						EvidenceLevel: EvidenceLevelFileExists,
						CommitSHA:     input.CommitSHA,
						Confidence:    "exact",
					})
					continue
				}
			}
			// 物理文件尚未存在：若为 feature_design 且命中 ProposedItems / 本章 proposed_design / 前后 24 字符 [拟新增]/[PROPOSED] 标记 -> 豁免
			if isFeatureDesign && (proposedPaths[cleanInline] || sectionProposedPaths[cleanInline] || hasAdjacentProposedTag(cleanedMD, matchStart, matchEnd, 24)) {
				sectionProposedPaths[cleanInline] = true
				addAnchor(EvidenceAnchor{
					Scope:         "proposed",
					FilePath:      cleanInline,
					SymbolKind:    "file",
					EvidenceLevel: EvidenceLevelProposedDesign,
					CommitSHA:     input.CommitSHA,
					Confidence:    "exact",
				})
				continue
			}
			addIssue("file_path", cleanInline, defaultSev, "file_not_found", fmt.Sprintf("当前代码快照中未找到文件 %q", cleanInline))
			continue
		}
		if reCamelClass.MatchString(tok) && !commonTechTerms[tok] && hasAtLeastTwoUpperHumps(tok) {
			if declaredTerms != nil && declaredTerms[tok] {
				addIssue("external_term", tok, "warning", "declared_external_term", fmt.Sprintf("命中参考文档声明的外部领域术语 %q（非本仓定义）", tok))
			}
		}
	}

	return anchors, unverified
}

func isSensitiveEnvPath(p string) bool {
	for _, seg := range strings.Split(strings.ToLower(strings.TrimSpace(p)), "/") {
		if seg == ".env" || strings.HasPrefix(seg, ".env.") || strings.HasSuffix(seg, ".env") || strings.Contains(seg, ".env.") {
			return true
		}
	}
	return false
}

// hasAdjacentProposedTag 检查反引号路径前后 maxRunes 个字符内是否紧邻 [拟新增] 或 [PROPOSED]（不区分大小写）。
func hasAdjacentProposedTag(text string, matchStart, matchEnd, maxRunes int) bool {
	before := tailRunes(text[:matchStart], maxRunes)
	after := headRunes(text[matchEnd:], maxRunes)
	window := strings.ToLower(before + " " + after)
	return strings.Contains(window, "[拟新增]") || strings.Contains(window, "[proposed]")
}

func tailRunes(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[len(r)-n:])
}

func headRunes(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n])
}

func lookupProtoExact(idx *protoContractIndex, cleanPath, fqSym string) (protoExactHit, bool) {
	if idx == nil {
		return protoExactHit{}, false
	}
	if hit, ok := idx.byKey[cleanPath+"#"+fqSym]; ok {
		return hit, true
	}
	if hit, ok := idx.byKey[fqSym]; ok && hit.filePath == cleanPath {
		return hit, true
	}
	return protoExactHit{}, false
}

// matchTextEvidenceInLines 在文件行切片中校验引用文本：
// - 提供显式 1-based 闭区间 [lineStart..lineEnd] 时：验证范围合法且范围内包含全名（或唯一短名）；
// - 未提供行区间时：优先全文件查找全名，仅当全文件唯一命中（count==1）时通过；多处命中返回 ambiguous_multiple_matches，绝不自动取首个命中。
func matchTextEvidenceInLines(lines []string, fqSym string, lineStart, lineEnd int) (int, int, string, string) {
	if len(lines) == 0 {
		return 0, 0, "", "empty_file"
	}

	if lineStart > 0 {
		if lineEnd <= 0 {
			lineEnd = lineStart
		}
		if lineStart > lineEnd || lineStart > len(lines) || lineEnd > len(lines) {
			return 0, 0, "", "line_range_out_of_bounds"
		}
		snippet := strings.Join(lines[lineStart-1:lineEnd], "\n")
		for _, cand := range buildSymbolMatchCandidates(fqSym) {
			if containsIdentifierToken(snippet, cand) {
				return lineStart, lineEnd, snippet, ""
			}
		}
		return 0, 0, "", "text_not_found_in_range"
	}

	// 全文件检索：按「全名 -> 逐级后缀（如 Class::Method）-> 短名」顺序匹配；仅当命中数严格为 1 时判为唯一命中
	for _, cand := range buildSymbolMatchCandidates(fqSym) {
		if hits := findSymbolMatchingLines(lines, cand); len(hits) == 1 {
			ln := hits[0]
			return ln, ln, lines[ln-1], ""
		} else if len(hits) > 1 {
			return 0, 0, "", "ambiguous_multiple_matches"
		}
	}
	return 0, 0, "", "text_not_found"
}

func buildSymbolMatchCandidates(fqSym string) []string {
	s := strings.TrimSpace(fqSym)
	if s == "" {
		return nil
	}
	seen := make(map[string]bool)
	var out []string
	add := func(tok string) {
		tok = strings.TrimSpace(tok)
		if tok != "" && !seen[tok] {
			seen[tok] = true
			out = append(out, tok)
		}
	}
	add(s)
	// 对 C++/Rust 等 :: 命名空间限定符逐级剥离前缀（如 order::OrderService::Pay -> OrderService::Pay -> Pay）
	if strings.Contains(s, "::") {
		parts := strings.Split(s, "::")
		for i := 1; i < len(parts); i++ {
			add(strings.Join(parts[i:], "::"))
		}
	}
	add(extractShortSymbolName(s))
	return out
}

func isIdentChar(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9') || b == '_'
}

func containsIdentifierToken(line, token string) bool {
	if token == "" {
		return false
	}
	offset := 0
	for {
		idx := strings.Index(line[offset:], token)
		if idx < 0 {
			return false
		}
		start := offset + idx
		end := start + len(token)
		leftOK := start == 0 || !isIdentChar(line[start-1])
		rightOK := end == len(line) || !isIdentChar(line[end])
		if leftOK && rightOK {
			return true
		}
		offset = start + 1
		if offset >= len(line) {
			return false
		}
	}
}

func findSymbolMatchingLines(lines []string, token string) []int {
	if token == "" {
		return nil
	}
	var hits []int
	for idx, line := range lines {
		// 跳过纯注释行：注释不单独证明定义存在（ADR-15 D-4）
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "//") || strings.HasPrefix(trimmed, "#") || strings.HasPrefix(trimmed, "*") || strings.HasPrefix(trimmed, "/*") {
			continue
		}
		if containsIdentifierToken(line, token) {
			hits = append(hits, idx+1)
		}
	}
	return hits
}

func extractShortSymbolName(fq string) string {
	s := strings.TrimSpace(fq)
	for _, sep := range []string{"::", "/", "."} {
		if idx := strings.LastIndex(s, sep); idx >= 0 && idx+len(sep) < len(s) {
			s = s[idx+len(sep):]
		}
	}
	return s
}

func normalizeCleanRel(p string) string {
	s := strings.ReplaceAll(strings.TrimSpace(p), "\\", "/")
	s = strings.TrimPrefix(path.Clean(s), "./")
	s = strings.TrimPrefix(s, "/")
	if s == "" || s == "." || strings.HasPrefix(s, "..") {
		return ""
	}
	return s
}

func buildAnchorKey(scope, filePath, symKind, fqSym string) string {
	if scope != "" {
		return fmt.Sprintf("%s:%s#%s:%s", scope, filePath, symKind, fqSym)
	}
	return fmt.Sprintf("%s#%s:%s", filePath, symKind, fqSym)
}

func nonEmpty(a, b string) string {
	if strings.TrimSpace(a) != "" {
		return a
	}
	return b
}

// safeResolveRegularFileInRoot 在 baseRoot 内经 SafeJoin + EvalSymlinks 核验普通文件，阻断目录穿越与符号链接逃逸。
func safeResolveRegularFileInRoot(baseRoot, cleanPath string) (realFile string, exists bool, escaped bool) {
	safeAbs, joinErr := sandbox.SafeJoin(baseRoot, cleanPath)
	if joinErr != nil {
		return "", false, true
	}
	realRoot, rootErr := filepath.EvalSymlinks(baseRoot)
	realTarget, fileErr := filepath.EvalSymlinks(safeAbs)
	if rootErr != nil || fileErr != nil {
		return "", false, false
	}
	relCheck, relErr := filepath.Rel(realRoot, realTarget)
	if relErr != nil || relCheck == ".." || strings.HasPrefix(relCheck, ".."+string(filepath.Separator)) || filepath.IsAbs(relCheck) {
		return "", false, true
	}
	st, stErr := os.Stat(realTarget)
	if stErr != nil || st.IsDir() {
		return "", false, false
	}
	return realTarget, true, false
}
