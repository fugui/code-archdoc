package config

import (
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"

	"code-common/backend/configutil"
	commonModels "code-common/backend/models"

	"gopkg.in/yaml.v3"
)

// 模块级核心元数据常量（集中声明，便于 scripts/init-module.sh 或手工派生时一站式替换）
const (
	ModuleKey   = "archdoc"
	ServiceName = "Code-Archdoc"
	AdminRole   = "archdoc_admin"
	TablePrefix = "archdoc_"
	DefaultPort = ":8100"
)

// AppVersion 构建期版本号（默认 "dev"，与 main.Version 同步，由 Makefile -ldflags 或启动入口注入）
var AppVersion = "dev"

// LLMSection 定义全局 LLM HTTP 客户端配置
type LLMSection struct {
	UserAgent               string `yaml:"user_agent"`                 // 可选自定义访问 LLM 的 User-Agent；留空默认使用 "Code-Archdoc/<version>"
	UserAgentAlias          string `yaml:"user-agent"`                 // 兼容误写为 kebab-case 的 user-agent 键名
	FirstByteTimeoutSeconds int    `yaml:"first_byte_timeout_seconds"` // Native 流式首包超时（默认 90s）
	IdleTimeoutSeconds      int    `yaml:"idle_timeout_seconds"`       // Native 流式帧间空闲超时（默认 60s）
}

// EffectiveFirstByteTimeoutSeconds 返回生效的首包等待超时秒数（默认 90）。
func (s LLMSection) EffectiveFirstByteTimeoutSeconds() int {
	if s.FirstByteTimeoutSeconds <= 0 {
		return 90
	}
	return s.FirstByteTimeoutSeconds
}

// EffectiveIdleTimeoutSeconds 返回生效的流式空闲超时秒数（默认 60）。
func (s LLMSection) EffectiveIdleTimeoutSeconds() int {
	if s.IdleTimeoutSeconds <= 0 {
		return 60
	}
	return s.IdleTimeoutSeconds
}

// DefaultLLMUserAgent 按项目构建版本规则生成默认 User-Agent（"Code-Archdoc/<version>"）。
// 若版本号以 "v"/"V" + 数字开头（如 "v1.0.0"、"v1.2.3-4-g8fce409"），归一化去除前导 "v"；为空则回退 "dev"。
func DefaultLLMUserAgent(version string) string {
	v := strings.TrimSpace(version)
	if v == "" {
		v = "dev"
	} else if len(v) > 1 && (v[0] == 'v' || v[0] == 'V') && v[1] >= '0' && v[1] <= '9' {
		v = v[1:]
	}
	return ServiceName + "/" + v
}

// EffectiveUserAgent 返回最终生效的 LLM 请求 User-Agent（显式配置优先，留空回退为默认版本标识）。
func (s LLMSection) EffectiveUserAgent() string {
	if ua := strings.TrimSpace(s.UserAgent); ua != "" {
		return ua
	}
	if alias := strings.TrimSpace(s.UserAgentAlias); alias != "" {
		return alias
	}
	return DefaultLLMUserAgent(AppVersion)
}

// AuthSection 定义模块认证与独立运行开关配置
type AuthSection struct {
	JWTSecret            string                    `yaml:"jwt_secret"`
	StandaloneMode       bool                      `yaml:"standalone_mode"`
	PasswordLoginEnabled bool                      `yaml:"password_login_enabled"`
	OAuth2               commonModels.OAuth2Config `yaml:"oauth2"`
}

// StorageSection 定义本地受控存储目录、磁盘配额与文件大小阈值配置
type StorageSection struct {
	DataDir             string `yaml:"data_dir"`                // 统一根数据目录，默认 "./data"
	CodesDir            string `yaml:"codes_dir"`               // 可选：指向 code-shield 的共享 codes 目录以复用克隆缓存；留空则使用独立 <data_dir>/sandbox_dir
	SharedWriteEnabled  *bool  `yaml:"shared_write_enabled"`    // 共享 codes_dir 模式下是否允许拉取最新代码及缺失时完整克隆至私有 ref，默认 true；false 时纯只读复用缓存
	PublishDir          string `yaml:"publish_dir"`             // 可选独立覆盖 publish_dir 路径，默认 "<data_dir>/publish_dir"
	SandboxMaxMB        int64  `yaml:"sandbox_max_mb"`          // 默认 20480 (20 GB)
	MaxFileBytes        int64  `yaml:"max_file_bytes"`          // L1 降噪单文件上限，默认 1048576 (1 MB)
	RefDocMaxBytes      int64  `yaml:"ref_doc_max_bytes"`       // 架构参考 Markdown 单篇体积上限，默认 524288 (512 KB)
	DocRepoMaxSyncFiles int    `yaml:"doc_repo_max_sync_files"` // 文档仓单次同步 Markdown 文件数量上限，默认 1000
	ReapIntervalMins    int    `yaml:"reap_interval_mins"`      // LRU 回收周期，默认 10 分钟
}

// SharedCodesDir 返回可选的共享 code-shield codes 目录（留空表示使用独立 sandbox_dir）。
func (s StorageSection) SharedCodesDir() string {
	return strings.TrimSpace(s.CodesDir)
}

// IsSharedCodesEnabled 判断是否启用了共享 codes_dir 模式。
func (s StorageSection) IsSharedCodesEnabled() bool {
	return s.SharedCodesDir() != ""
}

// IsSharedWriteEnabled 返回共享 codes_dir 模式下是否允许通过 FetchBranchToRef 拉取最新代码与冷启动克隆（默认 true）。
func (s StorageSection) IsSharedWriteEnabled() bool {
	if s.SharedWriteEnabled == nil {
		return true
	}
	return *s.SharedWriteEnabled
}

// SandboxDir 返回 Git 沙箱根目录。
func (s StorageSection) SandboxDir() string {
	return filepath.Join(s.effectiveDataDir(), "sandbox_dir")
}

// SandboxViewsDir 返回 Monorepo 子模块无 .git 纯只读导出视图根目录（ADR-15 P0-1）。
func (s StorageSection) SandboxViewsDir() string {
	return filepath.Join(s.effectiveDataDir(), "sandbox_views")
}

// DocTypesDir 返回 DocType 唯一事实源根目录。
func (s StorageSection) DocTypesDir() string {
	return filepath.Join(s.effectiveDataDir(), "doc_types")
}

// RefDocsDir 返回架构参考 Markdown 文档持久化根目录。
func (s StorageSection) RefDocsDir() string {
	return filepath.Join(s.effectiveDataDir(), "ref_docs")
}

// RefViewsDir 返回供 OpenCode 按需只读检索的架构参考文档视图根目录（内容寻址导出）。
func (s StorageSection) RefViewsDir() string {
	return filepath.Join(s.effectiveDataDir(), "ref_views")
}

// OpenCodeSettingsPath 返回平台级 OpenCode 全局默认模型配置文件路径。
func (s StorageSection) OpenCodeSettingsPath() string {
	return filepath.Join(s.effectiveDataDir(), "opencode_model_settings.json")
}

// EffectiveRefDocMaxBytes 返回单篇参考文档体积上限（默认 524288 字节 / 512 KB）。
func (s StorageSection) EffectiveRefDocMaxBytes() int64 {
	if s.RefDocMaxBytes <= 0 {
		return 524288
	}
	return s.RefDocMaxBytes
}

// EffectiveDocRepoMaxSyncFiles 返回文档仓单次同步 Markdown 文件数量上限（默认 1000）。
func (s StorageSection) EffectiveDocRepoMaxSyncFiles() int {
	if s.DocRepoMaxSyncFiles <= 0 {
		return 1000
	}
	return s.DocRepoMaxSyncFiles
}

// EffectivePublishDir 返回已审批定稿 Markdown 原子发布根目录。
func (s StorageSection) EffectivePublishDir() string {
	if p := strings.TrimSpace(s.PublishDir); p != "" {
		return p
	}
	return filepath.Join(s.effectiveDataDir(), "publish_dir")
}

func (s StorageSection) effectiveDataDir() string {
	if d := strings.TrimSpace(s.DataDir); d != "" {
		return d
	}
	return "./data"
}

// SchedulerSection 定义任务调度双队列与并发信号量配置
type SchedulerSection struct {
	MaxLLMConcurrency   int `yaml:"max_llm_concurrency"`   // 全局 LLM 并发信号量，默认 8
	MaxUserConcurrency  int `yaml:"max_user_concurrency"`  // 单用户最大并发任务数，默认 2
	InteractiveQueueCap int `yaml:"interactive_queue_cap"` // 高优交互队列容量，默认 64
	BatchQueueCap       int `yaml:"batch_queue_cap"`       // 低优批量队列容量，默认 256
}

// ExtractSection 定义整仓基线抽取阈值与降级配置（ADR-04 §4.3）
type ExtractSection struct {
	MaxRepoFiles           int `yaml:"max_repo_files"`            // 整仓基线抽取有效文件数上限，默认 50000
	MaxRepoDurationSeconds int `yaml:"max_repo_duration_seconds"` // 整仓基线抽取超时降级阈值（秒），默认 600
}

// DriftSection 定义远端变更轻量巡检与漂移重算配置
type DriftSection struct {
	PollEnabled         bool `yaml:"poll_enabled"`          // 默认 true（单元测试中可关闭后台 Ticker）
	PollIntervalMinutes int  `yaml:"poll_interval_minutes"` // 默认 15 分钟
	PollConcurrency     int  `yaml:"poll_concurrency"`      // 轻量 ls-remote 并发上限，默认 4
}

// OpenCodeSection 定义单托管常驻 opencode serve 引擎配置（ADR-15 D-2 / §5.1）。
type OpenCodeSection struct {
	Enabled                  *bool  `yaml:"enabled"`                     // 总开关，nil 视为 true
	BinaryPath               string `yaml:"binary_path"`                 // 可选显式路径；留空自动探测
	Hostname                 string `yaml:"hostname"`                    // 默认 127.0.0.1（严禁对外暴露）
	Port                     int    `yaml:"port"`                        // 0 表示自动分配空闲高端口
	DefaultEngine            string `yaml:"default_engine"`              // ADR-15 统一默认 "opencode"
	MaxConcurrency           int    `yaml:"max_concurrency"`             // 并发生成会话上限，默认 2
	TimeoutSeconds           int    `yaml:"timeout_seconds"`             // 单任务总时长硬上限（秒），默认 7200 (2h)
	IdleTimeoutSeconds       int    `yaml:"idle_timeout_seconds"`        // 单轮无进展看门狗（秒），默认 1200 (20m)
	PreGenTurnTimeoutSeconds int    `yaml:"pregen_turn_timeout_seconds"` // ADR-16 预分析/蓝图汇总单轮超时（秒），默认 300 (5m)
	HealthIntervalSeconds    int    `yaml:"health_interval_seconds"`     // /api/info 健康探测周期（秒），默认 30
	RestartGraceSeconds      int    `yaml:"restart_grace_seconds"`       // 优雅重启 SIGTERM 宽限秒数，默认 5
	ContinuationEnabled      *bool  `yaml:"continuation_enabled"`        // 是否允许同会话断点续跑，nil 视为 true
	ContinuationMaxSeconds   int    `yaml:"continuation_max_seconds"`    // 兼容保留字段
}

// EffectiveHostname 返回常驻服务监听地址（强制默认 127.0.0.1）。
func (s OpenCodeSection) EffectiveHostname() string {
	if h := strings.TrimSpace(s.Hostname); h != "" {
		return h
	}
	return "127.0.0.1"
}

// EffectiveHealthIntervalSeconds 返回健康探测周期（默认 30s）。
func (s OpenCodeSection) EffectiveHealthIntervalSeconds() int {
	if s.HealthIntervalSeconds <= 0 {
		return 30
	}
	return s.HealthIntervalSeconds
}

// EffectiveRestartGraceSeconds 返回优雅重启宽限时间（默认 5s）。
func (s OpenCodeSection) EffectiveRestartGraceSeconds() int {
	if s.RestartGraceSeconds <= 0 {
		return 5
	}
	return s.RestartGraceSeconds
}

// IsEnabled 返回是否启用 OpenCode 引擎（缺省 nil 时默认 true）。
func (s OpenCodeSection) IsEnabled() bool {
	if s.Enabled == nil {
		return true
	}
	return *s.Enabled
}

// IsContinuationEnabled 返回是否启用 --session 断点续跑（缺省 nil 时默认 true）。
func (s OpenCodeSection) IsContinuationEnabled() bool {
	if s.ContinuationEnabled == nil {
		return true
	}
	return *s.ContinuationEnabled
}

// EffectiveBinaryPath 返回去空白后的显式 CLI 路径（留空表示自动探测）。
func (s OpenCodeSection) EffectiveBinaryPath() string {
	return strings.TrimSpace(s.BinaryPath)
}

// EffectiveDefaultEngine 返回默认执行引擎（ADR-15 统一收敛为 "opencode"）。
func (s OpenCodeSection) EffectiveDefaultEngine() string {
	return "opencode"
}

// EffectiveMaxConcurrency 返回并发生成会话上限（默认 2）。
func (s OpenCodeSection) EffectiveMaxConcurrency() int {
	if s.MaxConcurrency <= 0 {
		return 2
	}
	return s.MaxConcurrency
}

// EffectiveTimeoutSeconds 返回单任务总时长硬上限秒数（ADR-15 默认 7200s / 2 小时）。
func (s OpenCodeSection) EffectiveTimeoutSeconds() int {
	if s.TimeoutSeconds <= 0 {
		return 7200
	}
	return s.TimeoutSeconds
}

// EffectiveIdleTimeoutSeconds 返回无进展看门狗超时秒数（ADR-15 默认 1200s / 20 分钟）。
func (s OpenCodeSection) EffectiveIdleTimeoutSeconds() int {
	if s.IdleTimeoutSeconds <= 0 {
		return 1200
	}
	return s.IdleTimeoutSeconds
}

// EffectivePreGenTurnTimeoutSeconds 返回 ADR-16 前置预分析与蓝图汇总单轮超时秒数（默认 300s / 5 分钟）。
func (s OpenCodeSection) EffectivePreGenTurnTimeoutSeconds() int {
	if s.PreGenTurnTimeoutSeconds <= 0 {
		return 300
	}
	return s.PreGenTurnTimeoutSeconds
}

// EffectiveContinuationMaxSeconds 返回 --session 续跑阶段预算上限秒数（默认 180）。
func (s OpenCodeSection) EffectiveContinuationMaxSeconds() int {
	if s.ContinuationMaxSeconds <= 0 {
		return 180
	}
	return s.ContinuationMaxSeconds
}

// EmbeddingSection 定义内网 OpenAI Compatible Embedding 模型配置（ADR-13：默认 qwen-embedding）
type EmbeddingSection struct {
	Enabled        *bool  `yaml:"enabled"`         // 是否启用向量检索/抽取；nil 且 base_url 非空时自动视为 true
	BaseURL        string `yaml:"base_url"`        // 如 http://embedding.internal/v1（支持环境变量 EMBEDDING_BASE_URL）
	APIKey         string `yaml:"api_key"`         // 支持环境变量 EMBEDDING_API_KEY（严禁写入日志）
	Model          string `yaml:"model"`           // 默认 "qwen-embedding"
	Dimensions     int    `yaml:"dimensions"`      // 默认 1024
	TimeoutSeconds int    `yaml:"timeout_seconds"` // 默认 30
	BatchSize      int    `yaml:"batch_size"`      // 默认 16
}

// IsEnabled 返回是否启用 Embedding 客户端。
func (s EmbeddingSection) IsEnabled() bool {
	if s.Enabled != nil {
		return *s.Enabled && strings.TrimSpace(s.BaseURL) != ""
	}
	return strings.TrimSpace(s.BaseURL) != ""
}

// CodeArtsSection 定义内网 CodeArts（基于 GitLab v4 自研版）API 配置（ADR-12 / ADR-14）
type CodeArtsSection struct {
	BaseURL            string `yaml:"base_url"`             // 如 https://codearts.internal/api/v4（支持环境变量 CODEARTS_BASE_URL）
	Token              string `yaml:"token"`                // 平台统一默认 Bot PRIVATE-TOKEN（支持环境变量 CODEARTS_TOKEN，严禁写入日志）
	TokenEncryptionKey string `yaml:"token_encryption_key"` // 仓库级独立 Token AES-256-GCM 加密密钥（支持环境变量 CODEARTS_TOKEN_ENCRYPTION_KEY；留空回退 jwt_secret）
	TimeoutSeconds     int    `yaml:"timeout_seconds"`      // 默认 30
}

// EffectiveTokenEncryptionSecret 返回仓库级 Git 授权 Token 的加密主密钥（优先使用显式配置，留空回退 jwt_secret）。
func (s CodeArtsSection) EffectiveTokenEncryptionSecret(jwtSecret string) string {
	if k := strings.TrimSpace(s.TokenEncryptionKey); k != "" {
		return k
	}
	return strings.TrimSpace(jwtSecret)
}

// MCPSection 定义独立只读 MCP Server 运行配置（ADR-14）
type MCPSection struct {
	Addr        string `yaml:"addr"`          // HTTP 模式监听地址，默认 ":8101"
	DefaultTopK int    `yaml:"default_top_k"` // 检索默认返回条数，默认 8
	MaxHops     int    `yaml:"max_hops"`      // 图谱追踪最大跳数上限，默认 5
}

// Config 定义模块全局配置结构
type Config struct {
	Server    configutil.ServerConfig     `yaml:"server"`
	Database  commonModels.DatabaseConfig `yaml:"database"`
	Auth      AuthSection                 `yaml:"auth"`
	Storage   StorageSection              `yaml:"storage"`
	Scheduler SchedulerSection            `yaml:"scheduler"`
	Extract   ExtractSection              `yaml:"extract"`
	Drift     DriftSection                `yaml:"drift"`
	LLM       LLMSection                  `yaml:"llm"`
	OpenCode  OpenCodeSection             `yaml:"opencode"`
	Embedding EmbeddingSection            `yaml:"embedding"`
	CodeArts  CodeArtsSection             `yaml:"codearts"`
	MCP       MCPSection                  `yaml:"mcp"`
}

// AppConfig 全局运行时配置单例
var AppConfig Config

// LoadConfig 从指定路径加载 YAML 配置；若不存在则尝试回退至 config.yaml.example 或默认配置
func LoadConfig(filename string) error {
	AppConfig = Config{
		Drift: DriftSection{
			PollEnabled: true,
		},
	}

	actualPath := filename
	if _, err := os.Stat(actualPath); os.IsNotExist(err) {
		if _, exErr := os.Stat("config.yaml.example"); exErr == nil {
			log.Printf("[%s] 未检测到 %s，回退加载 config.yaml.example", ServiceName, filename)
			actualPath = "config.yaml.example"
		} else {
			log.Printf("[%s] 配置文件不存在，启用内置默认安全配置", ServiceName)
			if defErr := applyDefaults(); defErr != nil {
				return defErr
			}
			return nil
		}
	}

	data, err := os.ReadFile(actualPath)
	if err != nil {
		return err
	}
	if err := yaml.Unmarshal(data, &AppConfig); err != nil {
		return err
	}

	if err := applyDefaults(); err != nil {
		return err
	}
	return nil
}

func applyDefaults() error {
	configutil.ApplyServerDefaults(&AppConfig.Server, DefaultPort)

	// 支持环境变量覆盖 JWT_SECRET（生产环境推荐通过环境变量或密钥管理系统注入）
	// TODO(security): 生产环境集群部署时请接入企业 KMS / Secret Manager 注入统一密钥，禁用文件明文落盘
	if envSecret := strings.TrimSpace(os.Getenv("JWT_SECRET")); envSecret != "" {
		AppConfig.Auth.JWTSecret = envSecret
	}
	configutil.EnsureJWTSecret(&AppConfig.Auth.JWTSecret, ServiceName)

	// Storage 默认值
	if strings.TrimSpace(AppConfig.Storage.DataDir) == "" {
		AppConfig.Storage.DataDir = "./data"
	}
	if strings.TrimSpace(AppConfig.Storage.PublishDir) == "" {
		AppConfig.Storage.PublishDir = filepath.Join(AppConfig.Storage.DataDir, "publish_dir")
	}
	if AppConfig.Storage.SandboxMaxMB <= 0 {
		AppConfig.Storage.SandboxMaxMB = 20480
	}
	if AppConfig.Storage.MaxFileBytes <= 0 {
		AppConfig.Storage.MaxFileBytes = 1048576
	}
	if AppConfig.Storage.RefDocMaxBytes <= 0 {
		AppConfig.Storage.RefDocMaxBytes = 524288
	}
	if AppConfig.Storage.DocRepoMaxSyncFiles <= 0 {
		AppConfig.Storage.DocRepoMaxSyncFiles = 1000
	}
	if AppConfig.Storage.ReapIntervalMins <= 0 {
		AppConfig.Storage.ReapIntervalMins = 10
	}

	// Scheduler 默认值
	if AppConfig.Scheduler.MaxLLMConcurrency <= 0 {
		AppConfig.Scheduler.MaxLLMConcurrency = 8
	}
	if AppConfig.Scheduler.MaxUserConcurrency <= 0 {
		AppConfig.Scheduler.MaxUserConcurrency = 2
	}
	if AppConfig.Scheduler.InteractiveQueueCap <= 0 {
		AppConfig.Scheduler.InteractiveQueueCap = 64
	}
	if AppConfig.Scheduler.BatchQueueCap <= 0 {
		AppConfig.Scheduler.BatchQueueCap = 256
	}

	// Extract 默认值（ADR-04 §4.3 超大仓降级阈值）
	if AppConfig.Extract.MaxRepoFiles <= 0 {
		AppConfig.Extract.MaxRepoFiles = 50000
	}
	if AppConfig.Extract.MaxRepoDurationSeconds <= 0 {
		AppConfig.Extract.MaxRepoDurationSeconds = 600
	}

	// Drift 默认值
	if AppConfig.Drift.PollIntervalMinutes <= 0 {
		AppConfig.Drift.PollIntervalMinutes = 15
	}
	if AppConfig.Drift.PollConcurrency <= 0 {
		AppConfig.Drift.PollConcurrency = 4
	}

	if AppConfig.Auth.OAuth2.Enabled {
		if len(AppConfig.Auth.OAuth2.Scopes) == 0 {
			AppConfig.Auth.OAuth2.Scopes = []string{"openid", "profile", "email"}
		}
		if AppConfig.Auth.OAuth2.FieldMapping.Username == "" {
			AppConfig.Auth.OAuth2.FieldMapping.Username = "preferred_username"
		}
		if AppConfig.Auth.OAuth2.FieldMapping.Email == "" {
			AppConfig.Auth.OAuth2.FieldMapping.Email = "email"
		}
		if AppConfig.Auth.OAuth2.FieldMapping.Name == "" {
			AppConfig.Auth.OAuth2.FieldMapping.Name = "name"
		}
		if AppConfig.Auth.OAuth2.RedirectURL == "" {
			AppConfig.Auth.OAuth2.RedirectURL = strings.TrimRight(AppConfig.Server.ExternalURL, "/") + "/api/oauth2/callback"
		}
	}

	// LLM 客户端默认值与合法性校验
	if strings.ContainsAny(AppConfig.LLM.UserAgent, "\r\n") || strings.ContainsAny(AppConfig.LLM.UserAgentAlias, "\r\n") {
		return fmt.Errorf("llm.user_agent 非法：不可包含换行符")
	}
	AppConfig.LLM.UserAgent = strings.TrimSpace(AppConfig.LLM.UserAgent)
	if AppConfig.LLM.UserAgent == "" {
		AppConfig.LLM.UserAgent = strings.TrimSpace(AppConfig.LLM.UserAgentAlias)
	}
	AppConfig.LLM.UserAgentAlias = ""
	if AppConfig.LLM.UserAgent == "" {
		AppConfig.LLM.UserAgent = DefaultLLMUserAgent(AppVersion)
	}
	if AppConfig.LLM.FirstByteTimeoutSeconds <= 0 {
		AppConfig.LLM.FirstByteTimeoutSeconds = 90
	}
	if AppConfig.LLM.IdleTimeoutSeconds <= 0 {
		AppConfig.LLM.IdleTimeoutSeconds = 60
	}

	// OpenCode 引擎配置默认值（*bool 缺省 nil 视为 true）
	if AppConfig.OpenCode.Enabled == nil {
		t := true
		AppConfig.OpenCode.Enabled = &t
	}
	if AppConfig.OpenCode.ContinuationEnabled == nil {
		t := true
		AppConfig.OpenCode.ContinuationEnabled = &t
	}
	AppConfig.OpenCode.BinaryPath = strings.TrimSpace(AppConfig.OpenCode.BinaryPath)
	AppConfig.OpenCode.Hostname = AppConfig.OpenCode.EffectiveHostname()
	AppConfig.OpenCode.DefaultEngine = AppConfig.OpenCode.EffectiveDefaultEngine()
	if AppConfig.OpenCode.MaxConcurrency <= 0 {
		AppConfig.OpenCode.MaxConcurrency = 2
	}
	if AppConfig.OpenCode.TimeoutSeconds <= 0 {
		AppConfig.OpenCode.TimeoutSeconds = 7200
	}
	if AppConfig.OpenCode.IdleTimeoutSeconds <= 0 {
		AppConfig.OpenCode.IdleTimeoutSeconds = 1200
	}
	if AppConfig.OpenCode.HealthIntervalSeconds <= 0 {
		AppConfig.OpenCode.HealthIntervalSeconds = 30
	}
	if AppConfig.OpenCode.RestartGraceSeconds <= 0 {
		AppConfig.OpenCode.RestartGraceSeconds = 5
	}
	if AppConfig.OpenCode.ContinuationMaxSeconds <= 0 {
		AppConfig.OpenCode.ContinuationMaxSeconds = 180
	}

	// Embedding 配置默认值与环境变量覆盖（ADR-13）
	if envURL := strings.TrimSpace(os.Getenv("EMBEDDING_BASE_URL")); envURL != "" {
		AppConfig.Embedding.BaseURL = envURL
	}
	if envKey := strings.TrimSpace(os.Getenv("EMBEDDING_API_KEY")); envKey != "" {
		AppConfig.Embedding.APIKey = envKey
	}
	AppConfig.Embedding.BaseURL = strings.TrimSpace(AppConfig.Embedding.BaseURL)
	AppConfig.Embedding.Model = strings.TrimSpace(AppConfig.Embedding.Model)
	if AppConfig.Embedding.Model == "" {
		AppConfig.Embedding.Model = "qwen-embedding"
	}
	if AppConfig.Embedding.Dimensions <= 0 {
		AppConfig.Embedding.Dimensions = 1024
	}
	if AppConfig.Embedding.TimeoutSeconds <= 0 {
		AppConfig.Embedding.TimeoutSeconds = 30
	}
	if AppConfig.Embedding.BatchSize <= 0 {
		AppConfig.Embedding.BatchSize = 16
	}

	// CodeArts 配置默认值与环境变量覆盖（ADR-12 / ADR-14）
	if envURL := strings.TrimSpace(os.Getenv("CODEARTS_BASE_URL")); envURL != "" {
		AppConfig.CodeArts.BaseURL = envURL
	}
	if envTok := strings.TrimSpace(os.Getenv("CODEARTS_TOKEN")); envTok != "" {
		AppConfig.CodeArts.Token = envTok
	}
	if envEncKey := strings.TrimSpace(os.Getenv("CODEARTS_TOKEN_ENCRYPTION_KEY")); envEncKey != "" {
		AppConfig.CodeArts.TokenEncryptionKey = envEncKey
	}
	AppConfig.CodeArts.BaseURL = strings.TrimSpace(AppConfig.CodeArts.BaseURL)
	AppConfig.CodeArts.TokenEncryptionKey = strings.TrimSpace(AppConfig.CodeArts.TokenEncryptionKey)
	if AppConfig.CodeArts.TimeoutSeconds <= 0 {
		AppConfig.CodeArts.TimeoutSeconds = 30
	}

	// MCP Server 配置默认值（ADR-14）
	AppConfig.MCP.Addr = strings.TrimSpace(AppConfig.MCP.Addr)
	if AppConfig.MCP.Addr == "" {
		AppConfig.MCP.Addr = ":8101"
	}
	if AppConfig.MCP.DefaultTopK <= 0 {
		AppConfig.MCP.DefaultTopK = 8
	}
	if AppConfig.MCP.MaxHops <= 0 {
		AppConfig.MCP.MaxHops = 5
	}

	return nil
}
