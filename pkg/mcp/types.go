package mcp

import "context"

// SearchRequest 描述 MCP search_architecture 工具入参。
type SearchRequest struct {
	Query     string `json:"query"`
	Release   string `json:"release,omitempty"`
	Subsystem string `json:"subsystem,omitempty"`
	Layer     string `json:"layer,omitempty"`
	DocKind   string `json:"doc_kind,omitempty"`
	TopK      int    `json:"top_k,omitempty"`
}

// SearchHit 描述单条跨仓混合检索命中项。
type SearchHit struct {
	LogicalID   string  `json:"id"`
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

// SearchResponse 描述 search_architecture 输出。
type SearchResponse struct {
	Query         string      `json:"query"`
	Release       string      `json:"release,omitempty"`
	ExpandedTerms []string    `json:"expanded_terms,omitempty"`
	Hits          []SearchHit `json:"hits"`
}

// TraceImpactRequest 描述 MCP trace_impact 工具入参。
type TraceImpactRequest struct {
	TargetID  string `json:"target_id"`
	Release   string `json:"release,omitempty"`
	Direction string `json:"direction,omitempty"` // upstream | downstream | both
	MaxHops   int    `json:"max_hops,omitempty"`  // 默认 3，硬上限 5
}

// TraceNode 描述影响面图谱节点。
type TraceNode struct {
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

// TraceEdge 描述影响面图谱边。
type TraceEdge struct {
	FromNodeID string `json:"from_node_id"`
	ToNodeID   string `json:"to_node_id"`
	EdgeType   string `json:"edge_type"`
	Depth      int    `json:"depth"`
}

// TraceImpactResponse 描述 trace_impact 输出。
type TraceImpactResponse struct {
	TargetID  string      `json:"target_id"`
	Release   string      `json:"release,omitempty"`
	Direction string      `json:"direction"`
	MaxHops   int         `json:"max_hops"`
	Nodes     []TraceNode `json:"nodes"`
	Edges     []TraceEdge `json:"edges"`
}

// ReadDocRequest 描述 MCP read_doc 工具入参。
type ReadDocRequest struct {
	ID        string `json:"id"`
	Release   string `json:"release,omitempty"`
	SectionID string `json:"section_id,omitempty"`
}

// ReadDocResponse 描述 read_doc 输出。
type ReadDocResponse struct {
	LogicalID string   `json:"id"`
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

// KnowledgeBackend 抽象 MCP 3 个核心只读工具的数据后端接口（零 DB 耦合）。
type KnowledgeBackend interface {
	SearchArchitecture(ctx context.Context, req SearchRequest) (*SearchResponse, error)
	TraceImpact(ctx context.Context, req TraceImpactRequest) (*TraceImpactResponse, error)
	ReadDoc(ctx context.Context, req ReadDocRequest) (*ReadDocResponse, error)
}
