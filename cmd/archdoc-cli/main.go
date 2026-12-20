package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path"
	"sort"
	"strings"
	"time"

	"code-archdoc/config"
	"code-archdoc/models"
	"code-archdoc/pkg/frontmatter"
	"code-archdoc/pkg/gitprovider"
	"code-archdoc/pkg/indexer"
	"code-archdoc/pkg/sandbox"
	"code-common/backend/gormdb"
	commonVersion "code-common/backend/version"

	"gorm.io/datatypes"
)

func main() {
	if len(os.Args) < 2 {
		printUsage(os.Stderr)
		os.Exit(2)
	}
	cmd := os.Args[1]
	if cmd == "--version" || cmd == "-v" || cmd == "version" {
		commonVersion.PrintCLI("code-archdoc-cli")
		return
	}
	if cmd == "--help" || cmd == "-h" || cmd == "help" {
		printUsage(os.Stdout)
		return
	}

	code := runCLI(context.Background(), os.Args[1:], os.Stdout, os.Stderr)
	os.Exit(code)
}

func printUsage(w io.Writer) {
	fmt.Fprintf(w, `code-archdoc-cli - 无状态 Docs-as-Code 校验、索引与 CodeArts MR 门禁工具 (CGO_ENABLED=0)

用法:
  code-archdoc-cli lint     --repo <dir> [--max-agents-lines 100] [--format text|json]
  code-archdoc-cli index    --repo <dir> --repo-slug <slug> --commit <sha> [--subsystem <name>] [--config config.yaml] [--skip-embedding]
  code-archdoc-cli manifest --file <manifest.yaml> [--glossary <glossary.yaml>] [--source-commit <sha>] [--config config.yaml]
  code-archdoc-cli gate     --repo <dir> [--changed-files <csv> | --base-sha <sha> --head-sha <sha>] [--mode silent|warn|block] [--post-mr --project-id <id> --mr-iid <iid> --config config.yaml]
`)
}

func runCLI(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		printUsage(stderr)
		return 2
	}
	switch args[0] {
	case "lint":
		return runLintCmd(args[1:], stdout, stderr)
	case "index":
		return runIndexCmd(ctx, args[1:], stdout, stderr)
	case "manifest":
		return runManifestCmd(ctx, args[1:], stdout, stderr)
	case "gate":
		return runGateCmd(ctx, args[1:], stdout, stderr)
	default:
		fmt.Fprintf(stderr, "未知子命令: %s\n", args[0])
		printUsage(stderr)
		return 2
	}
}

func runLintCmd(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("lint", flag.ContinueOnError)
	fs.SetOutput(stderr)
	repoDir := fs.String("repo", ".", "目标 Git 仓库路径")
	maxAgents := fs.Int("max-agents-lines", 100, "仓根 AGENTS.md 行数软上限")
	format := fs.String("format", "text", "输出格式: text | json")
	if err := fs.Parse(args); err != nil {
		return 2
	}

	report, err := frontmatter.LintRepo(*repoDir, frontmatter.LintOptions{MaxAgentsLines: *maxAgents})
	if err != nil {
		fmt.Fprintf(stderr, "lint 执行失败: %v\n", err)
		return 1
	}
	if strings.EqualFold(*format, "json") {
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		_ = enc.Encode(report)
	} else {
		fmt.Fprintf(stdout, "Checked %d files: %d errors, %d warnings\n", report.CheckedFiles, report.Errors, report.Warnings)
		for _, iss := range report.Issues {
			fmt.Fprintf(stdout, "[%s] %s (%s): %s\n", strings.ToUpper(iss.Severity), iss.FilePath, iss.RuleID, iss.Message)
		}
	}
	if !report.Passed {
		return 1
	}
	return 0
}

func openIndexStore(cfgPath string) (*models.IndexStore, error) {
	if err := config.LoadConfig(cfgPath); err != nil {
		return nil, fmt.Errorf("加载配置失败: %w", err)
	}
	db, err := gormdb.Connect(config.AppConfig.Database, gormdb.Options{ServiceName: "code-archdoc-cli"})
	if err != nil {
		return nil, fmt.Errorf("连接 PostgreSQL 失败: %w", err)
	}
	pgvec, err := models.SetupIndexSchema(db)
	if err != nil {
		return nil, err
	}
	return models.NewIndexStore(db, pgvec), nil
}

func runIndexCmd(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("index", flag.ContinueOnError)
	fs.SetOutput(stderr)
	repoDir := fs.String("repo", ".", "目标 Git 仓库路径")
	repoSlug := fs.String("repo-slug", "", "仓库标识（必填）")
	commitSHA := fs.String("commit", "", "当前 Commit SHA（必填）")
	subsystem := fs.String("subsystem", "", "默认子系统标识")
	cfgPath := fs.String("config", "config.yaml", "配置文件路径")
	skipEmbedding := fs.Bool("skip-embedding", false, "跳过 Embedding 向量生成（仅写全文与图谱索引）")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if strings.TrimSpace(*repoSlug) == "" || strings.TrimSpace(*commitSHA) == "" {
		fmt.Fprintln(stderr, "参数 --repo-slug 与 --commit 为必填项")
		return 2
	}

	store, err := openIndexStore(*cfgPath)
	if err != nil {
		fmt.Fprintf(stderr, "初始化索引存储失败: %v\n", err)
		return 1
	}

	snap, err := indexer.ExtractRepo(ctx, *repoDir, indexer.ExtractOptions{
		RepoSlug:         *repoSlug,
		CommitSHA:        *commitSHA,
		DefaultSubsystem: *subsystem,
		MaxFileBytes:     config.AppConfig.Storage.MaxFileBytes,
	})
	if err != nil {
		fmt.Fprintf(stderr, "抽取仓库快照失败: %v\n", err)
		return 1
	}

	if !*skipEmbedding && config.AppConfig.Embedding.IsEnabled() {
		embClient, cErr := indexer.NewOpenAIEmbeddingClient(indexer.OpenAIEmbeddingConfig{
			BaseURL:    config.AppConfig.Embedding.BaseURL,
			APIKey:     config.AppConfig.Embedding.APIKey,
			Model:      config.AppConfig.Embedding.Model,
			Dimensions: config.AppConfig.Embedding.Dimensions,
			Timeout:    time.Duration(config.AppConfig.Embedding.TimeoutSeconds) * time.Second,
			BatchSize:  config.AppConfig.Embedding.BatchSize,
		})
		if cErr != nil {
			fmt.Fprintf(stderr, "初始化 Embedding 客户端失败: %v\n", cErr)
			return 1
		}
		if eErr := indexer.AttachEmbeddings(ctx, snap, embClient); eErr != nil {
			fmt.Fprintf(stderr, "生成切片向量失败: %v\n", eErr)
			return 1
		}
	}

	docs, chunks, nodes, edges := convertSnapshotToModels(snap)
	if err := store.ReplaceRepoSnapshot(ctx, snap.RepoSlug, snap.CommitSHA, docs, chunks, nodes, edges); err != nil {
		fmt.Fprintf(stderr, "写入索引库失败: %v\n", err)
		return 1
	}

	fmt.Fprintf(stdout, "Indexed %s@%s: docs=%d chunks=%d nodes=%d edges=%d pgvector=%v\n",
		snap.RepoSlug, snap.CommitSHA, len(docs), len(chunks), len(nodes), len(edges), store.PGVectorEnabled())
	return 0
}

func convertSnapshotToModels(snap *indexer.RepoIndexSnapshot) ([]models.IndexDocument, []models.IndexChunk, []models.GraphNode, []models.GraphEdge) {
	docs := make([]models.IndexDocument, 0, len(snap.Documents))
	for _, d := range snap.Documents {
		fmJSON, _ := json.Marshal(d.Frontmatter)
		cpJSON, _ := json.Marshal(d.CodePaths)
		depJSON, _ := json.Marshal(d.DependsOn)
		if len(fmJSON) == 0 || string(fmJSON) == "null" {
			fmJSON = []byte("{}")
		}
		if len(cpJSON) == 0 || string(cpJSON) == "null" {
			cpJSON = []byte("[]")
		}
		if len(depJSON) == 0 || string(depJSON) == "null" {
			depJSON = []byte("[]")
		}
		docs = append(docs, models.IndexDocument{
			RepoSlug:        d.RepoSlug,
			CommitSHA:       d.CommitSHA,
			LogicalID:       d.LogicalID,
			FilePath:        d.FilePath,
			Layer:           d.Layer,
			Subsystem:       d.Subsystem,
			Service:         d.Service,
			DocKind:         d.DocKind,
			Status:          d.Status,
			Owner:           d.Owner,
			SILLevel:        d.SILLevel,
			Title:           d.Title,
			ContentMD:       d.ContentMD,
			ContentSHA256:   d.ContentSHA256,
			FrontmatterJSON: datatypes.JSON(fmJSON),
			CodePathsJSON:   datatypes.JSON(cpJSON),
			DependsOnJSON:   datatypes.JSON(depJSON),
		})
	}

	chunks := make([]models.IndexChunk, 0, len(snap.Chunks))
	for _, c := range snap.Chunks {
		embJSON, _ := json.Marshal(c.Embedding)
		if len(embJSON) == 0 || string(embJSON) == "null" {
			embJSON = []byte("[]")
		}
		chunks = append(chunks, models.IndexChunk{
			RepoSlug:      c.RepoSlug,
			CommitSHA:     c.CommitSHA,
			LogicalID:     c.LogicalID,
			SectionID:     c.SectionID,
			HeadingPath:   c.HeadingPath,
			ChunkIndex:    c.ChunkIndex,
			Content:       c.Content,
			TokenCount:    c.TokenCount,
			EmbeddingDim:  c.EmbeddingDim,
			EmbeddingJSON: datatypes.JSON(embJSON),
		})
	}

	nodes := make([]models.GraphNode, 0, len(snap.Nodes))
	for _, n := range snap.Nodes {
		metaJSON, _ := json.Marshal(n.Metadata)
		if len(metaJSON) == 0 || string(metaJSON) == "null" {
			metaJSON = []byte("{}")
		}
		nodes = append(nodes, models.GraphNode{
			RepoSlug:     n.RepoSlug,
			CommitSHA:    n.CommitSHA,
			NodeID:       n.NodeID,
			NodeType:     n.NodeType,
			Name:         n.Name,
			Layer:        n.Layer,
			Subsystem:    n.Subsystem,
			SILLevel:     n.SILLevel,
			FilePath:     n.FilePath,
			MetadataJSON: datatypes.JSON(metaJSON),
		})
	}

	edges := make([]models.GraphEdge, 0, len(snap.Edges))
	for _, e := range snap.Edges {
		metaJSON, _ := json.Marshal(e.Metadata)
		if len(metaJSON) == 0 || string(metaJSON) == "null" {
			metaJSON = []byte("{}")
		}
		edges = append(edges, models.GraphEdge{
			RepoSlug:     e.RepoSlug,
			CommitSHA:    e.CommitSHA,
			FromNodeID:   e.FromNodeID,
			ToNodeID:     e.ToNodeID,
			EdgeType:     e.EdgeType,
			MetadataJSON: datatypes.JSON(metaJSON),
		})
	}
	return docs, chunks, nodes, edges
}

func runManifestCmd(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("manifest", flag.ContinueOnError)
	fs.SetOutput(stderr)
	manifestFile := fs.String("file", "", "manifest.yaml 路径")
	glossaryFile := fs.String("glossary", "", "可选 glossary.yaml 路径")
	sourceCommit := fs.String("source-commit", "", "可选 arch-system 来源 Commit SHA")
	cfgPath := fs.String("config", "config.yaml", "配置文件路径")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if strings.TrimSpace(*manifestFile) == "" && strings.TrimSpace(*glossaryFile) == "" {
		fmt.Fprintln(stderr, "至少需提供 --file 或 --glossary 其中之一")
		return 2
	}

	store, err := openIndexStore(*cfgPath)
	if err != nil {
		fmt.Fprintf(stderr, "初始化索引存储失败: %v\n", err)
		return 1
	}

	if strings.TrimSpace(*manifestFile) != "" {
		raw, err := os.ReadFile(*manifestFile)
		if err != nil {
			fmt.Fprintf(stderr, "读取 manifest 文件失败: %v\n", err)
			return 1
		}
		spec, err := frontmatter.ParseReleaseManifest(raw)
		if err != nil {
			fmt.Fprintf(stderr, "解析 manifest 失败: %v\n", err)
			return 1
		}
		manJSON, _ := json.Marshal(spec)
		var refs []models.ReleaseManifestRef
		for slug, sha := range spec.ArchRepos {
			role := "arch_subsys"
			if slug == "arch-system" {
				role = "arch_system"
			}
			refs = append(refs, models.ReleaseManifestRef{RepoSlug: slug, CommitSHA: sha, RepoRole: role})
		}
		for slug, sha := range spec.ServiceRepos {
			refs = append(refs, models.ReleaseManifestRef{RepoSlug: slug, CommitSHA: sha, RepoRole: "service"})
		}
		sort.Slice(refs, func(i, j int) bool { return refs[i].RepoSlug < refs[j].RepoSlug })
		if err := store.UpsertReleaseManifest(ctx, models.ReleaseManifest{
			ReleaseVersion: spec.Release,
			FrozenAt:       spec.FrozenAt,
			SourceCommit:   strings.TrimSpace(*sourceCommit),
			ManifestJSON:   datatypes.JSON(manJSON),
		}, refs); err != nil {
			fmt.Fprintf(stderr, "同步 manifest 失败: %v\n", err)
			return 1
		}
		fmt.Fprintf(stdout, "Synced release manifest %s (%d repos)\n", spec.Release, len(refs))
	}

	if strings.TrimSpace(*glossaryFile) != "" {
		raw, err := os.ReadFile(*glossaryFile)
		if err != nil {
			fmt.Fprintf(stderr, "读取 glossary 文件失败: %v\n", err)
			return 1
		}
		spec, err := frontmatter.ParseGlossary(raw)
		if err != nil {
			fmt.Fprintf(stderr, "解析 glossary 失败: %v\n", err)
			return 1
		}
		var terms []models.GlossaryTerm
		for _, t := range spec.Terms {
			aliasesJSON, _ := json.Marshal(t.Aliases)
			if len(aliasesJSON) == 0 || string(aliasesJSON) == "null" {
				aliasesJSON = []byte("[]")
			}
			terms = append(terms, models.GlossaryTerm{
				Canonical:   t.Canonical,
				AliasesJSON: datatypes.JSON(aliasesJSON),
				Domain:      t.Domain,
				Description: t.Description,
			})
		}
		if err := store.UpsertGlossaryTerms(ctx, terms); err != nil {
			fmt.Fprintf(stderr, "同步 glossary 失败: %v\n", err)
			return 1
		}
		fmt.Fprintf(stdout, "Synced glossary (%d terms)\n", len(terms))
	}
	return 0
}

type gateResult struct {
	Mode         string                  `json:"mode"`
	ChangedFiles []string                `json:"changed_files"`
	ImpactedDocs []string                `json:"impacted_docs"`
	LintReport   *frontmatter.LintReport `json:"lint_report"`
	SummaryMD    string                  `json:"summary_md"`
}

func runGateCmd(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("gate", flag.ContinueOnError)
	fs.SetOutput(stderr)
	repoDir := fs.String("repo", ".", "目标 Git 仓库路径")
	changedCSV := fs.String("changed-files", "", "逗号分隔的变更文件路径列表")
	baseSHA := fs.String("base-sha", "", "git diff 基准提交 SHA")
	headSHA := fs.String("head-sha", "", "git diff 目标提交 SHA")
	mode := fs.String("mode", "silent", "门禁策略: silent | warn | block")
	postMR := fs.Bool("post-mr", false, "是否将检查摘要回写为 CodeArts MR 评论")
	projectID := fs.String("project-id", "", "CodeArts 项目 ID（--post-mr 必填）")
	mrIID := fs.Int64("mr-iid", 0, "CodeArts Merge Request IID（--post-mr 必填）")
	cfgPath := fs.String("config", "config.yaml", "配置文件路径")
	format := fs.String("format", "text", "输出格式: text | json")
	if err := fs.Parse(args); err != nil {
		return 2
	}

	m := strings.ToLower(strings.TrimSpace(*mode))
	if m != "silent" && m != "warn" && m != "block" {
		fmt.Fprintf(stderr, "非法 --mode %q（允许 silent|warn|block）\n", *mode)
		return 2
	}

	var changed []string
	if strings.TrimSpace(*changedCSV) != "" {
		for _, p := range strings.Split(*changedCSV, ",") {
			if c := strings.TrimSpace(p); c != "" {
				changed = append(changed, c)
			}
		}
	} else if strings.TrimSpace(*baseSHA) != "" && strings.TrimSpace(*headSHA) != "" {
		out, err := exec.CommandContext(ctx, "git", "-C", *repoDir, "diff", "--name-only", *baseSHA, *headSHA).Output()
		if err != nil {
			fmt.Fprintf(stderr, "执行 git diff 失败: %v\n", err)
			return 1
		}
		for _, line := range strings.Split(string(out), "\n") {
			if c := strings.TrimSpace(line); c != "" {
				changed = append(changed, c)
			}
		}
	}

	lintReport, err := frontmatter.LintRepo(*repoDir, frontmatter.LintOptions{})
	if err != nil {
		fmt.Fprintf(stderr, "执行文档规范检查失败: %v\n", err)
		return 1
	}

	impacted := findImpactedDocs(*repoDir, changed)
	summary := buildGateSummaryMarkdown(m, changed, impacted, lintReport)
	res := gateResult{
		Mode:         m,
		ChangedFiles: changed,
		ImpactedDocs: impacted,
		LintReport:   lintReport,
		SummaryMD:    summary,
	}

	if *postMR {
		if strings.TrimSpace(*projectID) == "" || *mrIID <= 0 {
			fmt.Fprintln(stderr, "开启 --post-mr 时必须提供 --project-id 与合法 --mr-iid")
			return 2
		}
		if err := config.LoadConfig(*cfgPath); err != nil {
			fmt.Fprintf(stderr, "加载配置失败: %v\n", err)
			return 1
		}
		client, err := gitprovider.NewCodeArtsClient(gitprovider.CodeArtsConfig{
			BaseURL: config.AppConfig.CodeArts.BaseURL,
			Token:   config.AppConfig.CodeArts.Token,
			Timeout: time.Duration(config.AppConfig.CodeArts.TimeoutSeconds) * time.Second,
		})
		if err != nil {
			fmt.Fprintf(stderr, "初始化 CodeArts 客户端失败: %v\n", err)
			return 1
		}
		if _, err := client.PostMergeRequestNote(ctx, *projectID, *mrIID, summary); err != nil {
			fmt.Fprintf(stderr, "发表 CodeArts MR 评论失败: %v\n", err)
			return 1
		}
	}

	if strings.EqualFold(*format, "json") {
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		_ = enc.Encode(res)
	} else if m != "silent" {
		fmt.Fprintln(stdout, summary)
	} else {
		fmt.Fprintf(stdout, "[silent] checked=%d errors=%d warnings=%d impacted_docs=%d\n",
			lintReport.CheckedFiles, lintReport.Errors, lintReport.Warnings, len(impacted))
	}

	if m == "block" && !lintReport.Passed {
		return 1
	}
	return 0
}

func findImpactedDocs(rootDir string, changed []string) []string {
	if len(changed) == 0 {
		return nil
	}
	docFiles, err := frontmatter.ListManagedDocFiles(rootDir)
	if err != nil {
		return nil
	}
	var impacted []string
	for _, rel := range docFiles {
		if path.Base(rel) == "AGENTS.md" {
			continue
		}
		safePath, err := sandbox.SafeJoin(rootDir, rel)
		if err != nil {
			continue
		}
		raw, err := os.ReadFile(safePath)
		if err != nil {
			continue
		}
		fm, _, hasFM, pErr := frontmatter.Parse(string(raw))
		if !hasFM || pErr != nil || fm == nil || len(fm.CodePaths) == 0 {
			continue
		}
		if len(frontmatter.MatchCodePaths(changed, fm.CodePaths)) > 0 {
			label := rel
			if fm.ID != "" {
				label = fmt.Sprintf("%s (%s)", rel, fm.ID)
			}
			impacted = append(impacted, label)
		}
	}
	sort.Strings(impacted)
	return impacted
}

func buildGateSummaryMarkdown(mode string, changed, impacted []string, report *frontmatter.LintReport) string {
	var sb strings.Builder
	fmt.Fprintf(&sb, "### Archdoc 一致性审查报告 (`mode=%s`)\n\n", mode)
	fmt.Fprintf(&sb, "- 扫描规范文档：**%d** 篇 | 阻断错误：**%d** | 提醒告警：**%d**\n",
		report.CheckedFiles, report.Errors, report.Warnings)
	if len(changed) > 0 && len(impacted) > 0 {
		sb.WriteString("\n#### 受本次代码变更影响的关联活文档（请核对是否需同步）\n")
		for _, d := range impacted {
			fmt.Fprintf(&sb, "- `%s`\n", d)
		}
	}
	if len(report.Issues) > 0 {
		sb.WriteString("\n#### 规范检查明细\n")
		limit := len(report.Issues)
		if limit > 20 {
			limit = 20
		}
		for _, iss := range report.Issues[:limit] {
			fmt.Fprintf(&sb, "- **[%s]** `%s` (`%s`): %s\n", strings.ToUpper(iss.Severity), iss.FilePath, iss.RuleID, iss.Message)
		}
		if len(report.Issues) > 20 {
			fmt.Fprintf(&sb, "- ... 其余 %d 条问题请运行 `code-archdoc-cli lint` 查看。\n", len(report.Issues)-20)
		}
	} else {
		sb.WriteString("\n✅ 全部规范检查通过。\n")
	}
	return sb.String()
}
