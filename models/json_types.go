package models

// 1. RepoSnapshot.StatsJSON
type SnapshotStats struct {
	LanguageBytes      map[string]int64 `json:"language_bytes"`
	LanguageFiles      map[string]int   `json:"language_files"`
	NoiseSkippedByRule map[string]int   `json:"noise_skipped_by_rule"` // third_party | generated | binary | archdocignore
	ParseDiagnostics   int              `json:"parse_diagnostics"`
	ExtractDurationMs  int64            `json:"extract_duration_ms"`
	DegradedReason     string           `json:"degraded_reason,omitempty"` // ADR-04 §4.3 超大仓降级原因
}

// 2. CodeIRFacet.SummaryJSON (< 512B 顶层轻量统计)
type FacetSummary struct {
	FacetName       string         `json:"facet_name"`
	ExactCount      int            `json:"exact_count"`
	HeuristicCount  int            `json:"heuristic_count"`
	RedactedSecrets int            `json:"redacted_secrets,omitempty"`
	ExtraCounts     map[string]int `json:"extra_counts,omitempty"`
}

// 3. GenTask.BudgetAdviceJSON (预算熔断结构化建议，SC-09 & ADR-04 D-5)
type BudgetAdvice struct {
	EstimatedTokens  int                   `json:"estimated_tokens"`
	MaxTokensPerTask int                   `json:"max_tokens_per_task"`
	EffectiveFiles   int                   `json:"effective_files"`
	MaxFilesPerTask  int                   `json:"max_files_per_task"`
	TopDirectories   []BudgetDirectoryItem `json:"top_directories"`
	TopDocTypes      []BudgetDocTypeItem   `json:"top_doc_types"`
	ModuleBreakdown  []BudgetModuleItem    `json:"module_breakdown,omitempty"`
	Suggestions      []string              `json:"suggestions"`
}

type BudgetModuleItem struct {
	Subdirectory    string `json:"subdirectory"`
	EstimatedTokens int    `json:"estimated_tokens"`
	EffectiveFiles  int    `json:"effective_files"`
}

type BudgetDirectoryItem struct {
	Path            string `json:"path"`
	EstimatedTokens int    `json:"estimated_tokens"`
	FileCount       int    `json:"file_count"`
}

type BudgetDocTypeItem struct {
	Slug            string `json:"slug"`
	EstimatedTokens int    `json:"estimated_tokens"`
}

// 4. GenSlotTask.CitedAnchorsJSON (模型输出的候选证据引用，供 Verifier 对齐)
type CitedAnchorCandidate struct {
	FilePath   string `json:"file_path"`
	SymbolKind string `json:"symbol_kind,omitempty"`
	FQSymbol   string `json:"fq_symbol,omitempty"`
	Scope      string `json:"scope,omitempty"` // "" | "module" | "repo" | "ref_doc"
	LineStart  int    `json:"line_start,omitempty"`
	LineEnd    int    `json:"line_end,omitempty"`
	Reason     string `json:"reason,omitempty"`
}

// 5. DocumentRevision.SectionsJSON (有序章节快照数组)
type DocumentSectionSnapshot struct {
	SlotID           string `json:"slot_id"`
	SectionOrder     int    `json:"section_order"`
	Title            string `json:"title"`
	Ownership        string `json:"ownership"` // auto | hybrid | locked
	IsOrphan         bool   `json:"is_orphan"`
	ManuallyEdited   bool   `json:"manually_edited"`
	NeedsDriftReview bool   `json:"needs_drift_review"`
	Markdown         string `json:"markdown"`
	ContentSHA256    string `json:"content_sha256"`
}

// 6. DocumentRevision.VerifierReportJSON & ChatMessage.VerifierPreviewJSON (四重门禁报告，SC-04)
type VerifierReport struct {
	Passed               bool            `json:"passed"`
	CanApprove           bool            `json:"can_approve"`
	BlockerCount         int             `json:"blocker_count"`
	ErrorCount           int             `json:"error_count"`
	WarningCount         int             `json:"warning_count"`
	SlotCoverageRate     float64         `json:"slot_coverage_rate"`
	MissingRequiredSlots []string        `json:"missing_required_slots"`
	UnverifiedRefs       []UnverifiedRef `json:"unverified_refs"`
	MermaidIssues        []MermaidIssue  `json:"mermaid_issues"`
	SecretFindings       []SecretFinding `json:"secret_findings"`
}

type UnverifiedRef struct {
	SlotID   string `json:"slot_id"`
	RefKind  string `json:"ref_kind"` // file_path | symbol | route | table | config_key | ref_doc | external_term
	Value    string `json:"value"`
	Severity string `json:"severity"` // warning | error
}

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

type SecretFinding struct {
	SlotID      string `json:"slot_id"`
	RuleID      string `json:"rule_id"`      // key_blacklist | pem_private_key | token_prefix | high_entropy
	MatchedMask string `json:"matched_mask"` // 仅记录脱敏片段，严禁落库明文
	LineOffset  int    `json:"line_offset"`
	Severity    string `json:"severity"` // 固定 "blocker"
}

// 7. SectionEvidence.VerifierSummaryJSON
type SectionVerifierSummary struct {
	UnverifiedCount int  `json:"unverified_count"`
	MermaidErrors   int  `json:"mermaid_errors"`
	MermaidWarnings int  `json:"mermaid_warnings"`
	SecretBlockers  int  `json:"secret_blockers"`
	HasBlocker      bool `json:"has_blocker"`
}

// 8. SectionEvidence.EvidencesJSON (对齐 ADR-03 §2.1、ADR-04 §5.3 与 ADR-15 D-4 四级证据)
type EvidenceAnchor struct {
	AnchorID           string `json:"anchor_id"`
	AnchorKey          string `json:"anchor_key"`
	FilePath           string `json:"file_path"`
	SymbolKind         string `json:"symbol_kind"`
	FQSymbol           string `json:"fq_symbol"`
	Scope              string `json:"scope,omitempty"` // "" | "module" | "repo" | "module_doc"
	EvidenceLevel      string `json:"evidence_level,omitempty"`
	SnippetHash        string `json:"snippet_hash,omitempty"`
	SnippetHashAlgo    string `json:"snippet_hash_algo,omitempty"`
	ContentFingerprint string `json:"content_fingerprint"`
	CommitSHA          string `json:"commit_sha"`
	LineStart          int    `json:"line_start"`
	LineEnd            int    `json:"line_end"`
	Confidence         string `json:"confidence"` // exact | heuristic
	Reason             string `json:"reason,omitempty"`
}

// 9. DocumentDrift.AffectedSlotsJSON (双维章节级漂移明细，SC-08 / SC-11)
type AffectedSlotDrift struct {
	SlotID         string   `json:"slot_id"`
	SlotTitle      string   `json:"slot_title"`
	Ownership      string   `json:"ownership"`
	Reason         string   `json:"reason"`
	ChangeKind     string   `json:"change_kind"` // added | modified | removed
	ChangedSymbols []string `json:"changed_symbols,omitempty"`
	ChangedFiles   []string `json:"changed_files,omitempty"`
}

// 10. DocTypeRevision.SlotsSnapshotJSON (对齐 ADR-15 DocType 蓝图 v2)
type SlotDefinition struct {
	SlotID             string   `json:"slot_id"`
	Title              string   `json:"title"`
	Ownership          string   `json:"ownership"` // auto | hybrid | locked
	Required           bool     `json:"required"`
	MinChars           int      `json:"min_chars"`
	Instruction        string   `json:"instruction,omitempty"`
	AcceptanceCriteria []string `json:"acceptance_criteria,omitempty"`
	FocusGlobs         []string `json:"focus_globs,omitempty"`
	IRFacets           []string `json:"ir_facets,omitempty"`
	TokenBudget        int      `json:"token_budget,omitempty"`
	InstructionHint    string   `json:"instruction_hint,omitempty"`
	EnableSourceTools  bool     `json:"enable_source_tools,omitempty"`
	MaxToolRounds      int      `json:"max_tool_rounds,omitempty"`
}

// 13. HeadingNode 对应 ReferenceDoc.TOCJSON（ADR-10）
type HeadingNode struct {
	SectionID string `json:"section_id"`
	Title     string `json:"title"`
	Level     int    `json:"level"`
	StartLine int    `json:"start_line"`
	EndLine   int    `json:"end_line"`
	RuneCount int    `json:"rune_count"`
	IsChunk   bool   `json:"is_chunk,omitempty"`
}

// 14. TaskReferenceDocSnapshot 固化于 GenTask.ReferenceDocSnapshotJSON 与 ChatContextRefVO.RefDocs（ADR-10）
type TaskReferenceDocSnapshot struct {
	DocID            uint          `json:"doc_id"`
	Title            string        `json:"title"`
	DocKind          string        `json:"doc_kind"`
	VersionNo        int           `json:"version_no"`
	ContentSHA256    string        `json:"content_sha256"`
	SummaryMD        string        `json:"summary_md"`
	SummarySHA256    string        `json:"summary_sha256"`
	TOC              []HeadingNode `json:"toc"`
	DeclaredTerms    []string      `json:"declared_terms,omitempty"`
	ScopeLevel       string        `json:"scope_level"` // system | subsystem | group | repo | module
	ScopeKey         string        `json:"scope_key"`
	SourceScopeLabel string        `json:"source_scope_label"`
	EstimatedTokens  int           `json:"estimated_tokens"`
	IsInherited      bool          `json:"is_inherited"`
}

// 15. RefDocCitation 独立存储于 SectionEvidence.RefCitationsJSON 与 ChatProposalItem.RefCitationsJSON（ADR-10）
type RefDocCitation struct {
	CitationKey  string `json:"citation_key"` // "ref_doc:<id>@v<ver>#<sec>" 或 "ref_doc:<id>@v<ver>"
	DocID        uint   `json:"doc_id"`
	VersionNo    int    `json:"version_no"`
	SectionID    string `json:"section_id,omitempty"`
	SectionTitle string `json:"section_title,omitempty"`
	DocTitle     string `json:"doc_title"`
	ScopeLevel   string `json:"scope_level"`
	Stale        bool   `json:"stale"`
}
