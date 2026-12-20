package indexer

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"

	"code-archdoc/pkg/codeir"
	"code-archdoc/pkg/frontmatter"
	"code-archdoc/pkg/refdoc"
	"code-archdoc/pkg/sandbox"
)

const defaultMaxIndexFileBytes int64 = 1024 * 1024 // 1 MB

// ExtractRepo 扫描仓库内的规范 Markdown 文档与 .proto 契约文件，生成可幂等入库的纯内存索引快照。
// 严格复用 pkg/codeir.NewProtoExtractor（纯 Go AST，零 CGO）、pkg/frontmatter 与 pkg/refdoc.ParseTOC。
func ExtractRepo(ctx context.Context, rootDir string, opts ExtractOptions) (*RepoIndexSnapshot, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	repoSlug := strings.TrimSpace(opts.RepoSlug)
	if repoSlug == "" {
		return nil, fmt.Errorf("repo_slug 不能为空")
	}
	commitSHA := strings.TrimSpace(opts.CommitSHA)
	if commitSHA == "" {
		return nil, fmt.Errorf("commit_sha 不能为空")
	}
	maxBytes := opts.MaxFileBytes
	if maxBytes <= 0 {
		maxBytes = defaultMaxIndexFileBytes
	}

	snap := &RepoIndexSnapshot{
		RepoSlug:  repoSlug,
		CommitSHA: commitSHA,
	}

	// 1. 抽取规范 Markdown 文档（AGENTS.md / docs/** / architecture/** / adr/**）
	docFiles, err := frontmatter.ListManagedDocFiles(rootDir)
	if err != nil {
		return nil, fmt.Errorf("扫描受管文档失败: %w", err)
	}
	for _, rel := range docFiles {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		safePath, err := sandbox.SafeJoin(rootDir, rel)
		if err != nil {
			continue
		}
		info, err := os.Stat(safePath)
		if err != nil || info.Size() > maxBytes {
			continue
		}
		raw, err := os.ReadFile(safePath)
		if err != nil {
			return nil, fmt.Errorf("读取文档 %s 失败: %w", rel, err)
		}
		content := strings.ReplaceAll(string(raw), "\r\n", "\n")
		doc, chunks, node, edges := extractMarkdownFile(repoSlug, commitSHA, opts.DefaultSubsystem, rel, content)
		snap.Documents = append(snap.Documents, doc)
		snap.Chunks = append(snap.Chunks, chunks...)
		snap.Nodes = append(snap.Nodes, node)
		snap.Edges = append(snap.Edges, edges...)
	}

	// 2. 抽取纯 Go .proto 契约 AST（零 CGO）
	protoFiles, err := listProtoFiles(rootDir)
	if err != nil {
		return nil, fmt.Errorf("扫描 .proto 文件失败: %w", err)
	}
	protoExtractor := codeir.NewProtoExtractor()
	for _, rel := range protoFiles {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		safePath, err := sandbox.SafeJoin(rootDir, rel)
		if err != nil {
			continue
		}
		info, err := os.Stat(safePath)
		if err != nil || info.Size() > maxBytes {
			continue
		}
		raw, err := os.ReadFile(safePath)
		if err != nil {
			return nil, fmt.Errorf("读取 proto %s 失败: %w", rel, err)
		}
		res, err := protoExtractor.ExtractFile(ctx, codeir.FileEntry{RelPath: rel, Language: "proto"}, raw)
		if err != nil || res == nil || len(res.IDLContracts) == 0 {
			continue
		}
		for _, pf := range res.IDLContracts {
			pDocs, pChunks, pNodes, pEdges := extractProtoFact(repoSlug, commitSHA, opts.DefaultSubsystem, pf)
			snap.Documents = append(snap.Documents, pDocs...)
			snap.Chunks = append(snap.Chunks, pChunks...)
			snap.Nodes = append(snap.Nodes, pNodes...)
			snap.Edges = append(snap.Edges, pEdges...)
		}
	}

	return snap, nil
}

func extractMarkdownFile(repoSlug, commitSHA, defaultSubsys, rel, content string) (IndexedDocument, []IndexedChunk, GraphNode, []GraphEdge) {
	fm, body, hasFM, parseErr := frontmatter.Parse(content)
	if parseErr != nil {
		fm = nil
		body = content
	}

	isAgents := path.Base(rel) == "AGENTS.md"
	logicalID := ""
	layer := "service"
	subsystem := strings.TrimSpace(defaultSubsys)
	service := repoSlug
	docKind := "architecture"
	status := "active"
	owner := ""
	silLevel := ""
	title := frontmatter.ExtractTitleFromBody(body)
	var codePaths, dependsOn []string
	fmMap := map[string]any{}

	if hasFM && fm != nil {
		logicalID = strings.TrimSpace(fm.ID)
		if fm.Layer != "" {
			layer = strings.TrimSpace(fm.Layer)
		}
		if fm.Subsystem != "" {
			subsystem = strings.TrimSpace(fm.Subsystem)
		}
		if fm.Service != "" {
			service = strings.TrimSpace(fm.Service)
		}
		if fm.DocKind != "" {
			docKind = strings.TrimSpace(fm.DocKind)
		}
		if fm.Status != "" {
			status = strings.TrimSpace(fm.Status)
		}
		owner = strings.TrimSpace(fm.Owner)
		silLevel = strings.TrimSpace(fm.SILLevel)
		if fm.Title != "" {
			title = strings.TrimSpace(fm.Title)
		}
		codePaths = fm.CodePaths
		dependsOn = fm.DependsOn
		fmMap = map[string]any{
			"id":         logicalID,
			"layer":      layer,
			"subsystem":  subsystem,
			"service":    service,
			"doc_kind":   docKind,
			"status":     status,
			"owner":      owner,
			"sil_level":  silLevel,
			"depends_on": dependsOn,
			"code_paths": codePaths,
		}
	}

	if logicalID == "" {
		if isAgents {
			sub := path.Dir(rel)
			if sub == "." {
				logicalID = fmt.Sprintf("doc://%s/agents", repoSlug)
			} else {
				logicalID = fmt.Sprintf("doc://%s/%s/agents", repoSlug, sub)
			}
			docKind = "agents"
		} else {
			slug := strings.TrimSuffix(rel, path.Ext(rel))
			logicalID = fmt.Sprintf("doc://%s/%s", repoSlug, slug)
		}
	}
	if title == "" {
		title = path.Base(rel)
	}

	sum := sha256.Sum256([]byte(content))
	doc := IndexedDocument{
		RepoSlug:      repoSlug,
		CommitSHA:     commitSHA,
		LogicalID:     logicalID,
		FilePath:      rel,
		Layer:         layer,
		Subsystem:     subsystem,
		Service:       service,
		DocKind:       docKind,
		Status:        status,
		Owner:         owner,
		SILLevel:      silLevel,
		Title:         title,
		ContentMD:     body,
		ContentSHA256: hex.EncodeToString(sum[:]),
		Frontmatter:   fmMap,
		CodePaths:     codePaths,
		DependsOn:     dependsOn,
	}

	chunks := chunkMarkdownBody(repoSlug, commitSHA, logicalID, title, body)

	node := GraphNode{
		RepoSlug:  repoSlug,
		CommitSHA: commitSHA,
		NodeID:    logicalID,
		NodeType:  "doc",
		Name:      title,
		Layer:     layer,
		Subsystem: subsystem,
		SILLevel:  silLevel,
		FilePath:  rel,
		Metadata: map[string]any{
			"doc_kind": docKind,
			"status":   status,
			"owner":    owner,
			"service":  service,
		},
	}

	var edges []GraphEdge
	seenDep := make(map[string]bool)
	for _, dep := range dependsOn {
		d := strings.TrimSpace(dep)
		if d == "" || d == logicalID || seenDep[d] {
			continue
		}
		seenDep[d] = true
		edges = append(edges, GraphEdge{
			RepoSlug:   repoSlug,
			CommitSHA:  commitSHA,
			FromNodeID: logicalID,
			ToNodeID:   d,
			EdgeType:   "depends_on",
			Metadata:   map[string]any{"source_file": rel},
		})
	}

	return doc, chunks, node, edges
}

func chunkMarkdownBody(repoSlug, commitSHA, logicalID, docTitle, body string) []IndexedChunk {
	trimmed := strings.TrimSpace(body)
	if trimmed == "" {
		return nil
	}
	lines := strings.Split(body, "\n")
	toc := refdoc.ParseTOC(body)
	if len(toc) == 0 {
		return []IndexedChunk{{
			LogicalID:   logicalID,
			RepoSlug:    repoSlug,
			CommitSHA:   commitSHA,
			SectionID:   "sec-0",
			HeadingPath: docTitle,
			ChunkIndex:  0,
			Content:     trimmed,
			TokenCount:  refdoc.EstimateTextTokens(trimmed),
		}}
	}

	chunks := make([]IndexedChunk, 0, len(toc))
	for idx, h := range toc {
		start := h.StartLine - 1
		if start < 0 {
			start = 0
		}
		end := h.EndLine
		if end > len(lines) {
			end = len(lines)
		}
		if start >= end {
			continue
		}
		seg := strings.TrimSpace(strings.Join(lines[start:end], "\n"))
		if seg == "" {
			continue
		}
		headingPath := docTitle
		if h.Title != "" && h.Title != docTitle {
			headingPath = docTitle + " > " + h.Title
		}
		chunks = append(chunks, IndexedChunk{
			LogicalID:   logicalID,
			RepoSlug:    repoSlug,
			CommitSHA:   commitSHA,
			SectionID:   h.SectionID,
			HeadingPath: headingPath,
			ChunkIndex:  idx,
			Content:     seg,
			TokenCount:  refdoc.EstimateTextTokens(seg),
		})
	}
	return chunks
}

func extractProtoFact(repoSlug, commitSHA, defaultSubsys string, pf codeir.ProtoFileFact) ([]IndexedDocument, []IndexedChunk, []GraphNode, []GraphEdge) {
	fileNodeID := fmt.Sprintf("contract://proto/file/%s/%s", repoSlug, pf.FilePath)
	var docs []IndexedDocument
	var chunks []IndexedChunk
	var nodes []GraphNode
	var edges []GraphEdge

	// 1. 生成 file 级摘要，便于检索 message/enum 与追踪 import 链
	var summary strings.Builder
	fmt.Fprintf(&summary, "# Proto Contract: %s\n\n", pf.FilePath)
	if pf.Package != "" {
		fmt.Fprintf(&summary, "- Package: `%s`\n", pf.Package)
	}
	if pf.Syntax != "" {
		fmt.Fprintf(&summary, "- Syntax: `%s`\n", pf.Syntax)
	}
	if len(pf.Imports) > 0 {
		fmt.Fprintf(&summary, "- Imports: %s\n", strings.Join(pf.Imports, ", "))
	}
	for _, svc := range pf.Services {
		fmt.Fprintf(&summary, "\n## Service `%s`\n", svc.FullName)
		if svc.Comment != "" {
			fmt.Fprintf(&summary, "%s\n", svc.Comment)
		}
		for _, rpc := range svc.RPCs {
			fmt.Fprintf(&summary, "- `rpc %s(%s) returns (%s)`", rpc.MethodName, rpc.RequestType, rpc.ResponseType)
			if rpc.Comment != "" {
				fmt.Fprintf(&summary, " — %s", rpc.Comment)
			}
			summary.WriteString("\n")
		}
	}
	for _, msg := range pf.Messages {
		fmt.Fprintf(&summary, "\n### Message `%s`\n", msg.FullName)
		for _, f := range msg.Fields {
			fmt.Fprintf(&summary, "- `%s %s = %d`\n", f.Type, f.Name, f.Tag)
		}
	}

	sum := sha256.Sum256([]byte(summary.String()))
	docs = append(docs, IndexedDocument{
		RepoSlug:      repoSlug,
		CommitSHA:     commitSHA,
		LogicalID:     fileNodeID,
		FilePath:      pf.FilePath,
		Layer:         "service",
		Subsystem:     strings.TrimSpace(defaultSubsys),
		Service:       repoSlug,
		DocKind:       "contract",
		Status:        "active",
		Title:         pf.FilePath,
		ContentMD:     summary.String(),
		ContentSHA256: hex.EncodeToString(sum[:]),
	})
	chunks = append(chunks, IndexedChunk{
		LogicalID:   fileNodeID,
		RepoSlug:    repoSlug,
		CommitSHA:   commitSHA,
		SectionID:   "proto-overview",
		HeadingPath: pf.FilePath,
		ChunkIndex:  0,
		Content:     strings.TrimSpace(summary.String()),
		TokenCount:  refdoc.EstimateTextTokens(summary.String()),
	})

	nodes = append(nodes, GraphNode{
		RepoSlug:  repoSlug,
		CommitSHA: commitSHA,
		NodeID:    fileNodeID,
		NodeType:  "contract",
		Name:      pf.FilePath,
		Layer:     "service",
		Subsystem: strings.TrimSpace(defaultSubsys),
		FilePath:  pf.FilePath,
		Metadata:  map[string]any{"package": pf.Package, "kind": "proto_file"},
	})

	for _, imp := range pf.Imports {
		impClean := strings.TrimSpace(imp)
		if impClean == "" {
			continue
		}
		edges = append(edges, GraphEdge{
			RepoSlug:   repoSlug,
			CommitSHA:  commitSHA,
			FromNodeID: fileNodeID,
			ToNodeID:   "contract://proto/import/" + impClean,
			EdgeType:   "imports",
			Metadata:   map[string]any{"raw_import": impClean},
		})
	}

	for _, svc := range pf.Services {
		svcNodeID := "contract://proto/" + svc.FullName
		nodes = append(nodes, GraphNode{
			RepoSlug:  repoSlug,
			CommitSHA: commitSHA,
			NodeID:    svcNodeID,
			NodeType:  "contract",
			Name:      svc.FullName,
			Layer:     "service",
			Subsystem: strings.TrimSpace(defaultSubsys),
			FilePath:  pf.FilePath,
			Metadata:  map[string]any{"service_name": svc.Name, "rpc_count": len(svc.RPCs)},
		})
		edges = append(edges, GraphEdge{
			RepoSlug:   repoSlug,
			CommitSHA:  commitSHA,
			FromNodeID: fileNodeID,
			ToNodeID:   svcNodeID,
			EdgeType:   "defines_contract",
			Metadata:   map[string]any{"file_path": pf.FilePath},
		})
	}

	return docs, chunks, nodes, edges
}

func listProtoFiles(rootDir string) ([]string, error) {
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
		if !strings.HasSuffix(strings.ToLower(d.Name()), ".proto") {
			return nil
		}
		rel, err := filepath.Rel(rootDir, fullPath)
		if err != nil {
			return err
		}
		posixRel := filepath.ToSlash(rel)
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
