package indexer

// IndexedDocument 表示从 Git 仓库抽取出的单篇文档或契约元数据快照（零 DB 依赖）。
type IndexedDocument struct {
	RepoSlug      string
	CommitSHA     string
	LogicalID     string
	FilePath      string
	Layer         string
	Subsystem     string
	Service       string
	DocKind       string
	Status        string
	Owner         string
	SILLevel      string
	Title         string
	ContentMD     string
	ContentSHA256 string
	Frontmatter   map[string]any
	CodePaths     []string
	DependsOn     []string
}

// IndexedChunk 表示可参与全文 + 向量混合检索的文档/契约切片。
type IndexedChunk struct {
	LogicalID    string
	RepoSlug     string
	CommitSHA    string
	SectionID    string
	HeadingPath  string
	ChunkIndex   int
	Content      string
	TokenCount   int
	EmbeddingDim int
	Embedding    []float32
}

// GraphNode 表示轻量依赖图谱中的节点（doc | contract | service | subsystem）。
type GraphNode struct {
	RepoSlug  string
	CommitSHA string
	NodeID    string
	NodeType  string
	Name      string
	Layer     string
	Subsystem string
	SILLevel  string
	FilePath  string
	Metadata  map[string]any
}

// GraphEdge 表示轻量依赖图谱中的有向边（depends_on | imports | defines_contract | covers_path）。
type GraphEdge struct {
	RepoSlug   string
	CommitSHA  string
	FromNodeID string
	ToNodeID   string
	EdgeType   string
	Metadata   map[string]any
}

// RepoIndexSnapshot 汇总单个仓库某一 Commit 抽取出的全量文档、切片与图谱点边。
type RepoIndexSnapshot struct {
	RepoSlug  string
	CommitSHA string
	Documents []IndexedDocument
	Chunks    []IndexedChunk
	Nodes     []GraphNode
	Edges     []GraphEdge
}

// ExtractOptions 配置仓库静态索引抽取参数。
type ExtractOptions struct {
	RepoSlug         string
	CommitSHA        string
	DefaultSubsystem string
	MaxFileBytes     int64
}
