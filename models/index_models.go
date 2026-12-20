package models

import (
	"fmt"
	"log"
	"time"

	"code-archdoc/config"

	"gorm.io/datatypes"
	"gorm.io/gorm"
)

// IndexDocument 索引层文档与契约主表（ADR-13：独立于 v1 22 张表，可随时从 Git 全量重建）。
type IndexDocument struct {
	ID              uint           `gorm:"primaryKey" json:"id"`
	RepoSlug        string         `gorm:"size:128;not null;uniqueIndex:idx_archdoc_idx_doc_uniq,priority:1;index" json:"repo_slug"`
	CommitSHA       string         `gorm:"size:64;not null;uniqueIndex:idx_archdoc_idx_doc_uniq,priority:2;index" json:"commit_sha"`
	LogicalID       string         `gorm:"size:256;not null;uniqueIndex:idx_archdoc_idx_doc_uniq,priority:3;index" json:"logical_id"`
	FilePath        string         `gorm:"size:512;not null" json:"file_path"`
	Layer           string         `gorm:"size:24;not null;default:'service';index" json:"layer"`
	Subsystem       string         `gorm:"size:128;not null;default:'';index" json:"subsystem"`
	Service         string         `gorm:"size:128;not null;default:''" json:"service"`
	DocKind         string         `gorm:"size:32;not null;default:'architecture';index" json:"doc_kind"`
	Status          string         `gorm:"size:24;not null;default:'active';index" json:"status"`
	Owner           string         `gorm:"size:128;not null;default:''" json:"owner"`
	SILLevel        string         `gorm:"size:32;not null;default:''" json:"sil_level"`
	Title           string         `gorm:"size:255;not null;default:''" json:"title"`
	ContentMD       string         `gorm:"type:text;not null;default:''" json:"content_md"`
	ContentSHA256   string         `gorm:"size:64;not null;default:''" json:"content_sha256"`
	FrontmatterJSON datatypes.JSON `gorm:"type:jsonb;not null;default:'{}'" json:"frontmatter"`
	CodePathsJSON   datatypes.JSON `gorm:"type:jsonb;not null;default:'[]'" json:"code_paths"`
	DependsOnJSON   datatypes.JSON `gorm:"type:jsonb;not null;default:'[]'" json:"depends_on"`
	CreatedAt       time.Time      `json:"created_at"`
	UpdatedAt       time.Time      `json:"updated_at"`
}

func (IndexDocument) TableName() string { return config.TablePrefix + "index_documents" }

// IndexChunk 索引层检索切片表（支撑全文/词法 + pgvector/JSON 向量 RRF 混合检索）。
type IndexChunk struct {
	ID            uint           `gorm:"primaryKey" json:"id"`
	DocumentID    uint           `gorm:"not null;index" json:"document_id"`
	RepoSlug      string         `gorm:"size:128;not null;index:idx_archdoc_idx_chunk_rc,priority:1" json:"repo_slug"`
	CommitSHA     string         `gorm:"size:64;not null;index:idx_archdoc_idx_chunk_rc,priority:2" json:"commit_sha"`
	LogicalID     string         `gorm:"size:256;not null;index" json:"logical_id"`
	SectionID     string         `gorm:"size:128;not null;default:''" json:"section_id"`
	HeadingPath   string         `gorm:"size:512;not null;default:''" json:"heading_path"`
	ChunkIndex    int            `gorm:"not null;default:0" json:"chunk_index"`
	Content       string         `gorm:"type:text;not null;default:''" json:"content"`
	TokenCount    int            `gorm:"not null;default:0" json:"token_count"`
	EmbeddingDim  int            `gorm:"not null;default:0" json:"embedding_dim"`
	EmbeddingJSON datatypes.JSON `gorm:"type:jsonb;not null;default:'[]'" json:"-"`
	CreatedAt     time.Time      `json:"created_at"`
}

func (IndexChunk) TableName() string { return config.TablePrefix + "index_chunks" }

// GraphNode 轻量依赖图谱节点表（doc | contract | service | subsystem）。
type GraphNode struct {
	ID           uint           `gorm:"primaryKey" json:"id"`
	RepoSlug     string         `gorm:"size:128;not null;uniqueIndex:idx_archdoc_graph_node_uniq,priority:1;index:idx_archdoc_graph_node_rc,priority:1" json:"repo_slug"`
	CommitSHA    string         `gorm:"size:64;not null;uniqueIndex:idx_archdoc_graph_node_uniq,priority:2;index:idx_archdoc_graph_node_rc,priority:2" json:"commit_sha"`
	NodeID       string         `gorm:"size:256;not null;uniqueIndex:idx_archdoc_graph_node_uniq,priority:3;index" json:"node_id"`
	NodeType     string         `gorm:"size:32;not null;default:'doc';index" json:"node_type"`
	Name         string         `gorm:"size:255;not null;default:''" json:"name"`
	Layer        string         `gorm:"size:24;not null;default:''" json:"layer"`
	Subsystem    string         `gorm:"size:128;not null;default:''" json:"subsystem"`
	SILLevel     string         `gorm:"size:32;not null;default:''" json:"sil_level"`
	FilePath     string         `gorm:"size:512;not null;default:''" json:"file_path"`
	MetadataJSON datatypes.JSON `gorm:"type:jsonb;not null;default:'{}'" json:"metadata"`
	CreatedAt    time.Time      `json:"created_at"`
}

func (GraphNode) TableName() string { return config.TablePrefix + "graph_nodes" }

// GraphEdge 轻量依赖图谱有向边表（depends_on | imports | defines_contract | covers_path）。
type GraphEdge struct {
	ID           uint           `gorm:"primaryKey" json:"id"`
	RepoSlug     string         `gorm:"size:128;not null;index:idx_archdoc_graph_edge_rc,priority:1" json:"repo_slug"`
	CommitSHA    string         `gorm:"size:64;not null;index:idx_archdoc_graph_edge_rc,priority:2" json:"commit_sha"`
	FromNodeID   string         `gorm:"size:256;not null;index" json:"from_node_id"`
	ToNodeID     string         `gorm:"size:256;not null;index" json:"to_node_id"`
	EdgeType     string         `gorm:"size:32;not null;default:'depends_on';index" json:"edge_type"`
	MetadataJSON datatypes.JSON `gorm:"type:jsonb;not null;default:'{}'" json:"metadata"`
	CreatedAt    time.Time      `json:"created_at"`
}

func (GraphEdge) TableName() string { return config.TablePrefix + "graph_edges" }

// ReleaseManifest 整机发版基线清单主表。
type ReleaseManifest struct {
	ID             uint           `gorm:"primaryKey" json:"id"`
	ReleaseVersion string         `gorm:"size:64;not null;uniqueIndex" json:"release_version"`
	FrozenAt       string         `gorm:"size:64;not null;default:''" json:"frozen_at"`
	SourceCommit   string         `gorm:"size:64;not null;default:''" json:"source_commit"`
	ManifestJSON   datatypes.JSON `gorm:"type:jsonb;not null;default:'{}'" json:"manifest"`
	CreatedAt      time.Time      `json:"created_at"`
	UpdatedAt      time.Time      `json:"updated_at"`
}

func (ReleaseManifest) TableName() string { return config.TablePrefix + "release_manifests" }

// ReleaseManifestRef 整机发版基线与各仓库精确 Commit 的强绑定映射表。
type ReleaseManifestRef struct {
	ID             uint      `gorm:"primaryKey" json:"id"`
	ReleaseVersion string    `gorm:"size:64;not null;uniqueIndex:idx_archdoc_manifest_ref_uniq,priority:1;index" json:"release_version"`
	RepoSlug       string    `gorm:"size:128;not null;uniqueIndex:idx_archdoc_manifest_ref_uniq,priority:2;index" json:"repo_slug"`
	CommitSHA      string    `gorm:"size:64;not null" json:"commit_sha"`
	RepoRole       string    `gorm:"size:32;not null;default:'service'" json:"repo_role"` // arch_system | arch_subsys | service
	CreatedAt      time.Time `json:"created_at"`
}

func (ReleaseManifestRef) TableName() string { return config.TablePrefix + "release_manifest_refs" }

// GlossaryTerm 工控术语同义词典表（消除“急停 / E-Stop / STO”语义鸿沟）。
type GlossaryTerm struct {
	ID          uint           `gorm:"primaryKey" json:"id"`
	Canonical   string         `gorm:"size:128;not null;uniqueIndex" json:"canonical"`
	AliasesJSON datatypes.JSON `gorm:"type:jsonb;not null;default:'[]'" json:"aliases"`
	Domain      string         `gorm:"size:64;not null;default:''" json:"domain"`
	Description string         `gorm:"size:500;not null;default:''" json:"description"`
	CreatedAt   time.Time      `json:"created_at"`
	UpdatedAt   time.Time      `json:"updated_at"`
}

func (GlossaryTerm) TableName() string { return config.TablePrefix + "glossary_terms" }

// IndexModels 返回 ADR-13 索引层与轻量图谱全部 7 张独立 archdoc_* GORM 模型（不混入 v1 AllOwnModels）。
func IndexModels() []any {
	return []any{
		&IndexDocument{},
		&IndexChunk{},
		&GraphNode{},
		&GraphEdge{},
		&ReleaseManifest{},
		&ReleaseManifestRef{},
		&GlossaryTerm{},
	}
}

// SetupIndexSchema 幂等迁移 7 张索引表、GIN 全文索引，并自动探测 pgvector 扩展可用性。
func SetupIndexSchema(db *gorm.DB) (pgvectorAvailable bool, err error) {
	if err := db.AutoMigrate(IndexModels()...); err != nil {
		return false, fmt.Errorf("迁移 archdoc_* 索引层数据表失败: %w", err)
	}

	chunkTable := (IndexChunk{}).TableName()
	ftsSQL := fmt.Sprintf(
		"CREATE INDEX IF NOT EXISTS idx_archdoc_idx_chunks_fts ON %s USING gin (to_tsvector('simple', coalesce(heading_path, '') || ' ' || coalesce(content, '')))",
		chunkTable,
	)
	if execErr := db.Exec(ftsSQL).Error; execErr != nil {
		log.Printf("[%s] 警告: 创建全文检索 GIN 索引未成功（将回退词法匹配）: %v", config.ServiceName, execErr)
	}

	// 自动探测 PostgreSQL pgvector 扩展可用性
	var extCount int64
	if qErr := db.Raw("SELECT count(*) FROM pg_available_extensions WHERE name = 'vector'").Scan(&extCount).Error; qErr == nil && extCount > 0 {
		if extErr := db.Exec("CREATE EXTENSION IF NOT EXISTS vector").Error; extErr == nil {
			pgvectorAvailable = true
		} else {
			log.Printf("[%s] 提示: pgvector 扩展存在但启用失败（降级为 JSON 向量余弦回退）: %v", config.ServiceName, extErr)
		}
	}

	return pgvectorAvailable, nil
}
