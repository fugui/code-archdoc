package verifier

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strconv"
	"strings"

	"code-archdoc/pkg/refdoc"
)

// RefDocSpec 描述供 Verifier 对齐的参考文档元数据与目录快照（ADR-10）。
type RefDocSpec struct {
	DocID         uint
	Title         string
	VersionNo     int
	ScopeLevel    string
	TOC           []refdoc.HeadingNode
	DeclaredTerms []string
}

// RefDocCitation 规范化架构参考文档溯源锚点（独立存入 SectionEvidence.RefCitationsJSON）。
type RefDocCitation struct {
	CitationKey  string `json:"citation_key"`
	DocID        uint   `json:"doc_id"`
	VersionNo    int    `json:"version_no"`
	SectionID    string `json:"section_id,omitempty"`
	SectionTitle string `json:"section_title,omitempty"`
	DocTitle     string `json:"doc_title"`
	ScopeLevel   string `json:"scope_level"`
	Stale        bool   `json:"stale"`
}

// CitedAnchorCandidate 模型输出的候选证据引用（ADR-15 D-4 支持可选 1-based 闭区间行号）。
type CitedAnchorCandidate struct {
	Scope      string `json:"scope,omitempty"` // "" (默认 module) | "repo" | "ref_doc"
	FilePath   string `json:"file_path"`
	SymbolKind string `json:"symbol_kind,omitempty"`
	FQSymbol   string `json:"fq_symbol,omitempty"`
	LineStart  int    `json:"line_start,omitempty"`
	LineEnd    int    `json:"line_end,omitempty"`
	Reason     string `json:"reason,omitempty"`
}

// EvidenceAnchor 规范化跨提交稳定证据锚点（对齐 ADR-03 §2.1、ADR-04 D-3 与 ADR-15 D-4 四级证据）。
type EvidenceAnchor struct {
	AnchorID           string `json:"anchor_id"`
	AnchorKey          string `json:"anchor_key"`
	Scope              string `json:"scope,omitempty"` // "" (默认 module) | "repo" | "module_doc"
	FilePath           string `json:"file_path"`
	SymbolKind         string `json:"symbol_kind"`
	FQSymbol           string `json:"fq_symbol"`
	EvidenceLevel      string `json:"evidence_level,omitempty"`    // exact_contract | text_match | file_exists | unverified
	SnippetHash        string `json:"snippet_hash,omitempty"`      // 归一化原文片段哈希
	SnippetHashAlgo    string `json:"snippet_hash_algo,omitempty"` // sha256_lf_v1
	ContentFingerprint string `json:"content_fingerprint"`
	CommitSHA          string `json:"commit_sha"`
	LineStart          int    `json:"line_start"`
	LineEnd            int    `json:"line_end"`
	Confidence         string `json:"confidence"` // exact | heuristic
	Reason             string `json:"reason,omitempty"`
}

func hashShort(s string) string {
	sum := sha256.Sum256([]byte(s))
	return "sha256:" + hex.EncodeToString(sum[:])[:16]
}

// AlignRefDocCandidates 对齐 scope=="ref_doc" / symbol_kind=="ref_doc" 的候选引用（ADR-10 §3.3.4）：
// - 命中 ActiveRefDocs 且 section_id 合法（或为空）-> RefDocCitation(stale=false)
// - 仅命中 HistoricalRefDocs -> RefDocCitation(stale=true) + warning（永不阻断审批）
// - 均未命中 -> UnverifiedRef(ref_kind="ref_doc", severity="error") 阻断 can_approve
func AlignRefDocCandidates(
	activeDocs []RefDocSpec,
	historicalDocs []RefDocSpec,
	slotID string,
	candidates []CitedAnchorCandidate,
) ([]RefDocCitation, []UnverifiedRef) {
	if len(candidates) == 0 {
		return nil, nil
	}

	activeByID := make(map[uint]RefDocSpec, len(activeDocs))
	for _, d := range activeDocs {
		if d.DocID > 0 {
			activeByID[d.DocID] = d
		}
	}
	histByID := make(map[uint]RefDocSpec, len(historicalDocs))
	for _, d := range historicalDocs {
		if d.DocID > 0 {
			histByID[d.DocID] = d
		}
	}

	var citations []RefDocCitation
	var unverified []UnverifiedRef
	seenKey := make(map[string]bool)

	for _, c := range candidates {
		docID, secFromPath := parseRefDocCandidateTarget(c.FilePath)
		secID := secFromPath
		if secID == "" {
			secID = strings.TrimSpace(c.FQSymbol)
		}

		rawVal := strings.TrimSpace(c.FilePath)
		if secFromPath == "" && secID != "" {
			rawVal = rawVal + "#" + secID
		}
		if docID == 0 {
			unverified = append(unverified, UnverifiedRef{
				SlotID:   slotID,
				RefKind:  "ref_doc",
				Value:    rawVal,
				Severity: "error",
				Reason:   "ref_doc_invalid_format",
				Message:  "参考文档引用格式非法（应为 ref_doc:<id>@v<ver>）",
			})
			continue
		}

		if doc, ok := activeByID[docID]; ok {
			resolvedID, secTitle, secValid := resolveRefDocSection(doc.TOC, secID)
			if !secValid {
				// 文档 ID 合法有效但章节 ID 未精确命中时，降级保留整篇文档级引用并输出 warning（不阻断审批）
				citKey := buildRefDocCitationKey(doc.DocID, doc.VersionNo, "")
				if !seenKey[citKey] {
					seenKey[citKey] = true
					citations = append(citations, RefDocCitation{
						CitationKey: citKey,
						DocID:       doc.DocID,
						VersionNo:   doc.VersionNo,
						DocTitle:    doc.Title,
						ScopeLevel:  doc.ScopeLevel,
						Stale:       false,
					})
				}
				unverified = append(unverified, UnverifiedRef{
					SlotID:   slotID,
					RefKind:  "ref_doc",
					Value:    fmt.Sprintf("ref_doc:%d@v%d#%s", doc.DocID, doc.VersionNo, secID),
					Severity: "warning",
					Reason:   "ref_doc_section_fallback",
					Message:  fmt.Sprintf("参考文档「%s」中未找到精确章节 %q，已自动降级为整篇文档引用", doc.Title, secID),
				})
				continue
			}
			citKey := buildRefDocCitationKey(doc.DocID, doc.VersionNo, resolvedID)
			if !seenKey[citKey] {
				seenKey[citKey] = true
				citations = append(citations, RefDocCitation{
					CitationKey:  citKey,
					DocID:        doc.DocID,
					VersionNo:    doc.VersionNo,
					SectionID:    resolvedID,
					SectionTitle: secTitle,
					DocTitle:     doc.Title,
					ScopeLevel:   doc.ScopeLevel,
					Stale:        false,
				})
			}
			continue
		}

		if hDoc, ok := histByID[docID]; ok {
			resolvedID := secID
			secTitle := ""
			if secID != "" {
				if rid, t, valid := resolveRefDocSection(hDoc.TOC, secID); valid {
					resolvedID = rid
					secTitle = t
				} else {
					resolvedID = ""
				}
			}
			citKey := buildRefDocCitationKey(hDoc.DocID, hDoc.VersionNo, resolvedID)
			if !seenKey[citKey] {
				seenKey[citKey] = true
				citations = append(citations, RefDocCitation{
					CitationKey:  citKey,
					DocID:        hDoc.DocID,
					VersionNo:    hDoc.VersionNo,
					SectionID:    resolvedID,
					SectionTitle: secTitle,
					DocTitle:     hDoc.Title,
					ScopeLevel:   hDoc.ScopeLevel,
					Stale:        true,
				})
			}
			unverified = append(unverified, UnverifiedRef{
				SlotID:   slotID,
				RefKind:  "ref_doc",
				Value:    citKey,
				Severity: "warning",
				Reason:   "ref_doc_stale",
				Message:  fmt.Sprintf("参考文档「%s」已解绑或为历史版本，仅作提示不阻断发布", hDoc.Title),
			})
			continue
		}

		unverified = append(unverified, UnverifiedRef{
			SlotID:   slotID,
			RefKind:  "ref_doc",
			Value:    rawVal,
			Severity: "error",
			Reason:   "ref_doc_not_bound",
			Message:  fmt.Sprintf("参考文档 %q 未绑定或不存在于当前任务快照中", rawVal),
		})
	}
	return citations, unverified
}

func parseRefDocCandidateTarget(raw string) (uint, string) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return 0, ""
	}
	sec := ""
	if hashIdx := strings.IndexByte(s, '#'); hashIdx >= 0 {
		sec = strings.TrimSpace(s[hashIdx+1:])
		s = s[:hashIdx]
	}
	if atIdx := strings.IndexByte(s, '@'); atIdx >= 0 {
		s = s[:atIdx]
	}
	s = strings.TrimPrefix(s, "ref_doc:")
	v, err := strconv.ParseUint(strings.TrimSpace(s), 10, 64)
	if err != nil || v == 0 {
		return 0, sec
	}
	return uint(v), sec
}

func resolveRefDocSection(toc []refdoc.HeadingNode, secID string) (string, string, bool) {
	target := strings.TrimSpace(secID)
	if target == "" {
		return "", "", true
	}
	for _, n := range toc {
		if n.SectionID == target {
			return n.SectionID, n.Title, true
		}
	}
	normTarget := strings.TrimSpace(strings.TrimLeft(target, "#"))
	if normTarget != "" {
		for _, n := range toc {
			normTitle := strings.TrimSpace(strings.TrimLeft(n.Title, "#"))
			if normTitle != "" && strings.EqualFold(normTitle, normTarget) {
				return n.SectionID, n.Title, true
			}
		}
	}
	return "", "", false
}

func buildRefDocCitationKey(docID uint, versionNo int, secID string) string {
	if secID == "" {
		return fmt.Sprintf("ref_doc:%d@v%d", docID, versionNo)
	}
	return fmt.Sprintf("ref_doc:%d@v%d#%s", docID, versionNo, secID)
}
