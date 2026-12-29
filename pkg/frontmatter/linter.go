package frontmatter

import (
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"code-archdoc/pkg/doctype"
	"code-archdoc/pkg/sandbox"
	"code-archdoc/pkg/security"
	"code-archdoc/pkg/verifier"
)

const (
	SeverityError   = "error"
	SeverityWarning = "warning"
)

var (
	validLayers = map[string]bool{
		"system":    true,
		"subsystem": true,
		"service":   true,
		"module":    true,
		// 扩展提案（arch-system/standards/docs-as-code.md §2）：四级树功能组层
		"group": true,
	}
	validDocKinds = map[string]bool{
		"architecture": true,
		"contract":     true,
		"runbook":      true,
		"adr":          true,
		"proposal":     true,
		// 扩展提案：规范类治理文档（编程规范等）
		"standard": true,
	}
	validStatuses = map[string]bool{
		"draft":       true,
		"active":      true,
		"implemented": true,
		"deprecated":  true,
		"superseded":  true,
		// 扩展提案：文档批量转换件初始态（已转换未精修，不得标 active）
		"imported": true,
	}

	reCrossRepoRelLink = regexp.MustCompile(`\]\((?:\.\./)+?(?:svc-|arch-system|arch-subsys-)[^)]+\)`)
	reFirstH1          = regexp.MustCompile(`(?m)^#\s+(.+?)\s*$`)

	defaultMermaidPolicy = doctype.VerifyPolicy{
		AllowedMermaidTypes: []string{
			"flowchart", "graph", "sequenceDiagram",
			"stateDiagram-v2", "stateDiagram",
			"classDiagram", "erDiagram",
			"C4Context", "C4Container",
			// 文档批量转换可稳定产出的非架构类图（时序计划/数据曲线）
			"gantt", "xychart-beta",
		},
		MaxMermaidNodes: 50,
		MaxMermaidEdges: 100,
	}
)

// LintIssue 描述单条文档规范检查问题。
type LintIssue struct {
	FilePath string `json:"file_path"`
	RuleID   string `json:"rule_id"`
	Severity string `json:"severity"` // error | warning
	Line     int    `json:"line,omitempty"`
	Message  string `json:"message"`
}

// LintReport 汇总仓库级规范检查结果。
type LintReport struct {
	CheckedFiles int         `json:"checked_files"`
	Errors       int         `json:"errors"`
	Warnings     int         `json:"warnings"`
	Issues       []LintIssue `json:"issues"`
	Passed       bool        `json:"passed"`
}

// LintOptions 配置仓库与文档检查参数。
type LintOptions struct {
	MaxAgentsLines       int // 仓根 AGENTS.md 行数软上限（默认 100）
	MaxModuleAgentsLines int // 子模块 AGENTS.md 行数软上限（默认 50）
}

func (o LintOptions) effectiveRootAgentsLimit() int {
	if o.MaxAgentsLines <= 0 {
		return 100
	}
	return o.MaxAgentsLines
}

func (o LintOptions) effectiveModuleAgentsLimit() int {
	if o.MaxModuleAgentsLines <= 0 {
		return 50
	}
	return o.MaxModuleAgentsLines
}

// LintMarkdownDoc 对单篇规范文档执行 Frontmatter 1.0、跨仓相对链接、明文凭据与 Mermaid 确定性校验。
func LintMarkdownDoc(relPath, content string, _ LintOptions) []LintIssue {
	var issues []LintIssue
	fm, body, hasFM, err := Parse(content)
	// 目录索引 README.md 允许不带 Frontmatter（骨架/导航页，不是规范正文）；带 Frontmatter 时仍按规范校验。
	dirIndex := strings.EqualFold(path.Base(filepath.ToSlash(strings.TrimSpace(relPath))), "README.md")
	if !hasFM {
		if !dirIndex {
			issues = append(issues, LintIssue{
				FilePath: relPath,
				RuleID:   "frontmatter_missing",
				Severity: SeverityError,
				Line:     1,
				Message:  "缺少 YAML Frontmatter 1.0 头部元数据",
			})
		}
	} else if err != nil {
		issues = append(issues, LintIssue{
			FilePath: relPath,
			RuleID:   "frontmatter_invalid_yaml",
			Severity: SeverityError,
			Line:     1,
			Message:  err.Error(),
		})
	} else if fm != nil {
		issues = append(issues, validateFrontmatterFields(relPath, fm)...)
	}

	// 跨仓相对路径告警（应使用 doc:// 或 contract:// 逻辑 ID）
	for _, m := range reCrossRepoRelLink.FindAllString(body, -1) {
		issues = append(issues, LintIssue{
			FilePath: relPath,
			RuleID:   "cross_repo_relative_link",
			Severity: SeverityWarning,
			Message:  fmt.Sprintf("检测到疑似跨仓相对路径引用 %s，建议改用 doc:// 或 contract:// 全局逻辑 ID", m),
		})
	}

	// 复用 pkg/security 拦截明文凭据/高熵字符串
	redactor := security.NewSecretRedactor()
	_, findings := redactor.RedactText(content)
	for _, f := range findings {
		issues = append(issues, LintIssue{
			FilePath: relPath,
			RuleID:   "secret_" + f.RuleID,
			Severity: SeverityError,
			Line:     f.LineOffset,
			Message:  fmt.Sprintf("检测到疑似明文凭据/高熵敏感信息（rule=%s, mask=%s）", f.RuleID, f.MatchedMask),
		})
	}

	// 复用 pkg/verifier Mermaid 门禁
	for _, mi := range verifier.RunMermaidGate(relPath, body, defaultMermaidPolicy) {
		sev := SeverityWarning
		if mi.Severity == "error" {
			sev = SeverityError
		}
		issues = append(issues, LintIssue{
			FilePath: relPath,
			RuleID:   mi.IssueCode,
			Severity: sev,
			Message:  mi.Message,
		})
	}

	return issues
}

func validateFrontmatterFields(relPath string, fm *DocFrontmatter) []LintIssue {
	var issues []LintIssue
	id := strings.TrimSpace(fm.ID)
	if id == "" || !strings.HasPrefix(id, "doc://") {
		issues = append(issues, LintIssue{
			FilePath: relPath,
			RuleID:   "frontmatter_invalid_id",
			Severity: SeverityError,
			Message:  fmt.Sprintf("必填字段 id 非法（须以 doc:// 开头），当前为 %q", fm.ID),
		})
	}

	layer := strings.TrimSpace(fm.Layer)
	if !validLayers[layer] {
		issues = append(issues, LintIssue{
			FilePath: relPath,
			RuleID:   "frontmatter_invalid_layer",
			Severity: SeverityError,
			Message:  fmt.Sprintf("必填字段 layer 非法（允许 system|subsystem|service|module|group），当前为 %q", fm.Layer),
		})
	}

	if strings.TrimSpace(fm.Subsystem) == "" {
		issues = append(issues, LintIssue{
			FilePath: relPath,
			RuleID:   "frontmatter_missing_subsystem",
			Severity: SeverityError,
			Message:  "必填字段 subsystem 不能为空",
		})
	}

	if (layer == "service" || layer == "module") && strings.TrimSpace(fm.Service) == "" {
		issues = append(issues, LintIssue{
			FilePath: relPath,
			RuleID:   "frontmatter_missing_service",
			Severity: SeverityError,
			Message:  fmt.Sprintf("layer=%s 时必填字段 service 不能为空", layer),
		})
	}

	kind := strings.TrimSpace(fm.DocKind)
	if !validDocKinds[kind] {
		issues = append(issues, LintIssue{
			FilePath: relPath,
			RuleID:   "frontmatter_invalid_doc_kind",
			Severity: SeverityError,
			Message:  fmt.Sprintf("必填字段 doc_kind 非法（允许 architecture|contract|runbook|adr|proposal|standard），当前为 %q", fm.DocKind),
		})
	}

	status := strings.TrimSpace(fm.Status)
	if !validStatuses[status] {
		issues = append(issues, LintIssue{
			FilePath: relPath,
			RuleID:   "frontmatter_invalid_status",
			Severity: SeverityError,
			Message:  fmt.Sprintf("必填字段 status 非法（允许 draft|imported|active|implemented|deprecated|superseded），当前为 %q", fm.Status),
		})
	}

	if strings.TrimSpace(fm.Owner) == "" {
		issues = append(issues, LintIssue{
			FilePath: relPath,
			RuleID:   "frontmatter_missing_owner",
			Severity: SeverityError,
			Message:  "必填字段 owner 不能为空",
		})
	}

	for _, pat := range fm.CodePaths {
		if err := validateGlobPattern(pat); err != nil {
			issues = append(issues, LintIssue{
				FilePath: relPath,
				RuleID:   "frontmatter_invalid_code_path",
				Severity: SeverityError,
				Message:  fmt.Sprintf("code_paths glob 语法非法 %q: %v", pat, err),
			})
		}
	}

	return issues
}

// LintAgentsMD 校验 AGENTS.md 行数软上限与明文凭据安全。
func LintAgentsMD(relPath, content string, maxLines int) []LintIssue {
	var issues []LintIssue
	if maxLines <= 0 {
		maxLines = 100
	}
	normalized := strings.ReplaceAll(content, "\r\n", "\n")
	lines := strings.Split(strings.TrimRight(normalized, "\n"), "\n")
	if len(lines) > maxLines {
		issues = append(issues, LintIssue{
			FilePath: relPath,
			RuleID:   "agents_md_too_long",
			Severity: SeverityWarning,
			Message:  fmt.Sprintf("AGENTS.md 共 %d 行，超出建议上限 %d 行，请精简以降低 Agent Token 消耗", len(lines), maxLines),
		})
	}

	redactor := security.NewSecretRedactor()
	_, findings := redactor.RedactText(content)
	for _, f := range findings {
		issues = append(issues, LintIssue{
			FilePath: relPath,
			RuleID:   "secret_" + f.RuleID,
			Severity: SeverityError,
			Line:     f.LineOffset,
			Message:  fmt.Sprintf("AGENTS.md 检测到疑似明文凭据/高熵敏感信息（rule=%s, mask=%s）", f.RuleID, f.MatchedMask),
		})
	}

	return issues
}

// IsManagedDocPath 判断仓库相对路径是否属于规范纳管的 Docs-as-Code Markdown 文件。
func IsManagedDocPath(relPath string) bool {
	p := path.Clean(filepath.ToSlash(strings.TrimSpace(relPath)))
	if p == "." || strings.HasPrefix(p, "../") {
		return false
	}
	base := path.Base(p)
	if base == "AGENTS.md" {
		return true
	}
	if !strings.HasSuffix(strings.ToLower(p), ".md") {
		return false
	}
	if strings.HasPrefix(p, "docs/") || strings.HasPrefix(p, "architecture/") || strings.HasPrefix(p, "adr/") {
		return true
	}
	// 四级树文档仓扩展目录（ADR-12）：功能组 / 工程规范 / 契约 / 子系统继承落位 / 产品登记 / 术语表 / 发版基线。
	// templates/ 为标准模板（含占位 Frontmatter），不属于受管规范正文，故不纳入。
	for _, prefix := range []string{"groups/", "standards/", "contracts/", "subsystems/", "products/", "glossary/", "releases/"} {
		if strings.HasPrefix(p, prefix) {
			return true
		}
	}
	// Monorepo 子模块就近文档：modules/<mod>/docs/*.md
	if strings.HasPrefix(p, "modules/") && strings.Contains(p, "/docs/") {
		return true
	}
	return false
}

// ListManagedDocFiles 扫描仓库内的受管 Docs-as-Code Markdown 文件相对路径（POSIX 有序）。
func ListManagedDocFiles(rootDir string) ([]string, error) {
	var files []string
	err := filepath.WalkDir(rootDir, func(fullPath string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() {
			name := d.Name()
			if name == ".git" || name == "node_modules" || name == "vendor" || name == "dist" || name == "target" {
				return filepath.SkipDir
			}
			return nil
		}
		rel, err := filepath.Rel(rootDir, fullPath)
		if err != nil {
			return err
		}
		posixRel := filepath.ToSlash(rel)
		if !IsManagedDocPath(posixRel) {
			return nil
		}
		// 通过 SafeJoin 阻断仓库内逃逸符号链接
		if _, err := sandbox.SafeJoin(rootDir, posixRel); err != nil {
			return nil
		}
		files = append(files, posixRel)
		return nil
	})
	if err != nil {
		return nil, err
	}
	sort.Strings(files)
	return files, nil
}

// LintRepo 对整个代码仓执行 Docs-as-Code 确定性规范检查（含仓内逻辑 ID 唯一性校验）。
func LintRepo(rootDir string, opts LintOptions) (*LintReport, error) {
	files, err := ListManagedDocFiles(rootDir)
	if err != nil {
		return nil, err
	}

	report := &LintReport{
		CheckedFiles: len(files),
		Issues:       []LintIssue{},
	}
	seenIDs := make(map[string]string)

	for _, rel := range files {
		safePath, err := sandbox.SafeJoin(rootDir, rel)
		if err != nil {
			continue
		}
		raw, err := os.ReadFile(safePath)
		if err != nil {
			return nil, fmt.Errorf("读取 %s 失败: %w", rel, err)
		}
		content := string(raw)
		if path.Base(rel) == "AGENTS.md" {
			limit := opts.effectiveRootAgentsLimit()
			if strings.Contains(rel, "/") {
				limit = opts.effectiveModuleAgentsLimit()
			}
			report.Issues = append(report.Issues, LintAgentsMD(rel, content, limit)...)
			continue
		}

		docIssues := LintMarkdownDoc(rel, content, opts)
		report.Issues = append(report.Issues, docIssues...)

		if fm, _, hasFM, parseErr := Parse(content); hasFM && parseErr == nil && fm != nil {
			id := strings.TrimSpace(fm.ID)
			if id != "" {
				if prev, dup := seenIDs[id]; dup {
					report.Issues = append(report.Issues, LintIssue{
						FilePath: rel,
						RuleID:   "frontmatter_duplicate_id",
						Severity: SeverityError,
						Message:  fmt.Sprintf("逻辑 id %q 与文件 %s 重复", id, prev),
					})
				} else {
					seenIDs[id] = rel
				}
			}
		}
	}

	for _, issue := range report.Issues {
		if issue.Severity == SeverityError {
			report.Errors++
		} else {
			report.Warnings++
		}
	}
	report.Passed = report.Errors == 0
	return report, nil
}

// ExtractTitleFromBody 从剥离 Frontmatter 后的 Markdown 正文提取首个 H1 标题（找不到时返回空串）。
func ExtractTitleFromBody(body string) string {
	m := reFirstH1.FindStringSubmatch(body)
	if len(m) < 2 {
		return ""
	}
	return strings.TrimSpace(m[1])
}

// MatchCodePaths 返回 changedFiles 中命中任一 codePaths glob 的文件列表（支持 * 与 ** 递归匹配）。
func MatchCodePaths(changedFiles, codePaths []string) []string {
	if len(changedFiles) == 0 || len(codePaths) == 0 {
		return nil
	}
	var matched []string
	for _, cf := range changedFiles {
		norm := path.Clean(filepath.ToSlash(strings.TrimSpace(cf)))
		for _, pat := range codePaths {
			if matchGlob(pat, norm) {
				matched = append(matched, norm)
				break
			}
		}
	}
	return matched
}

func validateGlobPattern(pat string) error {
	p := strings.TrimSpace(pat)
	if p == "" {
		return fmt.Errorf("不能为空字符串")
	}
	if strings.Contains(p, "\\") || strings.ContainsRune(p, '\x00') {
		return fmt.Errorf("禁止包含反斜杠或空字节")
	}
	re, err := globToRegexp(p)
	if err != nil {
		return err
	}
	_ = re
	return nil
}

func matchGlob(pattern, target string) bool {
	re, err := globToRegexp(pattern)
	if err != nil {
		return false
	}
	return re.MatchString(target)
}

func globToRegexp(pattern string) (*regexp.Regexp, error) {
	p := path.Clean(filepath.ToSlash(strings.TrimSpace(pattern)))
	var sb strings.Builder
	sb.WriteString("^")
	for i := 0; i < len(p); i++ {
		switch p[i] {
		case '*':
			if i+1 < len(p) && p[i+1] == '*' {
				if i+2 < len(p) && p[i+2] == '/' {
					sb.WriteString("(?:.*/)?")
					i += 2
				} else {
					sb.WriteString(".*")
					i++
				}
			} else {
				sb.WriteString("[^/]*")
			}
		case '?':
			sb.WriteString("[^/]")
		case '.', '+', '(', ')', '|', '^', '$', '{', '}', '[', ']':
			sb.WriteByte('\\')
			sb.WriteByte(p[i])
		default:
			sb.WriteByte(p[i])
		}
	}
	sb.WriteString("$")
	return regexp.Compile(sb.String())
}
