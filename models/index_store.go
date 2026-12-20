package models

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"

	"gorm.io/datatypes"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

const rrfK = 60.0

// IndexSearchFilter 描述混合检索查询条件。
type IndexSearchFilter struct {
	Query       string
	QueryVector []float32
	Release     string
	Subsystem   string
	Layer       string
	DocKind     string
	TopK        int
}

// IndexSearchHit 描述单条 RRF 混合检索结果。
type IndexSearchHit struct {
	LogicalID   string  `json:"logical_id"`
	RepoSlug    string  `json:"repo_slug"`
	CommitSHA   string  `json:"commit_sha"`
	Title       string  `json:"title"`
	HeadingPath string  `json:"heading_path"`
	SectionID   string  `json:"section_id"`
	DocKind     string  `json:"doc_kind"`
	Subsystem   string  `json:"subsystem"`
	Layer       string  `json:"layer"`
	SILLevel    string  `json:"sil_level,omitempty"`
	Score       float64 `json:"score"`
	Snippet     string  `json:"snippet"`
}

// GraphTraceFilter 描述 Recursive CTE 多跳追踪入参。
type GraphTraceFilter struct {
	TargetID  string
	Release   string
	Direction string // upstream | downstream | both
	MaxHops   int
}

// GraphTraceNode 描述图谱追踪命中的节点。
type GraphTraceNode struct {
	NodeID    string `json:"node_id"`
	NodeType  string `json:"node_type"`
	Name      string `json:"name"`
	RepoSlug  string `json:"repo_slug"`
	CommitSHA string `json:"commit_sha"`
	Layer     string `json:"layer"`
	Subsystem string `json:"subsystem"`
	SILLevel  string `json:"sil_level,omitempty"`
	FilePath  string `json:"file_path,omitempty"`
	Depth     int    `json:"depth"`
}

// GraphTraceEdge 描述图谱追踪经过的边。
type GraphTraceEdge struct {
	FromNodeID string `json:"from_node_id"`
	ToNodeID   string `json:"to_node_id"`
	EdgeType   string `json:"edge_type"`
	Depth      int    `json:"depth"`
}

// GraphTraceResult 汇总多跳追踪结果。
type GraphTraceResult struct {
	TargetID  string           `json:"target_id"`
	Release   string           `json:"release,omitempty"`
	Direction string           `json:"direction"`
	MaxHops   int              `json:"max_hops"`
	Nodes     []GraphTraceNode `json:"nodes"`
	Edges     []GraphTraceEdge `json:"edges"`
}

// IndexDocumentReadResult 描述按逻辑 ID 读取文档或指定切片的返回值。
type IndexDocumentReadResult struct {
	LogicalID string   `json:"logical_id"`
	RepoSlug  string   `json:"repo_slug"`
	CommitSHA string   `json:"commit_sha"`
	FilePath  string   `json:"file_path"`
	Title     string   `json:"title"`
	Layer     string   `json:"layer"`
	Subsystem string   `json:"subsystem"`
	DocKind   string   `json:"doc_kind"`
	Status    string   `json:"status"`
	Owner     string   `json:"owner"`
	SILLevel  string   `json:"sil_level,omitempty"`
	DependsOn []string `json:"depends_on,omitempty"`
	CodePaths []string `json:"code_paths,omitempty"`
	SectionID string   `json:"section_id,omitempty"`
	Content   string   `json:"content"`
}

// IndexStore 提供 PostgreSQL 只读索引与轻量图谱存储操作（自动支持 pgvector 与 JSON 向量优雅降级）。
type IndexStore struct {
	db              *gorm.DB
	pgvectorEnabled bool
	vectorDim       int
}

// NewIndexStore 构造索引层仓储。
func NewIndexStore(db *gorm.DB, pgvectorEnabled bool) *IndexStore {
	return &IndexStore{
		db:              db,
		pgvectorEnabled: pgvectorEnabled,
	}
}

// PGVectorEnabled 返回当前实例是否已启用原生 pgvector 扩展。
func (s *IndexStore) PGVectorEnabled() bool {
	return s.pgvectorEnabled
}

// EnsureVectorColumn 当 pgvector 可用时幂等添加 embedding_vec vector(dim) 列。
func (s *IndexStore) EnsureVectorColumn(ctx context.Context, dim int) error {
	if !s.pgvectorEnabled || dim <= 0 {
		return nil
	}
	table := (IndexChunk{}).TableName()
	sqlStmt := fmt.Sprintf("ALTER TABLE %s ADD COLUMN IF NOT EXISTS embedding_vec vector(%d)", table, dim)
	if err := s.db.WithContext(ctx).Exec(sqlStmt).Error; err != nil {
		return fmt.Errorf("添加 pgvector 列 embedding_vec 失败: %w", err)
	}
	s.vectorDim = dim
	return nil
}

// ReplaceRepoSnapshot 在单个事务内幂等替换 (repo_slug, commit_sha) 的全部文档、切片、节点与边。
func (s *IndexStore) ReplaceRepoSnapshot(
	ctx context.Context,
	repoSlug, commitSHA string,
	docs []IndexDocument,
	chunks []IndexChunk,
	nodes []GraphNode,
	edges []GraphEdge,
) error {
	repoSlug = strings.TrimSpace(repoSlug)
	commitSHA = strings.TrimSpace(commitSHA)
	if repoSlug == "" || commitSHA == "" {
		return fmt.Errorf("repo_slug 与 commit_sha 不能为空")
	}

	// 若本次切片包含向量且启用了 pgvector，提前确保向量列存在
	if s.pgvectorEnabled && s.vectorDim == 0 {
		for _, ch := range chunks {
			if ch.EmbeddingDim > 0 {
				if err := s.EnsureVectorColumn(ctx, ch.EmbeddingDim); err != nil {
					return err
				}
				break
			}
		}
	}

	return s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Where("repo_slug = ? AND commit_sha = ?", repoSlug, commitSHA).Delete(&IndexChunk{}).Error; err != nil {
			return err
		}
		if err := tx.Where("repo_slug = ? AND commit_sha = ?", repoSlug, commitSHA).Delete(&IndexDocument{}).Error; err != nil {
			return err
		}
		if err := tx.Where("repo_slug = ? AND commit_sha = ?", repoSlug, commitSHA).Delete(&GraphEdge{}).Error; err != nil {
			return err
		}
		if err := tx.Where("repo_slug = ? AND commit_sha = ?", repoSlug, commitSHA).Delete(&GraphNode{}).Error; err != nil {
			return err
		}

		docIDByLogical := make(map[string]uint, len(docs))
		for i := range docs {
			docs[i].RepoSlug = repoSlug
			docs[i].CommitSHA = commitSHA
			if err := tx.Create(&docs[i]).Error; err != nil {
				return err
			}
			docIDByLogical[docs[i].LogicalID] = docs[i].ID
		}

		chunkTable := (IndexChunk{}).TableName()
		for i := range chunks {
			chunks[i].RepoSlug = repoSlug
			chunks[i].CommitSHA = commitSHA
			chunks[i].DocumentID = docIDByLogical[chunks[i].LogicalID]
			if err := tx.Create(&chunks[i]).Error; err != nil {
				return err
			}
			if s.pgvectorEnabled && s.vectorDim > 0 && chunks[i].EmbeddingDim == s.vectorDim && len(chunks[i].EmbeddingJSON) > 2 {
				var vec []float32
				if json.Unmarshal(chunks[i].EmbeddingJSON, &vec) == nil && len(vec) == s.vectorDim {
					lit := formatPGVectorLiteral(vec)
					if err := tx.Exec(fmt.Sprintf("UPDATE %s SET embedding_vec = ?::vector WHERE id = ?", chunkTable), lit, chunks[i].ID).Error; err != nil {
						return err
					}
				}
			}
		}

		for i := range nodes {
			nodes[i].RepoSlug = repoSlug
			nodes[i].CommitSHA = commitSHA
		}
		if len(nodes) > 0 {
			if err := tx.CreateInBatches(&nodes, 100).Error; err != nil {
				return err
			}
		}

		for i := range edges {
			edges[i].RepoSlug = repoSlug
			edges[i].CommitSHA = commitSHA
		}
		if len(edges) > 0 {
			if err := tx.CreateInBatches(&edges, 100).Error; err != nil {
				return err
			}
		}
		return nil
	})
}

// UpsertReleaseManifest 事务内幂等写入整机发版清单及其仓-Commit 锁定映射。
func (s *IndexStore) UpsertReleaseManifest(ctx context.Context, manifest ReleaseManifest, refs []ReleaseManifestRef) error {
	rel := strings.TrimSpace(manifest.ReleaseVersion)
	if rel == "" {
		return fmt.Errorf("release_version 不能为空")
	}
	manifest.ReleaseVersion = rel
	return s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Clauses(clause.OnConflict{
			Columns:   []clause.Column{{Name: "release_version"}},
			DoUpdates: clause.AssignmentColumns([]string{"frozen_at", "source_commit", "manifest_json", "updated_at"}),
		}).Create(&manifest).Error; err != nil {
			return err
		}
		if err := tx.Where("release_version = ?", rel).Delete(&ReleaseManifestRef{}).Error; err != nil {
			return err
		}
		for i := range refs {
			refs[i].ReleaseVersion = rel
		}
		if len(refs) > 0 {
			if err := tx.CreateInBatches(&refs, 100).Error; err != nil {
				return err
			}
		}
		return nil
	})
}

// UpsertGlossaryTerms 幂等写入工控术语同义词典。
func (s *IndexStore) UpsertGlossaryTerms(ctx context.Context, terms []GlossaryTerm) error {
	if len(terms) == 0 {
		return nil
	}
	return s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		for i := range terms {
			terms[i].Canonical = strings.TrimSpace(terms[i].Canonical)
			if terms[i].Canonical == "" {
				continue
			}
			if err := tx.Clauses(clause.OnConflict{
				Columns:   []clause.Column{{Name: "canonical"}},
				DoUpdates: clause.AssignmentColumns([]string{"aliases_json", "domain", "description", "updated_at"}),
			}).Create(&terms[i]).Error; err != nil {
				return err
			}
		}
		return nil
	})
}

// ExpandQueryWithGlossary 利用工控术语词典扩展同义词（如 "STO" -> ["STO", "急停", "E-Stop"]）。
func (s *IndexStore) ExpandQueryWithGlossary(ctx context.Context, query string) ([]string, error) {
	qTrim := strings.TrimSpace(query)
	if qTrim == "" {
		return nil, nil
	}
	var all []GlossaryTerm
	if err := s.db.WithContext(ctx).Find(&all).Error; err != nil {
		return []string{qTrim}, nil
	}

	seen := map[string]bool{strings.ToLower(qTrim): true}
	expanded := []string{qTrim}
	qLower := strings.ToLower(qTrim)

	addTerm := func(t string) {
		t = strings.TrimSpace(t)
		key := strings.ToLower(t)
		if t == "" || seen[key] {
			return
		}
		seen[key] = true
		expanded = append(expanded, t)
	}

	for _, gt := range all {
		var aliases []string
		_ = json.Unmarshal(gt.AliasesJSON, &aliases)
		matched := strings.Contains(qLower, strings.ToLower(gt.Canonical)) || strings.Contains(strings.ToLower(gt.Canonical), qLower)
		if !matched {
			for _, a := range aliases {
				al := strings.ToLower(strings.TrimSpace(a))
				if al != "" && (strings.Contains(qLower, al) || strings.Contains(al, qLower)) {
					matched = true
					break
				}
			}
		}
		if matched {
			addTerm(gt.Canonical)
			for _, a := range aliases {
				addTerm(a)
			}
		}
	}
	return expanded, nil
}

// SearchChunksHybrid 执行带 Release Manifest 基线锁定、术语同义词扩展、词法 + 向量 RRF 融合的混合检索。
func (s *IndexStore) SearchChunksHybrid(ctx context.Context, filter IndexSearchFilter) ([]IndexSearchHit, []string, error) {
	topK := filter.TopK
	if topK <= 0 {
		topK = 8
	}
	if topK > 30 {
		topK = 30
	}

	terms, err := s.ExpandQueryWithGlossary(ctx, filter.Query)
	if err != nil {
		return nil, nil, err
	}
	if len(terms) == 0 {
		return []IndexSearchHit{}, terms, nil
	}

	type chunkRow struct {
		ID            uint
		LogicalID     string
		RepoSlug      string
		CommitSHA     string
		Title         string
		HeadingPath   string
		SectionID     string
		DocKind       string
		Subsystem     string
		Layer         string
		SILLevel      string
		Content       string
		EmbeddingDim  int
		EmbeddingJSON datatypes.JSON
	}

	chunkTable := (IndexChunk{}).TableName()
	docTable := (IndexDocument{}).TableName()
	manifestTable := (ReleaseManifestRef{}).TableName()

	var whereClauses []string
	var args []any

	if rel := strings.TrimSpace(filter.Release); rel != "" {
		whereClauses = append(whereClauses, fmt.Sprintf("EXISTS (SELECT 1 FROM %s r WHERE r.release_version = ? AND r.repo_slug = c.repo_slug AND r.commit_sha = c.commit_sha)", manifestTable))
		args = append(args, rel)
	} else {
		// 未指定 release 时按各仓最新写入文档的 commit_sha 过滤
		whereClauses = append(whereClauses, fmt.Sprintf("c.commit_sha = (SELECT d2.commit_sha FROM %s d2 WHERE d2.repo_slug = c.repo_slug ORDER BY d2.updated_at DESC, d2.id DESC LIMIT 1)", docTable))
	}
	if sub := strings.TrimSpace(filter.Subsystem); sub != "" {
		whereClauses = append(whereClauses, "d.subsystem = ?")
		args = append(args, sub)
	}
	if lay := strings.TrimSpace(filter.Layer); lay != "" {
		whereClauses = append(whereClauses, "d.layer = ?")
		args = append(args, lay)
	}
	if dk := strings.TrimSpace(filter.DocKind); dk != "" {
		whereClauses = append(whereClauses, "d.doc_kind = ?")
		args = append(args, dk)
	}

	baseSQL := fmt.Sprintf(
		"SELECT c.id, c.logical_id, c.repo_slug, c.commit_sha, d.title, c.heading_path, c.section_id, d.doc_kind, d.subsystem, d.layer, d.sil_level, c.content, c.embedding_dim, c.embedding_json FROM %s c JOIN %s d ON d.id = c.document_id",
		chunkTable, docTable,
	)
	if len(whereClauses) > 0 {
		baseSQL += " WHERE " + strings.Join(whereClauses, " AND ")
	}

	var rows []chunkRow
	if err := s.db.WithContext(ctx).Raw(baseSQL, args...).Scan(&rows).Error; err != nil {
		return nil, terms, fmt.Errorf("查询索引切片失败: %w", err)
	}
	if len(rows) == 0 {
		return []IndexSearchHit{}, terms, nil
	}

	// 1. 词法排名（结合同义词扩展、标题加权）
	type scoredID struct {
		idx   int
		score float64
	}
	var lexList []scoredID
	for i, r := range rows {
		hayHead := strings.ToLower(r.Title + " " + r.HeadingPath)
		hayBody := strings.ToLower(r.Content)
		var lexScore float64
		for ti, term := range terms {
			tl := strings.ToLower(term)
			weight := 1.0
			if ti == 0 {
				weight = 1.5
			}
			if strings.Contains(hayHead, tl) {
				lexScore += 3.0 * weight
			}
			if cnt := strings.Count(hayBody, tl); cnt > 0 {
				lexScore += float64(cnt) * weight
			}
		}
		if lexScore > 0 {
			lexList = append(lexList, scoredID{idx: i, score: lexScore})
		}
	}
	sort.Slice(lexList, func(i, j int) bool { return lexList[i].score > lexList[j].score })

	// 2. 向量排名（pgvector 可用走原生 SQL <=>；否则走 JSON 余弦回退）
	var vecList []scoredID
	if len(filter.QueryVector) > 0 {
		if s.pgvectorEnabled && s.vectorDim > 0 && len(filter.QueryVector) == s.vectorDim {
			vecIDRank, vErr := s.searchVectorPG(ctx, filter, whereClauses, args, topK*3)
			if vErr == nil {
				rowIdxByID := make(map[uint]int, len(rows))
				for i, r := range rows {
					rowIdxByID[r.ID] = i
				}
				for _, item := range vecIDRank {
					if idx, ok := rowIdxByID[item.id]; ok {
						vecList = append(vecList, scoredID{idx: idx, score: item.sim})
					}
				}
			}
		}
		if len(vecList) == 0 {
			for i, r := range rows {
				if len(r.EmbeddingJSON) <= 2 {
					continue
				}
				var vec []float32
				if json.Unmarshal(r.EmbeddingJSON, &vec) != nil || len(vec) != len(filter.QueryVector) {
					continue
				}
				sim := cosineSimilarity(filter.QueryVector, vec)
				if sim > 0 {
					vecList = append(vecList, scoredID{idx: i, score: sim})
				}
			}
			sort.Slice(vecList, func(i, j int) bool { return vecList[i].score > vecList[j].score })
		}
	}

	// 3. RRF 融合排序
	rrfScores := make(map[int]float64)
	for rank, item := range lexList {
		rrfScores[item.idx] += 1.0 / (rrfK + float64(rank+1))
	}
	for rank, item := range vecList {
		rrfScores[item.idx] += 1.0 / (rrfK + float64(rank+1))
	}
	if len(rrfScores) == 0 {
		return []IndexSearchHit{}, terms, nil
	}

	fused := make([]scoredID, 0, len(rrfScores))
	for idx, sc := range rrfScores {
		fused = append(fused, scoredID{idx: idx, score: sc})
	}
	sort.Slice(fused, func(i, j int) bool {
		if fused[i].score == fused[j].score {
			return rows[fused[i].idx].ID < rows[fused[j].idx].ID
		}
		return fused[i].score > fused[j].score
	})
	if len(fused) > topK {
		fused = fused[:topK]
	}

	hits := make([]IndexSearchHit, 0, len(fused))
	for _, item := range fused {
		r := rows[item.idx]
		snippet := strings.TrimSpace(r.Content)
		if runes := []rune(snippet); len(runes) > 360 {
			snippet = string(runes[:360]) + "..."
		}
		hits = append(hits, IndexSearchHit{
			LogicalID:   r.LogicalID,
			RepoSlug:    r.RepoSlug,
			CommitSHA:   r.CommitSHA,
			Title:       r.Title,
			HeadingPath: r.HeadingPath,
			SectionID:   r.SectionID,
			DocKind:     r.DocKind,
			Subsystem:   r.Subsystem,
			Layer:       r.Layer,
			SILLevel:    r.SILLevel,
			Score:       item.score,
			Snippet:     snippet,
		})
	}
	return hits, terms, nil
}

type vecRankItem struct {
	id  uint
	sim float64
}

func (s *IndexStore) searchVectorPG(ctx context.Context, filter IndexSearchFilter, whereClauses []string, baseArgs []any, limit int) ([]vecRankItem, error) {
	chunkTable := (IndexChunk{}).TableName()
	docTable := (IndexDocument{}).TableName()
	lit := formatPGVectorLiteral(filter.QueryVector)

	conds := append([]string{"c.embedding_vec IS NOT NULL"}, whereClauses...)
	sqlStr := fmt.Sprintf(
		"SELECT c.id, (1 - (c.embedding_vec <=> ?::vector)) AS sim FROM %s c JOIN %s d ON d.id = c.document_id WHERE %s ORDER BY c.embedding_vec <=> ?::vector ASC LIMIT ?",
		chunkTable, docTable, strings.Join(conds, " AND "),
	)
	args := make([]any, 0, len(baseArgs)+3)
	args = append(args, lit)
	args = append(args, baseArgs...)
	args = append(args, lit, limit)

	var out []vecRankItem
	if err := s.db.WithContext(ctx).Raw(sqlStr, args...).Scan(&out).Error; err != nil {
		return nil, err
	}
	return out, nil
}

// TraceGraphImpact 使用 PostgreSQL 原生 WITH RECURSIVE CTE 执行 1-5 跳环路防护影响面追踪。
func (s *IndexStore) TraceGraphImpact(ctx context.Context, req GraphTraceFilter) (*GraphTraceResult, error) {
	targetID := strings.TrimSpace(req.TargetID)
	if targetID == "" {
		return nil, fmt.Errorf("target_id 不能为空")
	}
	direction := strings.ToLower(strings.TrimSpace(req.Direction))
	if direction == "" {
		direction = "both"
	}
	maxHops := req.MaxHops
	if maxHops <= 0 {
		maxHops = 3
	}
	if maxHops > 5 {
		maxHops = 5
	}

	edgeTable := (GraphEdge{}).TableName()
	nodeTable := (GraphNode{}).TableName()
	manifestTable := (ReleaseManifestRef{}).TableName()

	edgeFilter := ""
	var scopeArgs []any
	if rel := strings.TrimSpace(req.Release); rel != "" {
		edgeFilter = fmt.Sprintf("EXISTS (SELECT 1 FROM %s r WHERE r.release_version = ? AND r.repo_slug = e.repo_slug AND r.commit_sha = e.commit_sha)", manifestTable)
		scopeArgs = append(scopeArgs, rel)
	} else {
		edgeFilter = fmt.Sprintf("e.commit_sha = (SELECT n2.commit_sha FROM %s n2 WHERE n2.repo_slug = e.repo_slug ORDER BY n2.id DESC LIMIT 1)", nodeTable)
	}

	// 构建有向/无向活跃边集
	var edgeCTE string
	switch direction {
	case "upstream":
		// 反向：谁依赖了 target_id（from 依赖 to，所以沿着 to -> from 向上追踪受影响方）
		edgeCTE = fmt.Sprintf("SELECT e.to_node_id AS src, e.from_node_id AS dst, e.from_node_id AS orig_from, e.to_node_id AS orig_to, e.edge_type FROM %s e WHERE %s", edgeTable, edgeFilter)
	case "downstream":
		edgeCTE = fmt.Sprintf("SELECT e.from_node_id AS src, e.to_node_id AS dst, e.from_node_id AS orig_from, e.to_node_id AS orig_to, e.edge_type FROM %s e WHERE %s", edgeTable, edgeFilter)
	default: // both
		edgeCTE = fmt.Sprintf(
			"SELECT e.from_node_id AS src, e.to_node_id AS dst, e.from_node_id AS orig_from, e.to_node_id AS orig_to, e.edge_type FROM %s e WHERE %s "+
				"UNION SELECT e.to_node_id AS src, e.from_node_id AS dst, e.from_node_id AS orig_from, e.to_node_id AS orig_to, e.edge_type FROM %s e WHERE %s",
			edgeTable, edgeFilter, edgeTable, edgeFilter,
		)
	}

	cteArgs := make([]any, 0, len(scopeArgs)*2+2)
	cteArgs = append(cteArgs, scopeArgs...)
	if direction == "both" {
		cteArgs = append(cteArgs, scopeArgs...)
	}
	cteArgs = append(cteArgs, targetID, maxHops)

	type rawEdgeRow struct {
		Src      string
		Dst      string
		OrigFrom string
		OrigTo   string
		EdgeType string
		Depth    int
	}
	traceSQL := fmt.Sprintf(`
WITH RECURSIVE active_edges AS (
  %s
), walk AS (
  SELECT ae.src, ae.dst, ae.orig_from, ae.orig_to, ae.edge_type, 1 AS depth, ARRAY[ae.src, ae.dst]::text[] AS path
  FROM active_edges ae
  WHERE ae.src = ?
  UNION ALL
  SELECT ae.src, ae.dst, ae.orig_from, ae.orig_to, ae.edge_type, w.depth + 1 AS depth, w.path || ae.dst
  FROM active_edges ae
  JOIN walk w ON ae.src = w.dst
  WHERE w.depth < ? AND NOT (ae.dst = ANY(w.path))
)
SELECT DISTINCT src, dst, orig_from, orig_to, edge_type, depth FROM walk ORDER BY depth ASC
`, edgeCTE)

	var rawEdges []rawEdgeRow
	if err := s.db.WithContext(ctx).Raw(traceSQL, cteArgs...).Scan(&rawEdges).Error; err != nil {
		return nil, fmt.Errorf("执行 Recursive CTE 影响面追踪失败: %w", err)
	}

	nodeDepth := map[string]int{targetID: 0}
	edges := make([]GraphTraceEdge, 0, len(rawEdges))
	seenEdge := make(map[string]bool)
	for _, re := range rawEdges {
		if prev, ok := nodeDepth[re.Dst]; !ok || re.Depth < prev {
			nodeDepth[re.Dst] = re.Depth
		}
		ek := re.OrigFrom + "|" + re.OrigTo + "|" + re.EdgeType
		if !seenEdge[ek] {
			seenEdge[ek] = true
			edges = append(edges, GraphTraceEdge{
				FromNodeID: re.OrigFrom,
				ToNodeID:   re.OrigTo,
				EdgeType:   re.EdgeType,
				Depth:      re.Depth,
			})
		}
	}

	nodeIDs := make([]string, 0, len(nodeDepth))
	for id := range nodeDepth {
		nodeIDs = append(nodeIDs, id)
	}
	sort.Strings(nodeIDs)

	var dbNodes []GraphNode
	nq := s.db.WithContext(ctx).Table(nodeTable+" n").Where("n.node_id IN ?", nodeIDs)
	if rel := strings.TrimSpace(req.Release); rel != "" {
		nq = nq.Where(fmt.Sprintf("EXISTS (SELECT 1 FROM %s r WHERE r.release_version = ? AND r.repo_slug = n.repo_slug AND r.commit_sha = n.commit_sha)", manifestTable), rel)
	} else {
		nq = nq.Where(fmt.Sprintf("n.commit_sha = (SELECT n2.commit_sha FROM %s n2 WHERE n2.repo_slug = n.repo_slug ORDER BY n2.id DESC LIMIT 1)", nodeTable))
	}
	_ = nq.Find(&dbNodes).Error

	dbNodeMap := make(map[string]GraphNode, len(dbNodes))
	for _, n := range dbNodes {
		dbNodeMap[n.NodeID] = n
	}

	nodes := make([]GraphTraceNode, 0, len(nodeIDs))
	for _, id := range nodeIDs {
		d := nodeDepth[id]
		if n, ok := dbNodeMap[id]; ok {
			nodes = append(nodes, GraphTraceNode{
				NodeID:    n.NodeID,
				NodeType:  n.NodeType,
				Name:      n.Name,
				RepoSlug:  n.RepoSlug,
				CommitSHA: n.CommitSHA,
				Layer:     n.Layer,
				Subsystem: n.Subsystem,
				SILLevel:  n.SILLevel,
				FilePath:  n.FilePath,
				Depth:     d,
			})
		} else {
			nodes = append(nodes, GraphTraceNode{
				NodeID:   id,
				NodeType: "external",
				Name:     id,
				Depth:    d,
			})
		}
	}
	sort.Slice(nodes, func(i, j int) bool {
		if nodes[i].Depth == nodes[j].Depth {
			return nodes[i].NodeID < nodes[j].NodeID
		}
		return nodes[i].Depth < nodes[j].Depth
	})

	return &GraphTraceResult{
		TargetID:  targetID,
		Release:   strings.TrimSpace(req.Release),
		Direction: direction,
		MaxHops:   maxHops,
		Nodes:     nodes,
		Edges:     edges,
	}, nil
}

// GetDocumentByLogicalID 按逻辑 ID + 可选发版基线读取完整文档或指定 section_id 切片。
func (s *IndexStore) GetDocumentByLogicalID(ctx context.Context, logicalID, release, sectionID string) (*IndexDocumentReadResult, error) {
	lid := strings.TrimSpace(logicalID)
	if lid == "" {
		return nil, fmt.Errorf("id 不能为空")
	}

	docTable := (IndexDocument{}).TableName()
	manifestTable := (ReleaseManifestRef{}).TableName()

	var doc IndexDocument
	q := s.db.WithContext(ctx).Table(docTable+" d").Where("d.logical_id = ?", lid)
	if rel := strings.TrimSpace(release); rel != "" {
		q = q.Where(fmt.Sprintf("EXISTS (SELECT 1 FROM %s r WHERE r.release_version = ? AND r.repo_slug = d.repo_slug AND r.commit_sha = d.commit_sha)", manifestTable), rel)
	}
	err := q.Order("d.updated_at DESC, d.id DESC").First(&doc).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, fmt.Errorf("未找到逻辑 ID 为 %q 的索引文档", lid)
	}
	if err != nil {
		return nil, err
	}

	content := doc.ContentMD
	secID := strings.TrimSpace(sectionID)
	if secID != "" {
		var ch IndexChunk
		cErr := s.db.WithContext(ctx).
			Where("document_id = ? AND section_id = ?", doc.ID, secID).
			First(&ch).Error
		if errors.Is(cErr, gorm.ErrRecordNotFound) {
			return nil, fmt.Errorf("文档 %q 中未找到章节 section_id=%q", lid, secID)
		}
		if cErr != nil {
			return nil, cErr
		}
		content = ch.Content
	}

	var deps, paths []string
	_ = json.Unmarshal(doc.DependsOnJSON, &deps)
	_ = json.Unmarshal(doc.CodePathsJSON, &paths)

	return &IndexDocumentReadResult{
		LogicalID: doc.LogicalID,
		RepoSlug:  doc.RepoSlug,
		CommitSHA: doc.CommitSHA,
		FilePath:  doc.FilePath,
		Title:     doc.Title,
		Layer:     doc.Layer,
		Subsystem: doc.Subsystem,
		DocKind:   doc.DocKind,
		Status:    doc.Status,
		Owner:     doc.Owner,
		SILLevel:  doc.SILLevel,
		DependsOn: deps,
		CodePaths: paths,
		SectionID: secID,
		Content:   content,
	}, nil
}

func cosineSimilarity(a, b []float32) float64 {
	if len(a) == 0 || len(a) != len(b) {
		return 0
	}
	var dot, normA, normB float64
	for i := range a {
		fa := float64(a[i])
		fb := float64(b[i])
		dot += fa * fb
		normA += fa * fa
		normB += fb * fb
	}
	if normA == 0 || normB == 0 {
		return 0
	}
	return dot / (math.Sqrt(normA) * math.Sqrt(normB))
}

func formatPGVectorLiteral(vec []float32) string {
	var sb strings.Builder
	sb.WriteByte('[')
	for i, v := range vec {
		if i > 0 {
			sb.WriteByte(',')
		}
		sb.WriteString(strconv.FormatFloat(float64(v), 'f', -1, 32))
	}
	sb.WriteByte(']')
	return sb.String()
}
