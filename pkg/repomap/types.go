package repomap

// FileInput 描述经服务层安全过滤后的单个仓库文件。
type FileInput struct {
	RelPath  string `json:"rel_path"`
	Language string `json:"language"`
	Size     int64  `json:"size"`
}

// FileReader 是服务层注入的受限只读文件读取函数（路径须已由 SafeJoin 校验）。
type FileReader func(relPath string) ([]byte, error)

// LangStat 记录单语言的聚合统计。
type LangStat struct {
	Files int   `json:"files"`
	LOC   int   `json:"loc"`
	Bytes int64 `json:"bytes"`
}

// FileSummary 记录单个文件的轻量统计。
type FileSummary struct {
	RelPath  string `json:"rel_path"`
	Language string `json:"language"`
	LOC      int    `json:"loc"`
	Size     int64  `json:"size"`
}

// DirSummary 描述单个目录层级的轻量汇总。
type DirSummary struct {
	Path          string              `json:"path"`
	FileCount     int                 `json:"file_count"`
	LOC           int                 `json:"loc"`
	LanguageStats map[string]LangStat `json:"language_stats,omitempty"`
	EntryMarkers  []string            `json:"entry_markers,omitempty"`
}

// SourceSpan 描述源码文件中的 1-based 闭区间位置。
type SourceSpan struct {
	FilePath  string `json:"file_path"`
	LineStart int    `json:"line_start"`
	LineEnd   int    `json:"line_end"`
}

// ParseDiagnostic 记录解析失败诊断（绝不报告为精确已验证）。
type ParseDiagnostic struct {
	FilePath string `json:"file_path"`
	Message  string `json:"message"`
}

// ProtoFileContract 表示纯 Go AST 解析出的单个 .proto 文件精确契约。
type ProtoFileContract struct {
	FilePath           string                 `json:"file_path"`
	Syntax             string                 `json:"syntax"`
	Package            string                 `json:"package,omitempty"`
	Imports            []string               `json:"imports,omitempty"`
	CrosOptions        map[string]string      `json:"cros_options,omitempty"`
	Services           []ProtoServiceContract `json:"services,omitempty"`
	Messages           []ProtoMessageContract `json:"messages,omitempty"`
	Enums              []ProtoEnumContract    `json:"enums,omitempty"`
	Span               SourceSpan             `json:"span"`
	ContentFingerprint string                 `json:"content_fingerprint"`
}

// ProtoServiceContract 表示单个 Proto Service 定义。
type ProtoServiceContract struct {
	Name               string             `json:"name"`
	FullName           string             `json:"full_name"`
	CrosOptions        map[string]string  `json:"cros_options,omitempty"`
	RPCs               []ProtoRPCContract `json:"rpcs,omitempty"`
	Comment            string             `json:"comment,omitempty"`
	Span               SourceSpan         `json:"span"`
	ContentFingerprint string             `json:"content_fingerprint"`
}

// ProtoRPCContract 表示单个 RPC 方法定义。
type ProtoRPCContract struct {
	MethodName         string            `json:"method_name"`
	RequestType        string            `json:"request_type"`
	ResponseType       string            `json:"response_type"`
	ClientStreaming    bool              `json:"client_streaming,omitempty"`
	ServerStreaming    bool              `json:"server_streaming,omitempty"`
	CrosOptions        map[string]string `json:"cros_options,omitempty"`
	Comment            string            `json:"comment,omitempty"`
	Span               SourceSpan        `json:"span"`
	ContentFingerprint string            `json:"content_fingerprint"`
}

// ProtoFieldContract 表示 Proto Message 中的单个字段（含 Repeated/Optional/OneofGroup 属性）。
type ProtoFieldContract struct {
	Name       string `json:"name"`
	Type       string `json:"type"`
	Tag        int    `json:"tag"`
	Repeated   bool   `json:"repeated,omitempty"`
	Optional   bool   `json:"optional,omitempty"`
	OneofGroup string `json:"oneof_group,omitempty"`
	Comment    string `json:"comment,omitempty"`
}

// ProtoMessageContract 表示单个 Proto Message 定义。
type ProtoMessageContract struct {
	Name               string               `json:"name"`
	FullName           string               `json:"full_name"`
	Fields             []ProtoFieldContract `json:"fields,omitempty"`
	Comment            string               `json:"comment,omitempty"`
	Span               SourceSpan           `json:"span"`
	ContentFingerprint string               `json:"content_fingerprint"`
}

// ProtoEnumValue 表示 Proto Enum 单个枚举值。
type ProtoEnumValue struct {
	Name   string `json:"name"`
	Number int    `json:"number"`
}

// ProtoEnumContract 表示单个 Proto Enum 定义。
type ProtoEnumContract struct {
	Name               string           `json:"name"`
	FullName           string           `json:"full_name"`
	Values             []ProtoEnumValue `json:"values,omitempty"`
	Comment            string           `json:"comment,omitempty"`
	Span               SourceSpan       `json:"span"`
	ContentFingerprint string           `json:"content_fingerprint"`
}

// CrossModuleEdge 描述一条轻量跨模块依赖边。
type CrossModuleEdge struct {
	From       string `json:"from"`
	To         string `json:"to"`
	Kind       string `json:"kind"` // proto_import | cmake | gomod | maven | bazel | path_ref
	SourceFile string `json:"source_file"`
	TargetFile string `json:"target_file,omitempty"`
}

// CrossModuleBoundary 描述目标模块的轻量跨模块依赖边界与授权 repo 级白名单（ADR-15 D-1）。
type CrossModuleBoundary struct {
	TargetModule        string            `json:"target_module"`
	OutboundModules     []string          `json:"outbound_modules,omitempty"`
	InboundModules      []string          `json:"inbound_modules,omitempty"`
	Dependencies        []CrossModuleEdge `json:"dependencies,omitempty"`
	AuthorizedRepoFiles []string          `json:"authorized_repo_files,omitempty"`
}

// RepoMap 是 ADR-15 D-1 冻结的纯 Go 轻量仓库地图。
type RepoMap struct {
	ScopePath           string               `json:"scope_path"`
	TotalFiles          int                  `json:"total_files"`
	TotalLOC            int                  `json:"total_loc"`
	SkippedFiles        int                  `json:"skipped_files"`
	SkippedNoiseSummary map[string]int       `json:"skipped_noise_summary,omitempty"`
	LanguageStats       map[string]LangStat  `json:"language_stats"`
	Directories         []DirSummary         `json:"directories"`
	EntryMarkers        []string             `json:"entry_markers,omitempty"`
	Files               []FileSummary        `json:"files,omitempty"`
	ProtoContracts      []ProtoFileContract  `json:"proto_contracts,omitempty"`
	CrossModuleBoundary *CrossModuleBoundary `json:"cross_module_boundary,omitempty"`
	ParseDiagnostics    []ParseDiagnostic    `json:"parse_diagnostics,omitempty"`
}
