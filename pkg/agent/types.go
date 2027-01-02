package agent

import (
	"context"
	"errors"
	"strings"
	"time"

	"code-archdoc/pkg/verifier"
)

const (
	// DefaultTaskTimeout 默认单任务总时长硬上限（ADR-15 §5.1：2 小时）。
	DefaultTaskTimeout = 2 * time.Hour
	// DefaultIdleTimeout 默认单轮无进展看门狗阈值（ADR-15 §5.1：20 分钟）。
	DefaultIdleTimeout = 20 * time.Minute
	// ReadonlyAgentName 是受控只读 OpenCode Agent 固定名称。
	ReadonlyAgentName = "archdoc-readonly-docgen"
)

var (
	ErrRunnerUnavailable = errors.New("OpenCode 运行时不可用")
	ErrDuplicateSlotID   = errors.New("模型输出包含重复的 slot_id 键")
	ErrIdleTimeout       = errors.New("Agent 会话无进展看门狗超时")
	ErrTaskTimeout       = errors.New("Agent 任务达到总时长硬上限")
	ErrInterrupted       = errors.New("Agent 会话已中断")
	ErrNoAssistantReply  = errors.New("未找到匹配当前 prompt_msg_id 的助手回答")
	ErrSecretBlocked     = errors.New("实时输出命中 Gate 4 明文凭据阻断")
)

// HealthStatus 描述 Agent 运行时健康探测状态（严禁暴露本地端口或 Basic Auth 密码）。
type HealthStatus struct {
	Available      bool   `json:"available"`
	RunnerName     string `json:"runner_name"`
	Version        string `json:"version,omitempty"`
	InstanceGen    int64  `json:"instance_gen"`
	Reason         string `json:"reason,omitempty"`
	ActiveSessions int    `json:"active_sessions,omitempty"`
}

// ModelRef 描述本次会话或轮次选用的模型标识。
type ModelRef struct {
	ProviderID    string `json:"provider_id"`
	ModelID       string `json:"model_id"`
	BaseURL       string `json:"base_url,omitempty"`
	APIKey        string `json:"-"` // 永不序列化
	OpenCodeModel string `json:"opencode_model,omitempty"`
	Label         string `json:"label,omitempty"`
}

// SlotPromptSpec 描述单个待生成槽位的蓝图 v2 规约。
type SlotPromptSpec struct {
	SlotID                 string   `json:"slot_id"`
	Title                  string   `json:"title"`
	Ownership              string   `json:"ownership"` // auto | hybrid | locked
	Required               bool     `json:"required"`
	MinChars               int      `json:"min_chars,omitempty"`
	Instruction            string   `json:"instruction,omitempty"`
	AcceptanceCriteria     []string `json:"acceptance_criteria,omitempty"`
	FocusGlobs             []string `json:"focus_globs,omitempty"`
	ExistingMarkdown       string   `json:"existing_markdown,omitempty"` // hybrid 保留人工内容参考
	AllowInitialLockedSeed bool     `json:"allow_initial_locked_seed,omitempty"`
}

// IsLockedSlotProtected 判断锁定槽位是否必须受保护跳过（默认严禁覆盖，仅显式允许且无既有正文时放行首次种子生成）。
func IsLockedSlotProtected(sl SlotPromptSpec) bool {
	if sl.Ownership != "locked" {
		return false
	}
	return !sl.AllowInitialLockedSeed || strings.TrimSpace(sl.ExistingMarkdown) != ""
}

// SlotOutput 描述单槽位解析后的生成结果。
type SlotOutput struct {
	SlotID       string                          `json:"slot_id"`
	Markdown     string                          `json:"markdown"`
	CitedAnchors []verifier.CitedAnchorCandidate `json:"cited_anchors,omitempty"`
}

// StepUsage 记录单次去重步骤的观测用量。
type StepUsage struct {
	StepKey            string `json:"step_key"`
	PromptTokens       int    `json:"prompt_tokens"`
	CachedPromptTokens int    `json:"cached_prompt_tokens"`
	CompletionTokens   int    `json:"completion_tokens"`
	ToolCalls          int    `json:"tool_calls"`
}

// UsageSummary 汇总一次运行的去重观测用量（绝不双计步骤与会话累计来源）。
type UsageSummary struct {
	PromptTokens       int         `json:"prompt_tokens"`
	CachedPromptTokens int         `json:"cached_prompt_tokens"`
	CompletionTokens   int         `json:"completion_tokens"`
	Steps              int         `json:"steps"`
	ToolCalls          int         `json:"tool_calls"`
	StepDetails        []StepUsage `json:"step_details,omitempty"`
}

// AgentEvent 是跨会话分流后的标准化实时运行事件。
type AgentEvent struct {
	InstanceGen  int64      `json:"instance_gen"`
	SessionID    string     `json:"session_id"`
	PromptMsgID  string     `json:"prompt_msg_id,omitempty"`
	RunAttemptID string     `json:"run_attempt_id,omitempty"`
	Type         string     `json:"type"` // step | tool | delta | slot_done | usage | succeeded | failed | interrupted
	SlotID       string     `json:"slot_id,omitempty"`
	StepKey      string     `json:"step_key,omitempty"`
	ToolName     string     `json:"tool_name,omitempty"`
	Summary      string     `json:"summary,omitempty"`
	DeltaText    string     `json:"delta_text,omitempty"`
	Usage        *StepUsage `json:"usage,omitempty"`
	Timestamp    time.Time  `json:"timestamp"`
}

// EventHandler 接收实时执行事件回调。
type EventHandler func(ev AgentEvent)

// DocGenRequest 定义文档生成或增量刷新请求。
type DocGenRequest struct {
	RunAttemptID           string
	BaseRevisionNo         int
	WorkDir                string // 目标只读快照目录（子模块模式为无 .git 只读导出目录）
	RefDir                 string // 可选平级脱敏只读参考文档目录
	Model                  ModelRef
	DocTypeSlug            string
	DocTypeName            string
	SystemPrompt           string
	RepoMapSummary         string
	RefDocsContext         string
	ModuleDigestsContext   string
	ReviewGuidance         string
	IntentKind             string // reverse_focus | feature_design（ADR-16）
	GenerationBriefContext string // 经 128-bit Nonce 栅栏包裹的用户意图或冻结蓝图（ADR-16）
	WarmSessionID          string // 可选：从 PreGenSession 交接的温会话 ID（ADR-16 D-2）
	WarmInstanceGen        int64  // 可选：温会话所属 opencode serve 实例代次
	SkipWorkspaceBootstrap bool   // 命中温会话时跳过环境导览层，但首槽位仍强制注入正式写作契约层
	Slots                  []SlotPromptSpec
	BatchSize              int           // 默认 1，最大 2（ADR-15 P0-3 同会话逐槽位/小批协议）
	TaskTimeout            time.Duration // 默认 2h (7200s)
	IdleTimeout            time.Duration // 默认 20m (1200s)
	OnSlotCompleted        func(slot SlotOutput) error
}

// ContinueRequest 定义同会话缺失槽位续跑请求。
type ContinueRequest struct {
	SessionID       string
	InstanceGen     int64
	RunAttemptID    string
	BaseRevisionNo  int
	Model           ModelRef
	DocTypeSlug     string
	DocTypeName     string
	SystemPrompt    string
	MissingSlots    []SlotPromptSpec
	BatchSize       int
	TaskTimeout     time.Duration
	IdleTimeout     time.Duration
	OnSlotCompleted func(slot SlotOutput) error
}

// ChatTurnRequest 定义 Canvas Studio 同 Session 精修/问答单轮请求。
type ChatTurnRequest struct {
	SessionID               string
	InstanceGen             int64
	RunAttemptID            string
	BaseRevisionNo          int
	WorkDir                 string
	RefDir                  string
	Model                   ModelRef
	Prompt                  string
	BaselineAlignmentPrompt string // 若期间发生手工编辑/部分采纳，注入最新正文基线
	TaskTimeout             time.Duration
	IdleTimeout             time.Duration
}

// DocGenResult 汇总文档生成结果（含部分完成结果与去重用量）。
type DocGenResult struct {
	SessionID      string                `json:"session_id"`
	InstanceGen    int64                 `json:"instance_gen"`
	PromptMsgID    string                `json:"prompt_msg_id,omitempty"`
	Slots          map[string]SlotOutput `json:"slots"`
	MissingSlotIDs []string              `json:"missing_slot_ids,omitempty"`
	Usage          UsageSummary          `json:"usage"`
	Partial        bool                  `json:"partial,omitempty"`
	StopReason     string                `json:"stop_reason,omitempty"`
}

// ChatTurnResult 汇总单轮 Canvas Studio 精修/问答结果。
type ChatTurnResult struct {
	SessionID      string       `json:"session_id"`
	InstanceGen    int64        `json:"instance_gen"`
	PromptMsgID    string       `json:"prompt_msg_id"`
	AnswerText     string       `json:"answer_text"`
	Usage          UsageSummary `json:"usage"`
	RebuiltSession bool         `json:"rebuilt_session,omitempty"`
}

// AvailableModel 描述宿主机 OpenCode 运行时探测到的可用对话模型（严禁包含 API Key 或敏感 settings）。
type AvailableModel struct {
	ID           string `json:"id"` // 规范标识：<providerID>/<modelID>
	ProviderID   string `json:"provider_id"`
	ModelID      string `json:"model_id"`
	Name         string `json:"name"`
	ContextLimit int    `json:"context_limit,omitempty"`
	OutputLimit  int    `json:"output_limit,omitempty"`
	IsDefault    bool   `json:"is_default"`
}

// ModelCatalog 汇总 OpenCode 实时可用模型清单与系统默认模型。
type ModelCatalog struct {
	Available    bool             `json:"available"`
	DefaultModel string           `json:"default_model,omitempty"`
	Models       []AvailableModel `json:"models"`
	Reason       string           `json:"reason,omitempty"`
}

// ModelCatalogProvider 是可选扩展接口，供支持实时探测宿主机模型列表的 Runner 实现。
type ModelCatalogProvider interface {
	ListAvailableModels(ctx context.Context) (*ModelCatalog, error)
}

// ConfigReloader 是可选扩展接口，供管理员修改宿主机 opencode.json 后触发平滑重载。
type ConfigReloader interface {
	ReloadRuntime(ctx context.Context) error
}

// AgentRunner 是 ADR-15 D-2.1 / ADR-16 D-2 冻结的极简防腐层接口（严格零 DB / Gin 耦合）。
type AgentRunner interface {
	Name() string
	HealthCheck(ctx context.Context) HealthStatus
	RunDocument(ctx context.Context, req DocGenRequest, onEvent EventHandler) (*DocGenResult, error)
	ContinueSession(ctx context.Context, req ContinueRequest, onEvent EventHandler) (*DocGenResult, error)
	SendChatTurn(ctx context.Context, req ChatTurnRequest, onEvent EventHandler) (*ChatTurnResult, error)
	Interrupt(ctx context.Context, sessionID string) error
	ProbeSession(ctx context.Context, sessionID, expectedWorkDir string) error
	DeleteSession(ctx context.Context, sessionID string) error
}
