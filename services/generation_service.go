package services

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"strings"
	"sync"
	"time"

	"code-archdoc/config"
	"code-archdoc/models"
	"code-archdoc/pkg/agent"
	"code-archdoc/pkg/doctype"
	"code-archdoc/pkg/sandbox"
	"code-archdoc/pkg/verifier"
	"code-common/backend/gitsync"
	commonModels "code-common/backend/models"

	"gorm.io/datatypes"
)

var (
	// ErrDocTypeInactive 所选 DocType 不存在或已停用（HTTP 400 DOC_TYPE_INACTIVE）。
	ErrDocTypeInactive = errors.New("存在已停用或不存在的文档类型")
	// ErrInvalidTaskParam 任务参数非法（HTTP 400 INVALID_PARAM）。
	ErrInvalidTaskParam = errors.New("任务请求参数非法")
	// ErrTaskAlreadyTerminal 任务已处于终态不可取消（HTTP 409 CONFLICT）。
	ErrTaskAlreadyTerminal = errors.New("任务已处于终态，不可取消")
	// ErrTaskNotRetryable 任务非终态不可重试或重新生成（HTTP 409 CONFLICT）。
	ErrTaskNotRetryable = errors.New("仅允许对已完成、失败或已取消的终态任务发起重试或重新生成")
	// ErrSlotNotRetryable 槽位子任务非失败状态不可重试（HTTP 409 CONFLICT）。
	ErrSlotNotRetryable = errors.New("仅允许对失败状态的槽位子任务发起独立重试")
	// ErrBatchForbidden 批量生成包含当前用户无写权限的范围（HTTP 403 FORBIDDEN）。
	ErrBatchForbidden = errors.New("批量生成包含无权操作的子目录或整仓范围")
	// ErrEngineUnavailable 所选生成引擎非法、被禁用或 OpenCode CLI 探活不可用（HTTP 400 ENGINE_UNAVAILABLE）。
	ErrEngineUnavailable = errors.New("所选文档生成引擎不可用")
	// ErrInvalidPreGenParam 前置写作说明或引导共创参数非法（HTTP 400 INVALID_PREGEN_PARAM）。
	ErrInvalidPreGenParam = errors.New("前置写作说明参数非法")
	// ErrMultiDocFeatureDesign 多选文档类型时传入 feature_design（HTTP 400 INVALID_TASK_PARAM）。
	ErrMultiDocFeatureDesign = errors.New("多选文档类型时不支持 feature_design 写作定位，请单选模板或使用引导共创")
	// ErrPreGenSecretBlocked 用户输入或模型输出命中 Gate 4 明文凭据阻断（HTTP 422 PREGEN_SECRET_BLOCKED）。
	ErrPreGenSecretBlocked = errors.New("输入内容命中 Gate 4 明文凭据防泄漏门禁，请移除敏感凭据后重试")
)

// PreGenSecretBlockedError 携带脱敏后的 Gate 4 凭据告警明细（严禁含明文）。
type PreGenSecretBlockedError struct {
	Findings []verifier.SecretFinding
}

func (e *PreGenSecretBlockedError) Error() string {
	return ErrPreGenSecretBlocked.Error()
}

func (e *PreGenSecretBlockedError) Unwrap() error {
	return ErrPreGenSecretBlocked
}

func validateAndMarshalUserBrief(brief *agent.UserBrief, requireGoal bool) (datatypes.JSON, error) {
	if brief == nil {
		if requireGoal {
			if err := agent.ValidateUserBrief(nil, true); err != nil {
				return nil, fmt.Errorf("%w: %v", ErrInvalidPreGenParam, err)
			}
		}
		return datatypes.JSON("{}"), nil
	}
	if err := agent.ValidateUserBrief(brief, requireGoal); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrInvalidPreGenParam, err)
	}
	norm := agent.NormalizeUserBrief(brief)
	if norm == nil {
		return datatypes.JSON("{}"), nil
	}
	if findings := verifier.ScanChannelText(nil, "user_brief", norm.CombinedText()); len(findings) > 0 {
		return nil, &PreGenSecretBlockedError{Findings: findings}
	}
	b, err := json.Marshal(norm)
	if err != nil {
		return nil, fmt.Errorf("序列化写作说明失败: %w", err)
	}
	return datatypes.JSON(b), nil
}

// EngineUnavailableError 携带引擎名称与详细不可用原因，供 Handler 返回 400 ENGINE_UNAVAILABLE。
type EngineUnavailableError struct {
	Engine string
	Reason string
}

func (e *EngineUnavailableError) Error() string {
	if strings.TrimSpace(e.Reason) != "" {
		return fmt.Sprintf("生成引擎 %q 不可用: %s", e.Engine, e.Reason)
	}
	return fmt.Sprintf("生成引擎 %q 不可用", e.Engine)
}

func (e *EngineUnavailableError) Unwrap() error {
	return ErrEngineUnavailable
}

// EngineInfoVO 描述单个文档生成引擎的运行时可用性与默认属性（对应 GET /api/engines）。
type EngineInfoVO struct {
	Name        string `json:"name"`
	DisplayName string `json:"display_name"`
	Available   bool   `json:"available"`
	Default     bool   `json:"default"`
	Version     string `json:"version,omitempty"`
	InstanceGen int64  `json:"instance_gen,omitempty"`
	Reason      string `json:"reason,omitempty"`
}

// EnginesResponse 对应 GET /api/engines 响应结构。
type EnginesResponse struct {
	Engines       []EngineInfoVO `json:"engines"`
	DefaultEngine string         `json:"default_engine"`
}

// BatchForbiddenError 携带越权范围明细的批量生成权限错误。
type BatchForbiddenError struct {
	ForbiddenScopes []string
}

func (e *BatchForbiddenError) Error() string {
	return fmt.Sprintf("无权对以下范围发起批量生成: %s", strings.Join(e.ForbiddenScopes, ", "))
}

func (e *BatchForbiddenError) Unwrap() error {
	return ErrBatchForbidden
}

// BatchGenerateRequest 对应 POST /api/tasks/generate-batch 入参（ADR-04 D-5 / ADR-16）。
type BatchGenerateRequest struct {
	RepoID           uint             `json:"repo_id"`
	RefName          string           `json:"ref_name"`
	Subdirectories   []string         `json:"subdirectories"`
	AllModules       bool             `json:"all_modules"`
	IncludeRepoScope bool             `json:"include_repo_scope"`
	DocTypes         []string         `json:"doc_types"`
	Mode             string           `json:"mode"` // generate | regenerate
	Engine           string           `json:"engine"`
	Model            string           `json:"model,omitempty"`
	ExcludeRefDocIDs []uint           `json:"exclude_ref_doc_ids,omitempty"`
	UserBrief        *agent.UserBrief `json:"user_brief,omitempty"`

	// 内部重试无损继承字段，不对外反序列化
	rawBriefJSON datatypes.JSON `json:"-"`
}

// BatchSummaryVO 批量父任务的聚合子任务进度摘要。
type BatchSummaryVO struct {
	TotalChildren     int `json:"total_children"`
	CompletedChildren int `json:"completed_children"`
	FailedChildren    int `json:"failed_children"`
	CanceledChildren  int `json:"canceled_children"`
	RunningChildren   int `json:"running_children"`
}

// GenerateTaskRequest 对应 POST /api/tasks/generate 入参（ADR-16 增量支持可选 user_brief 与 intent_kind）。
type GenerateTaskRequest struct {
	RepoID           uint             `json:"repo_id"`
	Subdirectory     string           `json:"subdirectory"`
	RefName          string           `json:"ref_name"`
	DocType          string           `json:"doc_type"`
	DocTypes         []string         `json:"doc_types"`
	Mode             string           `json:"mode"` // generate | regenerate
	Engine           string           `json:"engine"`
	Model            string           `json:"model,omitempty"`
	ArchElementID    *uint            `json:"arch_element_id,omitempty"`
	ExcludeRefDocIDs []uint           `json:"exclude_ref_doc_ids,omitempty"`
	UserBrief        *agent.UserBrief `json:"user_brief,omitempty"`
	IntentKind       string           `json:"intent_kind,omitempty"`

	// 内部重试/前置会话确认无损继承字段，不对外反序列化
	PreGenSessionID          *uint          `json:"-"`
	rawBriefJSON             datatypes.JSON `json:"-"`
	inheritedRefSnapshotJSON datatypes.JSON `json:"-"`
}

// RetryTaskRequest 对应 POST /api/tasks/:task_id/retry 入参（任务级重试或重新生成）。
type RetryTaskRequest struct {
	Mode       string `json:"mode,omitempty"`
	Engine     string `json:"engine,omitempty"`
	OnlyFailed *bool  `json:"only_failed,omitempty"`
}

// GenerateTaskSubmitResponse 对应 POST /api/tasks/generate (202) 响应：
// 匿名内嵌首任务 GenTaskDetailVO 向下兼容旧客户端，同时暴露 created_count 与全部单文档拆单任务 tasks[]。
type GenerateTaskSubmitResponse struct {
	GenTaskDetailVO
	CreatedCount int               `json:"created_count"`
	Tasks        []GenTaskDetailVO `json:"tasks"`
}

// GenSlotTaskVO 对应任务详情中的单个槽位子任务视图。
type GenSlotTaskVO struct {
	ID                uint       `json:"id"`
	DocTypeSlug       string     `json:"doc_type_slug"`
	DocTypeRevisionID uint       `json:"doc_type_revision_id"`
	SlotID            string     `json:"slot_id"`
	DocumentID        *uint      `json:"document_id"`
	Status            string     `json:"status"`
	AttemptCount      int        `json:"attempt_count"`
	ModelName         string     `json:"model_name"`
	ErrorMessage      string     `json:"error_message"`
	StartedAt         *time.Time `json:"started_at"`
	FinishedAt        *time.Time `json:"finished_at"`
}

// GenTaskDetailVO 对应 POST /api/tasks/generate (202) 与 GET /api/tasks/:task_id (200) 响应。
type GenTaskDetailVO struct {
	ID               uint                              `json:"id"`
	ParentTaskID     *uint                             `json:"parent_task_id,omitempty"`
	RepoID           uint                              `json:"repo_id"`
	RepoName         string                            `json:"repo_name,omitempty"`
	Subdirectory     string                            `json:"subdirectory"`
	RefName          string                            `json:"ref_name"`
	SnapshotID       *uint                             `json:"snapshot_id,omitempty"`
	CommitSHA        string                            `json:"commit_sha,omitempty"`
	TaskKind         string                            `json:"task_kind"`
	Engine           string                            `json:"engine"`
	ModelOverride    string                            `json:"model_override,omitempty"`
	RunAttemptID     string                            `json:"run_attempt_id,omitempty"`
	InstanceGen      int64                             `json:"instance_gen,omitempty"`
	AgentSessionID   string                            `json:"agent_session_id,omitempty"`
	PromptMsgID      string                            `json:"prompt_msg_id,omitempty"`
	BaseRevisionNo   int                               `json:"base_revision_no,omitempty"`
	PreGenSessionID  *uint                             `json:"pregen_session_id,omitempty"`
	Priority         string                            `json:"priority"`
	DocTypes         []string                          `json:"doc_types"`
	TargetDocumentID *uint                             `json:"target_document_id,omitempty"`
	TargetSlots      []string                          `json:"target_slots,omitempty"`
	IntentKind       string                            `json:"intent_kind,omitempty"`
	GenerationBrief  json.RawMessage                   `json:"generation_brief,omitempty"`
	Status           string                            `json:"status"`
	ProgressPercent  int                               `json:"progress_percent"`
	ErrorCode        string                            `json:"error_code,omitempty"`
	ErrorMessage     string                            `json:"error_message,omitempty"`
	SlotTasks        []GenSlotTaskVO                   `json:"slot_tasks,omitempty"`
	ChildTasks       []GenTaskDetailVO                 `json:"child_tasks,omitempty"`
	BatchSummary     *BatchSummaryVO                   `json:"batch_summary,omitempty"`
	ReferenceDocs    []models.TaskReferenceDocSnapshot `json:"reference_docs,omitempty"`
	TriggeredBy      uint                              `json:"triggered_by"`
	TriggeredByName  string                            `json:"triggered_by_name,omitempty"`
	CanWrite         bool                              `json:"can_write,omitempty"`
	StartedAt        *time.Time                        `json:"started_at"`
	FinishedAt       *time.Time                        `json:"finished_at"`
	CreatedAt        time.Time                         `json:"created_at"`
}

// TaskSummaryVO 汇总任务中心的各状态分布数量（受非状态筛选条件约束）。
type TaskSummaryVO struct {
	Total    int64 `json:"total"`
	Active   int64 `json:"active"`
	Ready    int64 `json:"ready"`
	Failed   int64 `json:"failed"`
	Canceled int64 `json:"canceled"`
}

// TaskListResponse 对应 GET /api/tasks 分页响应。
type TaskListResponse struct {
	Items    []GenTaskDetailVO `json:"items"`
	Total    int64             `json:"total"`
	Page     int               `json:"page"`
	PageSize int               `json:"page_size"`
	Summary  *TaskSummaryVO    `json:"summary,omitempty"`
}

// CancelTaskVO 对应 POST /api/tasks/:task_id/cancel 响应。
type CancelTaskVO struct {
	ID     uint   `json:"id"`
	Status string `json:"status"`
}

// GenerationOrchestrator 编排双层任务状态机、单常驻 OpenCode Agent 执行、批量任务编排、取消与单槽位独立重试（F-05 / F-31 / ADR-15）。
type GenerationOrchestrator struct {
	masterRepo  SharedMasterRepo
	docTypeRepo DocTypeRepo
	docTypeSvc  *DocTypeService
	snapSvc     *SnapshotService
	taskRepo    TaskRepo
	docRepo     DocumentRepo
	govRepo     GovernanceRepo
	moduleRepo  ModuleRepo
	reviewRepo  ReviewCommentRepo
	preGenRepo  PreGenSessionRepo
	moduleSvc   *ModuleService
	rbacSvc     *RBACService
	refDocSvc   *RefDocService
	ocModelSvc  *OpenCodeModelService
	agentRunner agent.AgentRunner
	eventHub    *TaskEventHub
	verifier    *verifier.Verifier
	leaseMgr    *ActiveLeaseManager
	scheduler   *TaskScheduler

	opencodeSem chan struct{}
	baseCtx     context.Context
	baseCancel  context.CancelFunc
	cancelMu    sync.Mutex
	cancelFuncs map[uint]context.CancelFunc
	wg          sync.WaitGroup
}

// WithGovernance 注入活跃租约管理器与双优先级调度器（F-27）。
func (o *GenerationOrchestrator) WithGovernance(leaseMgr *ActiveLeaseManager, scheduler *TaskScheduler) *GenerationOrchestrator {
	o.leaseMgr = leaseMgr
	o.scheduler = scheduler
	return o
}

// WithModuleGovernance 注入模块索引仓储、模块服务与 RBAC 服务（支持批量生成权限逐一校验与全模块发现）。
func (o *GenerationOrchestrator) WithModuleGovernance(moduleRepo ModuleRepo, moduleSvc *ModuleService, rbacSvc *RBACService) *GenerationOrchestrator {
	o.moduleRepo = moduleRepo
	o.moduleSvc = moduleSvc
	o.rbacSvc = rbacSvc
	return o
}

// WithReviewCommentRepo 注入审阅批注仓储，使 L2 三路径生成自动携带 persist_for_regen 长期审阅指导（ADR-06 T-ADR06-12）。
func (o *GenerationOrchestrator) WithReviewCommentRepo(reviewRepo ReviewCommentRepo) *GenerationOrchestrator {
	o.reviewRepo = reviewRepo
	return o
}

// WithRefDocService 注入架构参考文档服务，用于任务创建期冻结参考文档版本快照及执行期 Prompt/Verifier 注入（ADR-10）。
func (o *GenerationOrchestrator) WithRefDocService(refDocSvc *RefDocService) *GenerationOrchestrator {
	o.refDocSvc = refDocSvc
	return o
}

// WithPreGenRepo 注入前置交互对齐会话仓储，用于 GenTask 温会话 6 项校验交接（ADR-16 D-2）。
func (o *GenerationOrchestrator) WithPreGenRepo(repo PreGenSessionRepo) *GenerationOrchestrator {
	o.preGenRepo = repo
	return o
}

func (o *GenerationOrchestrator) acquireOpenCodeSlot(ctx context.Context) (func(), error) {
	if o.opencodeSem == nil {
		return func() {}, nil
	}
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case o.opencodeSem <- struct{}{}:
	}
	if ctx.Err() != nil {
		<-o.opencodeSem
		return nil, ctx.Err()
	}
	var once sync.Once
	return func() {
		once.Do(func() { <-o.opencodeSem })
	}, nil
}

// CheckEngineAvailable 校验单一 OpenCode Agent 运行时可用性（ADR-15 收敛，严禁暴露本地端口/密码）。
func (o *GenerationOrchestrator) CheckEngineAvailable(ctx context.Context, rawEngine string) (string, error) {
	trimmed := strings.TrimSpace(rawEngine)
	if trimmed != "" && strings.ToLower(trimmed) != models.EngineOpenCode {
		return "", &EngineUnavailableError{
			Engine: trimmed,
			Reason: fmt.Sprintf("ADR-15 已收敛为单一 OpenCode 引擎，不支持引擎 %q", trimmed),
		}
	}
	if !config.AppConfig.OpenCode.IsEnabled() {
		return "", &EngineUnavailableError{
			Engine: models.EngineOpenCode,
			Reason: "服务端配置已禁用 OpenCode 引擎",
		}
	}
	if o.agentRunner == nil {
		return "", &EngineUnavailableError{
			Engine: models.EngineOpenCode,
			Reason: "OpenCode 运行时未初始化",
		}
	}
	hc := o.agentRunner.HealthCheck(ctx)
	if !hc.Available {
		reason := strings.TrimSpace(hc.Reason)
		if reason == "" {
			reason = "常驻 opencode serve 不可用"
		}
		return "", &EngineUnavailableError{
			Engine: models.EngineOpenCode,
			Reason: reason,
		}
	}
	return models.EngineOpenCode, nil
}

// ListEngines 返回单常驻 OpenCode 运行时健康状态（严禁暴露本地端口、密码或 /api/config）。
func (o *GenerationOrchestrator) ListEngines(ctx context.Context) EnginesResponse {
	hc := agent.HealthStatus{Available: false, Reason: "OpenCode 运行时未初始化"}
	if o.agentRunner != nil {
		hc = o.agentRunner.HealthCheck(ctx)
	}
	ocAvailable := config.AppConfig.OpenCode.IsEnabled() && hc.Available
	ocReason := strings.TrimSpace(hc.Reason)
	if !config.AppConfig.OpenCode.IsEnabled() && ocReason == "" {
		ocReason = "服务端已禁用 OpenCode 引擎"
	}
	return EnginesResponse{
		DefaultEngine: models.EngineOpenCode,
		Engines: []EngineInfoVO{
			{
				Name:        models.EngineOpenCode,
				DisplayName: "OpenCode Agent 引擎",
				Available:   ocAvailable,
				Default:     true,
				Version:     hc.Version,
				InstanceGen: hc.InstanceGen,
				Reason:      ocReason,
			},
		},
	}
}

// ResolveLatestEngineForDocument ADR-15 收敛后固定返回 opencode。
func (o *GenerationOrchestrator) ResolveLatestEngineForDocument(_ context.Context, _ uint) string {
	return models.EngineOpenCode
}

func (o *GenerationOrchestrator) wrapScheduledJob(job ScheduledJob) ScheduledJob {
	wrapped := job.Run
	origDrop := job.OnDrop
	o.wg.Add(1)
	job.Run = func(runCtx context.Context) {
		defer o.wg.Done()
		wrapped(runCtx)
	}
	job.OnDrop = func() {
		defer o.wg.Done()
		if origDrop != nil {
			origDrop()
		}
	}
	return job
}

func (o *GenerationOrchestrator) dispatchJob(job ScheduledJob) error {
	job = o.wrapScheduledJob(job)
	if o.scheduler != nil {
		if err := o.scheduler.Enqueue(job); err != nil {
			o.wg.Done()
			return err
		}
		return nil
	}
	go job.Run(job.Ctx)
	return nil
}

func NewGenerationOrchestrator(
	masterRepo SharedMasterRepo,
	docTypeRepo DocTypeRepo,
	docTypeSvc *DocTypeService,
	snapSvc *SnapshotService,
	taskRepo TaskRepo,
	docRepo DocumentRepo,
	govRepo GovernanceRepo,
	maxConcurrency int,
) *GenerationOrchestrator {
	ocMaxConc := config.AppConfig.OpenCode.EffectiveMaxConcurrency()
	if maxConcurrency > 0 {
		ocMaxConc = maxConcurrency
	}
	baseCtx, baseCancel := context.WithCancel(context.Background())
	return &GenerationOrchestrator{
		masterRepo:  masterRepo,
		docTypeRepo: docTypeRepo,
		docTypeSvc:  docTypeSvc,
		snapSvc:     snapSvc,
		taskRepo:    taskRepo,
		docRepo:     docRepo,
		govRepo:     govRepo,
		eventHub:    NewTaskEventHub(),
		verifier:    verifier.New(),
		opencodeSem: make(chan struct{}, ocMaxConc),
		baseCtx:     baseCtx,
		baseCancel:  baseCancel,
		cancelFuncs: make(map[uint]context.CancelFunc),
	}
}

// CancelAll 立即取消所有运行中与排队中的生成/增量刷新/槽位重试任务（供优雅停机释放 Git 进程组与 LLM 请求）。
func (o *GenerationOrchestrator) CancelAll() {
	if o.baseCancel != nil {
		o.baseCancel()
	}
	o.cancelMu.Lock()
	cancels := make([]context.CancelFunc, 0, len(o.cancelFuncs))
	for _, fn := range o.cancelFuncs {
		if fn != nil {
			cancels = append(cancels, fn)
		}
	}
	o.cancelMu.Unlock()
	for _, fn := range cancels {
		fn()
	}
}

// WaitAll 等待所有运行中的后台生成协程退出（供单测与优雅停机使用）。
func (o *GenerationOrchestrator) WaitAll() {
	o.wg.Wait()
}

// WaitAllWithContext 在给定截止时间内等待所有运行中生成协程退出，超时返回 ctx.Err()。
func (o *GenerationOrchestrator) WaitAllWithContext(ctx context.Context) error {
	done := make(chan struct{})
	go func() {
		defer close(done)
		o.wg.Wait()
	}()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// SubmitGenerateTask 校验参数、两阶段预留队列容量并按 (Scope × DocType) 拆单入队（返回 202 视图）。
func (o *GenerationOrchestrator) SubmitGenerateTask(
	ctx context.Context,
	req GenerateTaskRequest,
	operatorID uint,
) (*GenerateTaskSubmitResponse, error) {
	if req.RepoID == 0 {
		return nil, fmt.Errorf("%w: repo_id 必填", ErrInvalidTaskParam)
	}
	normSubdir, err := sandbox.NormalizeSubdir(req.Subdirectory)
	if err != nil {
		return nil, err
	}

	rawSlugs := make([]string, 0, len(req.DocTypes)+1)
	if strings.TrimSpace(req.DocType) != "" {
		rawSlugs = append(rawSlugs, req.DocType)
	}
	rawSlugs = append(rawSlugs, req.DocTypes...)
	if len(rawSlugs) == 0 {
		return nil, fmt.Errorf("%w: doc_types 不能为空", ErrInvalidTaskParam)
	}

	taskKind := strings.TrimSpace(req.Mode)
	if taskKind == "" {
		taskKind = models.TaskKindGenerate
	}
	if taskKind != models.TaskKindGenerate && taskKind != models.TaskKindRegenerate {
		return nil, fmt.Errorf("%w: mode 仅支持 generate 或 regenerate", ErrInvalidTaskParam)
	}

	engine, engErr := o.CheckEngineAvailable(ctx, req.Engine)
	if engErr != nil {
		return nil, engErr
	}

	repo, err := o.masterRepo.GetRepository(ctx, req.RepoID)
	if err != nil {
		return nil, err
	}

	if req.ArchElementID != nil && *req.ArchElementID > 0 {
		el, elErr := o.masterRepo.GetArchElement(ctx, *req.ArchElementID)
		if elErr != nil {
			return nil, elErr
		}
		if el.RepoID == nil || *el.RepoID != repo.ID {
			return nil, fmt.Errorf("%w: arch_element_id 未绑定目标仓库 #%d", ErrInvalidTaskParam, repo.ID)
		}
		elSub, sErr := sandbox.NormalizeSubdir(el.Subdirectory)
		if sErr != nil || elSub != normSubdir {
			return nil, fmt.Errorf("%w: arch_element_id 与目标作用域 (%d, %q) 不匹配", ErrInvalidTaskParam, repo.ID, normSubdir)
		}
	}

	// 去重并校验全部勾选的 DocType 均存在且启用中
	seenSlugs := make(map[string]bool, len(rawSlugs))
	dedupSlugs := make([]string, 0, len(rawSlugs))
	for _, rawSlug := range rawSlugs {
		slug := strings.TrimSpace(rawSlug)
		if slug == "" || seenSlugs[slug] {
			continue
		}
		if err := doctype.ValidateSlug(slug); err != nil {
			return nil, fmt.Errorf("%w: %s", ErrDocTypeInactive, slug)
		}
		dt, rev, dtErr := o.docTypeRepo.GetBySlug(ctx, slug)
		if dtErr != nil || dt == nil || !dt.IsActive || rev == nil {
			return nil, fmt.Errorf("%w: %s", ErrDocTypeInactive, slug)
		}
		seenSlugs[slug] = true
		dedupSlugs = append(dedupSlugs, slug)
	}
	if len(dedupSlugs) == 0 {
		return nil, fmt.Errorf("%w: doc_types 不能为空", ErrInvalidTaskParam)
	}

	intentKind := models.NormalizeIntentKind(req.IntentKind)
	if !models.IsValidIntentKind(intentKind) {
		return nil, fmt.Errorf("%w: intent_kind 仅支持 reverse_focus 或 feature_design", ErrInvalidTaskParam)
	}
	if len(dedupSlugs) > 1 && intentKind == models.IntentKindFeatureDesign {
		return nil, ErrMultiDocFeatureDesign
	}

	briefJSON := datatypes.JSON("{}")
	if req.UserBrief != nil {
		bJSON, bErr := validateAndMarshalUserBrief(req.UserBrief, false)
		if bErr != nil {
			return nil, bErr
		}
		briefJSON = bJSON
	} else if len(req.rawBriefJSON) > 2 && strings.TrimSpace(string(req.rawBriefJSON)) != "null" {
		if findings := verifier.ScanChannelText(nil, "user_brief", string(req.rawBriefJSON)); len(findings) > 0 {
			return nil, &PreGenSecretBlockedError{Findings: findings}
		}
		briefJSON = req.rawBriefJSON
	}

	refName, err := o.resolveAndValidateTaskBranch(ctx, repo, req.RefName)
	if err != nil {
		return nil, err
	}

	modelOverride := strings.TrimSpace(req.Model)
	if modelOverride != "" && strings.Contains(modelOverride, "/") {
		if err := ValidateOpenCodeModelID(modelOverride); err != nil {
			return nil, fmt.Errorf("%w: %v", ErrInvalidTaskParam, err)
		}
	}

	// 步骤 1：两阶段队列容量预留（队列余量不足 N 时立刻返 429 QUEUE_FULL，零 DB 写入）
	var (
		commitSlots   func([]ScheduledJob) error
		rollbackSlots func()
	)
	if o.scheduler != nil {
		commitSlots, rollbackSlots, err = o.scheduler.ReserveSlots(models.TaskPriorityInteractive, len(dedupSlugs))
		if err != nil {
			return nil, err
		}
	}

	// 步骤 2：单事务批量创单（遵守 1 GenTask = 1 Scope × 1 DocType 硬不变量）
	tasks := make([]*models.GenTask, 0, len(dedupSlugs))
	for _, slug := range dedupSlugs {
		docTypesJSON, _ := json.Marshal([]string{slug})
		var refSnapJSON datatypes.JSON
		if len(req.inheritedRefSnapshotJSON) > 2 && strings.TrimSpace(string(req.inheritedRefSnapshotJSON)) != "null" && len(dedupSlugs) == 1 {
			refSnapJSON = req.inheritedRefSnapshotJSON
		} else if o.refDocSvc != nil {
			repoIDCopy := repo.ID
			eff, effErr := o.refDocSvc.ResolveEffectiveRefDocs(ctx, ResolveEffectiveRefDocsRequest{
				ArchElementID: req.ArchElementID,
				RepoID:        &repoIDCopy,
				Subdirectory:  normSubdir,
				DocTypeSlug:   slug,
				ExcludeDocIDs: req.ExcludeRefDocIDs,
			}, nil)
			if effErr != nil {
				if rollbackSlots != nil {
					rollbackSlots()
				}
				return nil, fmt.Errorf("解析生效参考文档失败: %w", effErr)
			}
			if len(eff.Snapshots) > 0 {
				b, _ := json.Marshal(eff.Snapshots)
				refSnapJSON = datatypes.JSON(b)
			}
		}
		tasks = append(tasks, &models.GenTask{
			RepoID:                   repo.ID,
			Subdirectory:             normSubdir,
			RefName:                  refName,
			TaskKind:                 taskKind,
			Engine:                   engine,
			ModelOverride:            modelOverride,
			PreGenSessionID:          req.PreGenSessionID,
			Priority:                 models.TaskPriorityInteractive,
			DocTypesJSON:             datatypes.JSON(docTypesJSON),
			ReferenceDocSnapshotJSON: refSnapJSON,
			IntentKind:               intentKind,
			GenerationBriefJSON:      briefJSON,
			Status:                   models.TaskStatusPending,
			ProgressPercent:          0,
			TriggeredBy:              operatorID,
		})
	}
	if err := o.taskRepo.CreateTasksBatch(ctx, tasks); err != nil {
		if rollbackSlots != nil {
			rollbackSlots()
		}
		return nil, fmt.Errorf("创建生成任务失败: %w", err)
	}

	// 步骤 3：注册可取消句柄、构建 VO 并原子提交入队
	jobs := make([]ScheduledJob, 0, len(tasks))
	taskVOs := make([]GenTaskDetailVO, 0, len(tasks))
	for i, task := range tasks {
		slug := dedupSlugs[i]
		taskID := task.ID
		taskCtx, cancel := context.WithCancel(o.baseCtx)
		o.registerCancel(taskID, cancel)

		job := ScheduledJob{
			ID:       fmt.Sprintf("gen-task-%d", taskID),
			UserID:   operatorID,
			Priority: task.Priority,
			Ctx:      taskCtx,
			Run: func(runCtx context.Context) {
				defer o.unregisterCancel(taskID)
				o.executeGenerateTask(runCtx, taskID, repo, []string{slug}, operatorID)
			},
			OnDrop: func() {
				o.unregisterCancel(taskID)
				cancel()
				o.markTaskCanceled(context.Background(), taskID, models.TaskStatusPending)
			},
		}
		jobs = append(jobs, job)
		taskVOs = append(taskVOs, toGenTaskDetailVO(task, repo.Name, "", nil))
	}

	if commitSlots != nil {
		wrappedJobs := make([]ScheduledJob, len(jobs))
		for i, j := range jobs {
			wrappedJobs[i] = o.wrapScheduledJob(j)
		}
		if err := commitSlots(wrappedJobs); err != nil {
			return nil, err
		}
	} else {
		for _, j := range jobs {
			wj := o.wrapScheduledJob(j)
			go wj.Run(wj.Ctx)
		}
	}

	return &GenerateTaskSubmitResponse{
		GenTaskDetailVO: taskVOs[0],
		CreatedCount:    len(taskVOs),
		Tasks:           taskVOs,
	}, nil
}

// IncrementalRefreshTaskInput 定义单篇文档章节级增量刷新任务入参（F-12 / SC-11）。
type IncrementalRefreshTaskInput struct {
	Document           *models.Document
	TargetSlots        []string        // 仅含受影响且非 locked 的槽位
	DriftedLockedSlots map[string]bool // 受漂移影响但被锁定的槽位（保留原字节并标 needs_drift_review=true）
	NeedSyncCode       bool
	Priority           string
	Engine             string
	Model              string
	ExcludeRefDocIDs   []uint
}

// SubmitIncrementalRefreshTask 发起单篇文档的章节级增量刷新任务（返回 202 视图）：
// 仅对 TargetSlots \ LockedSlots 调用 LLM，未受影响章节与 locked 章节 content_sha256 严格字节级不变。
func (o *GenerationOrchestrator) SubmitIncrementalRefreshTask(
	ctx context.Context,
	in IncrementalRefreshTaskInput,
	operatorID uint,
) (*GenTaskDetailVO, error) {
	if in.Document == nil || in.Document.ID == 0 {
		return nil, fmt.Errorf("%w: 文档不能为空", ErrInvalidTaskParam)
	}
	if len(in.TargetSlots) == 0 {
		return nil, fmt.Errorf("%w: 无可刷新的非锁定受影响槽位", ErrInvalidTaskParam)
	}
	repo, err := o.masterRepo.GetRepository(ctx, in.Document.RepoID)
	if err != nil {
		return nil, err
	}

	priority := in.Priority
	if !models.IsValidTaskPriority(priority) {
		priority = models.TaskPriorityInteractive
	}

	engineInput := in.Engine
	if strings.TrimSpace(engineInput) == "" {
		engineInput = o.ResolveLatestEngineForDocument(ctx, in.Document.ID)
	}
	engine, engErr := o.CheckEngineAvailable(ctx, engineInput)
	if engErr != nil {
		return nil, engErr
	}

	modelOverride := strings.TrimSpace(in.Model)
	if modelOverride != "" && strings.Contains(modelOverride, "/") {
		if err := ValidateOpenCodeModelID(modelOverride); err != nil {
			return nil, fmt.Errorf("%w: %v", ErrInvalidTaskParam, err)
		}
	}

	docTypesJSON, _ := json.Marshal([]string{in.Document.DocTypeSlug})
	targetSlotsJSON, _ := json.Marshal(in.TargetSlots)
	var refSnapJSON datatypes.JSON
	if o.refDocSvc != nil {
		repoIDCopy := repo.ID
		if eff, effErr := o.refDocSvc.ResolveEffectiveRefDocs(ctx, ResolveEffectiveRefDocsRequest{
			RepoID:        &repoIDCopy,
			Subdirectory:  in.Document.Subdirectory,
			DocTypeSlug:   in.Document.DocTypeSlug,
			ExcludeDocIDs: in.ExcludeRefDocIDs,
		}, nil); effErr == nil && eff != nil && len(eff.Snapshots) > 0 {
			b, _ := json.Marshal(eff.Snapshots)
			refSnapJSON = datatypes.JSON(b)
		}
	}
	docID := in.Document.ID
	var (
		inheritedPreGenID *uint
		inheritedIntent   = models.IntentKindReverseFocus
		inheritedBrief    = datatypes.JSON("{}")
	)
	if in.Document.CurrentRevisionNo > 0 && o.docRepo != nil {
		if latestRev, _, rErr := o.docRepo.GetRevisionWithSections(ctx, in.Document.ID, in.Document.CurrentRevisionNo); rErr == nil && latestRev != nil {
			inheritedPreGenID = latestRev.PreGenSessionID
			inheritedIntent = models.NormalizeIntentKind(latestRev.IntentKind)
			if len(latestRev.ProposedItemsJSON) > 2 && strings.TrimSpace(string(latestRev.ProposedItemsJSON)) != "null" {
				var propItems []agent.ProposedItemSpec
				if json.Unmarshal(latestRev.ProposedItemsJSON, &propItems) == nil && len(propItems) > 0 {
					bpBytes, _ := json.Marshal(map[string]any{"proposed_items": propItems})
					inheritedBrief = datatypes.JSON(bpBytes)
				}
			}
		}
	}
	task := &models.GenTask{
		RepoID:                   repo.ID,
		Subdirectory:             in.Document.Subdirectory,
		RefName:                  in.Document.RefName,
		TaskKind:                 models.TaskKindIncrementalRefresh,
		Engine:                   engine,
		ModelOverride:            modelOverride,
		PreGenSessionID:          inheritedPreGenID,
		IntentKind:               inheritedIntent,
		GenerationBriefJSON:      inheritedBrief,
		Priority:                 priority,
		DocTypesJSON:             datatypes.JSON(docTypesJSON),
		ReferenceDocSnapshotJSON: refSnapJSON,
		TargetDocumentID:         &docID,
		TargetSlotsJSON:          datatypes.JSON(targetSlotsJSON),
		Status:                   models.TaskStatusPending,
		ProgressPercent:          0,
		TriggeredBy:              operatorID,
	}
	if err := o.taskRepo.CreateTask(ctx, task); err != nil {
		return nil, fmt.Errorf("创建增量刷新任务失败: %w", err)
	}

	taskCtx, cancel := context.WithCancel(o.baseCtx)
	o.registerCancel(task.ID, cancel)

	docCopy := *in.Document
	targetSlotsCopy := append([]string(nil), in.TargetSlots...)
	lockedDriftCopy := make(map[string]bool, len(in.DriftedLockedSlots))
	for k, v := range in.DriftedLockedSlots {
		if v {
			lockedDriftCopy[k] = true
		}
	}

	if err := o.dispatchJob(ScheduledJob{
		ID:       fmt.Sprintf("inc-refresh-%d", task.ID),
		UserID:   operatorID,
		Priority: priority,
		Ctx:      taskCtx,
		Run: func(runCtx context.Context) {
			defer o.unregisterCancel(task.ID)
			o.executeIncrementalRefreshTask(runCtx, task.ID, repo, &docCopy, targetSlotsCopy, lockedDriftCopy, in.NeedSyncCode, task.Engine, operatorID)
		},
		OnDrop: func() {
			o.unregisterCancel(task.ID)
			cancel()
			o.markTaskCanceled(context.Background(), task.ID, models.TaskStatusPending)
		},
	}); err != nil {
		o.unregisterCancel(task.ID)
		cancel()
		o.markTaskFailed(ctx, task.ID, models.TaskStatusPending, "QUEUE_FULL", err.Error())
		return nil, err
	}

	vo := toGenTaskDetailVO(task, repo.Name, "", nil)
	return &vo, nil
}

// GetTaskScope 返回任务所属 (repo_id, subdirectory)，供 Handler 在取消/重试前做三层 RBAC 校验。
func (o *GenerationOrchestrator) GetTaskScope(ctx context.Context, taskID uint) (uint, string, error) {
	task, _, err := o.taskRepo.GetTaskWithSlots(ctx, taskID)
	if err != nil {
		return 0, "", err
	}
	return task.RepoID, task.Subdirectory, nil
}

// GetTaskScopesForCancel 返回取消任务前需校验的所有范围（普通任务为单个范围；批量任务包含所有子任务范围，空子列表时回退整仓 ""）。
func (o *GenerationOrchestrator) GetTaskScopesForCancel(ctx context.Context, taskID uint) (uint, []string, error) {
	task, _, err := o.taskRepo.GetTaskWithSlots(ctx, taskID)
	if err != nil {
		return 0, nil, err
	}
	if task.TaskKind != models.TaskKindBatch {
		return task.RepoID, []string{task.Subdirectory}, nil
	}
	children, cErr := o.taskRepo.ListChildTasks(ctx, taskID)
	if cErr != nil {
		return 0, nil, cErr
	}
	if len(children) == 0 {
		return task.RepoID, []string{""}, nil
	}
	seen := make(map[string]bool, len(children))
	scopes := make([]string, 0, len(children))
	for _, ch := range children {
		if !seen[ch.Subdirectory] {
			seen[ch.Subdirectory] = true
			scopes = append(scopes, ch.Subdirectory)
		}
	}
	return task.RepoID, scopes, nil
}

func (o *GenerationOrchestrator) resolveEffectiveBranch(ctx context.Context, repo *commonModels.Repository) string {
	targetBranch := ""
	if o != nil && o.moduleRepo != nil && repo != nil {
		if policy, err := o.moduleRepo.GetPolicy(ctx, repo.ID); err == nil && policy != nil {
			targetBranch = policy.TargetBranch
		}
	}
	if repo == nil {
		return models.ResolveEffectiveBranch("", targetBranch)
	}
	return models.ResolveEffectiveBranch(repo.Branch, targetBranch)
}

func (o *GenerationOrchestrator) resolveAndValidateTaskBranch(ctx context.Context, repo *commonModels.Repository, rawRefName string) (string, error) {
	effective := o.resolveEffectiveBranch(ctx, repo)
	reqRef := strings.TrimSpace(rawRefName)
	if reqRef == "" {
		return effective, nil
	}
	if err := gitsync.ValidateBranchName(reqRef); err != nil {
		return "", fmt.Errorf("%w: %s", ErrInvalidTaskParam, err.Error())
	}
	if reqRef == effective {
		return effective, nil
	}
	if effective == "master" && reqRef == "main" {
		return reqRef, nil
	}
	return "", fmt.Errorf("%w: 当前仓库已绑定跟踪分支 %q，请先通过单仓分支切换后再基于 %q 生成", ErrInvalidTaskParam, effective, reqRef)
}

func resolveUserDisplayName(u commonModels.User) string {
	if name := strings.TrimSpace(u.Name); name != "" {
		return name
	}
	return strings.TrimSpace(u.Username)
}

func summarizeBatchChildren(children []models.GenTask) *BatchSummaryVO {
	summary := &BatchSummaryVO{TotalChildren: len(children)}
	for i := range children {
		switch children[i].Status {
		case models.TaskStatusReady:
			summary.CompletedChildren++
		case models.TaskStatusFailed:
			summary.FailedChildren++
		case models.TaskStatusCanceled:
			summary.CanceledChildren++
		default:
			summary.RunningChildren++
		}
	}
	return summary
}

// GetTaskDetail 获取主任务详情、预算熔断建议、全部槽位子任务状态及批量子任务列表。
func (o *GenerationOrchestrator) GetTaskDetail(ctx context.Context, taskID uint) (*GenTaskDetailVO, error) {
	task, slots, err := o.taskRepo.GetTaskWithSlots(ctx, taskID)
	if err != nil {
		return nil, err
	}
	repoName := ""
	if repo, rErr := o.masterRepo.GetRepository(ctx, task.RepoID); rErr == nil && repo != nil {
		repoName = repo.Name
	}
	commitSHA := ""
	if task.SnapshotID != nil && o.snapSvc != nil && o.snapSvc.snapRepo != nil {
		if snap, sErr := o.snapSvc.snapRepo.GetByID(ctx, *task.SnapshotID); sErr == nil && snap != nil {
			commitSHA = snap.CommitSHA
		}
	}
	vo := toGenTaskDetailVO(task, repoName, commitSHA, slots)
	if task.TriggeredBy > 0 && o.masterRepo != nil {
		if usersMap, uErr := o.masterRepo.GetUsersByIDs(ctx, []uint{task.TriggeredBy}); uErr == nil {
			if u, exists := usersMap[task.TriggeredBy]; exists {
				vo.TriggeredByName = resolveUserDisplayName(u)
			}
		}
	}
	if task.TaskKind == models.TaskKindBatch {
		children, cErr := o.taskRepo.ListChildTasks(ctx, task.ID)
		if cErr == nil {
			childVOs := make([]GenTaskDetailVO, 0, len(children))
			for i := range children {
				childVOs = append(childVOs, toGenTaskDetailVO(&children[i], repoName, "", nil))
			}
			vo.ChildTasks = childVOs
			vo.BatchSummary = summarizeBatchChildren(children)
		}
	}
	return &vo, nil
}

// ListTasks 分页查询任务执行历史，并批量富化仓库名称、触发人姓名、批量摘要与作用域写权限。
func (o *GenerationOrchestrator) ListTasks(
	ctx context.Context,
	user *commonModels.User,
	filter models.TaskListFilter,
	page, pageSize int,
) (*TaskListResponse, error) {
	p, ps := NormalizePagination(page, pageSize)
	filter.Offset = (p - 1) * ps
	filter.Limit = ps

	summaryRec, err := o.taskRepo.CountTaskSummary(ctx, filter)
	if err != nil {
		return nil, err
	}

	tasks, total, err := o.taskRepo.ListTasks(ctx, filter)
	if err != nil {
		return nil, err
	}

	repoNameMap := make(map[uint]string)
	userIDSet := make(map[uint]bool)
	var userIDs []uint
	if o.masterRepo != nil {
		if repos, rErr := o.masterRepo.ListAllActiveRepositories(ctx, nil); rErr == nil {
			for i := range repos {
				repoNameMap[repos[i].ID] = repos[i].Name
			}
		}
	}
	for i := range tasks {
		if _, ok := repoNameMap[tasks[i].RepoID]; !ok && o.masterRepo != nil {
			if repo, rErr := o.masterRepo.GetRepository(ctx, tasks[i].RepoID); rErr == nil && repo != nil {
				repoNameMap[tasks[i].RepoID] = repo.Name
			}
		}
		uid := tasks[i].TriggeredBy
		if uid > 0 && !userIDSet[uid] {
			userIDSet[uid] = true
			userIDs = append(userIDs, uid)
		}
	}

	userNameMap := make(map[uint]string, len(userIDs))
	if len(userIDs) > 0 && o.masterRepo != nil {
		if usersMap, uErr := o.masterRepo.GetUsersByIDs(ctx, userIDs); uErr == nil {
			for uid, u := range usersMap {
				userNameMap[uid] = resolveUserDisplayName(u)
			}
		}
	}

	rbac := o.rbacSvc
	if rbac == nil && o.masterRepo != nil {
		rbac = NewRBACService(o.masterRepo)
	}
	type scopePermKey struct {
		repoID uint
		subdir string
	}
	permCache := make(map[scopePermKey]bool)

	items := make([]GenTaskDetailVO, 0, len(tasks))
	for i := range tasks {
		t := &tasks[i]
		vo := toGenTaskDetailVO(t, repoNameMap[t.RepoID], "", nil)
		vo.TriggeredByName = userNameMap[t.TriggeredBy]
		if t.TaskKind == models.TaskKindBatch {
			if children, cErr := o.taskRepo.ListChildTasks(ctx, t.ID); cErr == nil {
				vo.BatchSummary = summarizeBatchChildren(children)
			}
		}
		if user != nil {
			key := scopePermKey{repoID: t.RepoID, subdir: t.Subdirectory}
			canWrite, cached := permCache[key]
			if !cached {
				if rbac != nil {
					if allowed, permErr := rbac.CheckScopeWritePermission(ctx, user, t.RepoID, t.Subdirectory); permErr == nil {
						canWrite = allowed
					}
				} else {
					canWrite = user.HasRole(config.AdminRole)
				}
				permCache[key] = canWrite
			}
			vo.CanWrite = canWrite
		}
		items = append(items, vo)
	}

	return &TaskListResponse{
		Items:    items,
		Total:    total,
		Page:     p,
		PageSize: ps,
		Summary: &TaskSummaryVO{
			Total:    summaryRec.Total,
			Active:   summaryRec.Active,
			Ready:    summaryRec.Ready,
			Failed:   summaryRec.Failed,
			Canceled: summaryRec.Canceled,
		},
	}, nil
}

// CancelTask 取消排队中或运行中的任务，立即终止后续 LLM 请求并清理未执行槽位；若为批量父任务则级联取消所有非终态子任务。
func (o *GenerationOrchestrator) CancelTask(ctx context.Context, taskID uint) (*CancelTaskVO, error) {
	task, slots, err := o.taskRepo.GetTaskWithSlots(ctx, taskID)
	if err != nil {
		return nil, err
	}

	if task.Status == models.TaskStatusReady || task.Status == models.TaskStatusFailed || task.Status == models.TaskStatusCanceled {
		return nil, ErrTaskAlreadyTerminal
	}

	// 立即触发 ctx 取消（中止正在进行的 HTTP/Git 调用并阻断后续槽位发出 LLM 请求）
	o.triggerCancel(taskID)

	// 若任务已绑定常驻 OpenCode 会话，异步调用 /interrupt 中止模型循环（不阻塞取消接口返回）
	if o.agentRunner != nil && strings.TrimSpace(task.AgentSessionID) != "" {
		sessID := strings.TrimSpace(task.AgentSessionID)
		go func() {
			iCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			if iErr := o.agentRunner.Interrupt(iCtx, sessID); iErr != nil {
				log.Printf("[%s] 中断 OpenCode 会话 %s 失败（可忽略）: %v", config.ServiceName, sessID, iErr)
			}
		}()
	}

	now := time.Now()
	transitionFn := o.taskRepo.TransitionTaskStatus
	if task.TaskKind == models.TaskKindBatch {
		transitionFn = o.taskRepo.TransitionBatchTaskStatus
	}
	for _, fromStatus := range []string{task.Status, models.TaskStatusPending, models.TaskStatusExtracting, models.TaskStatusGenerating} {
		if transErr := transitionFn(ctx, taskID, fromStatus, models.TaskStatusCanceled, map[string]any{
			"error_code":    "TASK_CANCELED",
			"error_message": "任务已被用户主动取消",
			"finished_at":   now,
		}); transErr == nil {
			break
		}
	}

	for i := range slots {
		if slots[i].Status == models.SlotTaskPending || slots[i].Status == models.SlotTaskRunning {
			slots[i].Status = models.SlotTaskCanceled
			slots[i].FinishedAt = &now
			_ = o.taskRepo.UpdateSlotTask(ctx, &slots[i])
		}
	}

	// 批量父任务：级联取消全部未终态子任务，并阻止阶段二整仓子任务继续提交
	if task.TaskKind == models.TaskKindBatch {
		if children, cErr := o.taskRepo.ListChildTasks(ctx, taskID); cErr == nil {
			for _, ch := range children {
				if ch.Status != models.TaskStatusReady && ch.Status != models.TaskStatusFailed && ch.Status != models.TaskStatusCanceled {
					_, _ = o.CancelTask(ctx, ch.ID)
				}
			}
		}
	}

	return &CancelTaskVO{
		ID:     taskID,
		Status: models.TaskStatusCanceled,
	}, nil
}

// RetryTask 对已终态（failed / canceled / ready）的主任务或子任务发起任务级重试或重新生成，创建新任务并保留既有执行历史（202）。
func (o *GenerationOrchestrator) RetryTask(
	ctx context.Context,
	taskID uint,
	req RetryTaskRequest,
	operator *commonModels.User,
) (*GenerateTaskSubmitResponse, error) {
	task, _, err := o.taskRepo.GetTaskWithSlots(ctx, taskID)
	if err != nil {
		return nil, err
	}
	if task.Status != models.TaskStatusFailed && task.Status != models.TaskStatusCanceled && task.Status != models.TaskStatusReady {
		return nil, ErrTaskNotRetryable
	}

	reqMode := strings.TrimSpace(req.Mode)
	if reqMode != "" && reqMode != models.TaskKindGenerate && reqMode != models.TaskKindRegenerate {
		return nil, fmt.Errorf("%w: mode 仅支持 generate 或 regenerate", ErrInvalidTaskParam)
	}

	engineInput := strings.TrimSpace(req.Engine)
	if engineInput == "" {
		// ADR-15：重试历史旧引擎（含 native）任务时自动升级为单一 OpenCode 引擎
		engineInput = models.EngineOpenCode
	}

	repo, err := o.masterRepo.GetRepository(ctx, task.RepoID)
	if err != nil {
		return nil, err
	}

	refName, branchErr := o.resolveAndValidateTaskBranch(ctx, repo, task.RefName)
	if branchErr != nil {
		refName = o.resolveEffectiveBranch(ctx, repo)
	}

	var operatorID uint
	if operator != nil {
		operatorID = operator.ID
	}

	var docTypes []string
	_ = json.Unmarshal(task.DocTypesJSON, &docTypes)

	switch task.TaskKind {
	case models.TaskKindBatch:
		return o.retryBatchTask(ctx, task, docTypes, req, reqMode, engineInput, refName, operator)
	case models.TaskKindIncrementalRefresh:
		return o.retryIncrementalRefreshTask(ctx, task, docTypes, engineInput, refName, operatorID)
	default:
		if len(docTypes) == 0 {
			return nil, fmt.Errorf("%w: 原任务缺少文档类型配置", ErrInvalidTaskParam)
		}
		mode := reqMode
		if mode == "" {
			if task.Status == models.TaskStatusReady {
				mode = models.TaskKindRegenerate
			} else if task.TaskKind == models.TaskKindRegenerate {
				mode = models.TaskKindRegenerate
			} else {
				mode = models.TaskKindGenerate
			}
		}
		return o.SubmitGenerateTask(ctx, GenerateTaskRequest{
			RepoID:                   task.RepoID,
			Subdirectory:             task.Subdirectory,
			RefName:                  refName,
			DocTypes:                 docTypes,
			Mode:                     mode,
			Engine:                   engineInput,
			Model:                    task.ModelOverride,
			IntentKind:               task.IntentKind,
			PreGenSessionID:          task.PreGenSessionID,
			rawBriefJSON:             task.GenerationBriefJSON,
			inheritedRefSnapshotJSON: task.ReferenceDocSnapshotJSON,
		}, operatorID)
	}
}

func (o *GenerationOrchestrator) retryBatchTask(
	ctx context.Context,
	task *models.GenTask,
	docTypes []string,
	req RetryTaskRequest,
	reqMode string,
	engineInput string,
	refName string,
	operator *commonModels.User,
) (*GenerateTaskSubmitResponse, error) {
	children, err := o.taskRepo.ListChildTasks(ctx, task.ID)
	if err != nil {
		return nil, err
	}

	var (
		allModules       bool
		subdirectories   []string
		includeRepoScope bool
		batchDocTypes    = docTypes
		hasAbnormalChild bool
		firstChildMode   string
	)

	if len(children) == 0 {
		allModules = true
		includeRepoScope = true
	} else {
		var (
			allSubdirs      []string
			seenAllSub      = make(map[string]bool)
			hadRepoScope    bool
			failedSubdirs   []string
			seenFailSub     = make(map[string]bool)
			repoScopeFailed bool
			failedDocTypes  []string
			seenFailDT      = make(map[string]bool)
		)
		for i := range children {
			ch := &children[i]
			if firstChildMode == "" && (ch.TaskKind == models.TaskKindGenerate || ch.TaskKind == models.TaskKindRegenerate) {
				firstChildMode = ch.TaskKind
			}
			if ch.Subdirectory == "" {
				hadRepoScope = true
			} else if !seenAllSub[ch.Subdirectory] {
				seenAllSub[ch.Subdirectory] = true
				allSubdirs = append(allSubdirs, ch.Subdirectory)
			}
			if ch.Status == models.TaskStatusFailed || ch.Status == models.TaskStatusCanceled {
				hasAbnormalChild = true
				if ch.Subdirectory == "" {
					repoScopeFailed = true
				} else if !seenFailSub[ch.Subdirectory] {
					seenFailSub[ch.Subdirectory] = true
					failedSubdirs = append(failedSubdirs, ch.Subdirectory)
				}
				var chDTs []string
				_ = json.Unmarshal(ch.DocTypesJSON, &chDTs)
				for _, slug := range chDTs {
					s := strings.TrimSpace(slug)
					if s != "" && !seenFailDT[s] {
						seenFailDT[s] = true
						failedDocTypes = append(failedDocTypes, s)
					}
				}
			}
		}

		onlyFailed := req.OnlyFailed == nil || *req.OnlyFailed
		if onlyFailed && (len(failedSubdirs) > 0 || repoScopeFailed) {
			subdirectories = failedSubdirs
			includeRepoScope = repoScopeFailed
			if len(failedDocTypes) > 0 {
				batchDocTypes = failedDocTypes
			}
		} else {
			subdirectories = allSubdirs
			includeRepoScope = hadRepoScope
			if len(subdirectories) == 0 && !includeRepoScope {
				allModules = true
				includeRepoScope = true
			}
		}
	}

	mode := reqMode
	if mode == "" {
		if task.Status == models.TaskStatusReady && !hasAbnormalChild {
			mode = models.TaskKindRegenerate
		} else if firstChildMode != "" {
			mode = firstChildMode
		} else {
			mode = models.TaskKindGenerate
		}
	}

	vo, err := o.SubmitBatchGenerateTask(ctx, BatchGenerateRequest{
		RepoID:           task.RepoID,
		RefName:          refName,
		Subdirectories:   subdirectories,
		AllModules:       allModules,
		IncludeRepoScope: includeRepoScope,
		DocTypes:         batchDocTypes,
		Mode:             mode,
		Engine:           engineInput,
		Model:            task.ModelOverride,
		rawBriefJSON:     task.GenerationBriefJSON,
	}, operator)
	if err != nil {
		return nil, err
	}
	return &GenerateTaskSubmitResponse{
		GenTaskDetailVO: *vo,
		CreatedCount:    1,
		Tasks:           []GenTaskDetailVO{*vo},
	}, nil
}

func (o *GenerationOrchestrator) retryIncrementalRefreshTask(
	ctx context.Context,
	task *models.GenTask,
	docTypes []string,
	engineInput string,
	refName string,
	operatorID uint,
) (*GenerateTaskSubmitResponse, error) {
	var (
		doc *models.Document
		err error
	)
	if task.TargetDocumentID != nil && *task.TargetDocumentID > 0 {
		doc, err = o.docRepo.GetByID(ctx, *task.TargetDocumentID)
	} else if len(docTypes) > 0 && strings.TrimSpace(docTypes[0]) != "" {
		doc, err = o.docRepo.GetByScope(ctx, task.RepoID, task.Subdirectory, refName, strings.TrimSpace(docTypes[0]))
	} else {
		return nil, fmt.Errorf("%w: 原增量刷新任务缺少目标文档信息", ErrInvalidTaskParam)
	}
	if err != nil {
		return nil, err
	}
	if doc == nil || doc.CurrentRevisionNo <= 0 {
		return nil, fmt.Errorf("%w: 目标文档尚无基础修订，无法重试增量刷新", ErrInvalidTaskParam)
	}

	var targetSlots []string
	_ = json.Unmarshal(task.TargetSlotsJSON, &targetSlots)
	if len(targetSlots) == 0 {
		return nil, fmt.Errorf("%w: 原增量刷新任务缺少目标槽位列表", ErrInvalidTaskParam)
	}

	curRev, curEvs, err := o.docRepo.GetRevisionWithSections(ctx, doc.ID, doc.CurrentRevisionNo)
	if err != nil {
		return nil, err
	}
	snaps := overlaySectionMetadata(unmarshalSectionSnapshots(curRev.SectionsJSON), curEvs)
	ownershipBySlot := make(map[string]string, len(snaps))
	for _, sn := range snaps {
		ownershipBySlot[sn.SlotID] = sn.Ownership
	}

	refreshSlots := make([]string, 0, len(targetSlots))
	driftedLocked := make(map[string]bool)
	seenSlot := make(map[string]bool, len(targetSlots))
	for _, rawSid := range targetSlots {
		sid := strings.TrimSpace(rawSid)
		if sid == "" || seenSlot[sid] {
			continue
		}
		seenSlot[sid] = true
		if ownershipBySlot[sid] == models.OwnershipLocked {
			driftedLocked[sid] = true
			continue
		}
		refreshSlots = append(refreshSlots, sid)
	}
	if len(refreshSlots) == 0 {
		return nil, fmt.Errorf("%w: 目标槽位均已被人工锁定，无可刷新的非锁定槽位", ErrInvalidTaskParam)
	}

	vo, err := o.SubmitIncrementalRefreshTask(ctx, IncrementalRefreshTaskInput{
		Document:           doc,
		TargetSlots:        refreshSlots,
		DriftedLockedSlots: driftedLocked,
		NeedSyncCode:       true,
		Priority:           models.TaskPriorityInteractive,
		Engine:             engineInput,
	}, operatorID)
	if err != nil {
		return nil, err
	}
	return &GenerateTaskSubmitResponse{
		GenTaskDetailVO: *vo,
		CreatedCount:    1,
		Tasks:           []GenTaskDetailVO{*vo},
	}, nil
}

// RetrySlotTask 对单个失败槽位发起独立重试（其余已完成槽位内容字节级不变，F-05）。
func (o *GenerationOrchestrator) RetrySlotTask(
	ctx context.Context,
	taskID, slotTaskID uint,
	operatorID uint,
) (*GenSlotTaskVO, error) {
	task, _, err := o.taskRepo.GetTaskWithSlots(ctx, taskID)
	if err != nil {
		return nil, err
	}
	slotTask, err := o.taskRepo.GetSlotTask(ctx, taskID, slotTaskID)
	if err != nil {
		return nil, err
	}
	if slotTask.Status != models.SlotTaskFailed {
		return nil, ErrSlotNotRetryable
	}
	if task.SnapshotID == nil {
		return nil, fmt.Errorf("%w: 任务尚未生成有效快照，请重新触发整篇生成", ErrInvalidTaskParam)
	}

	slotTask.Status = models.SlotTaskPending
	slotTask.AttemptCount++
	slotTask.ErrorMessage = ""
	slotTask.FinishedAt = nil
	if err := o.taskRepo.UpdateSlotTask(ctx, slotTask); err != nil {
		return nil, err
	}

	o.EventHub().Publish(TaskEventVO{
		TaskID:    taskID,
		Type:      "step",
		SlotID:    slotTask.SlotID,
		Summary:   fmt.Sprintf("已提交槽位重试（第 %d 次尝试），等待工作区就绪...", slotTask.AttemptCount),
		Timestamp: time.Now(),
	})

	retrySlotID := slotTask.ID
	o.wg.Add(1)
	go func() {
		defer o.wg.Done()
		o.executeSingleSlotRetry(o.baseCtx, task, retrySlotID, operatorID)
	}()

	vo := toGenSlotTaskVO(slotTask)
	return &vo, nil
}

func (o *GenerationOrchestrator) executeGenerateTask(
	ctx context.Context,
	taskID uint,
	repo *commonModels.Repository,
	slugs []string,
	operatorID uint,
) {
	dbCtx := context.Background()
	now := time.Now()

	if err := o.taskRepo.TransitionTaskStatus(dbCtx, taskID, models.TaskStatusPending, models.TaskStatusExtracting, map[string]any{
		"started_at":       now,
		"progress_percent": 10,
	}); err != nil {
		return
	}

	if ctx.Err() != nil {
		o.markTaskCanceled(dbCtx, taskID, models.TaskStatusExtracting)
		return
	}

	task, _, err := o.taskRepo.GetTaskWithSlots(dbCtx, taskID)
	if err != nil {
		return
	}

	o.executeGenerateTaskWithAgentRunner(ctx, dbCtx, taskID, task, repo, slugs, operatorID)
}

func (o *GenerationOrchestrator) executeIncrementalRefreshTask(
	ctx context.Context,
	taskID uint,
	repo *commonModels.Repository,
	doc *models.Document,
	targetSlots []string,
	driftedLockedSlots map[string]bool,
	_ bool,
	_ string,
	operatorID uint,
) {
	dbCtx := context.Background()
	now := time.Now()

	if err := o.taskRepo.TransitionTaskStatus(dbCtx, taskID, models.TaskStatusPending, models.TaskStatusExtracting, map[string]any{
		"started_at":       now,
		"progress_percent": 10,
	}); err != nil {
		return
	}
	if ctx.Err() != nil {
		o.markTaskCanceled(dbCtx, taskID, models.TaskStatusExtracting)
		return
	}

	o.executeIncrementalRefreshWithAgentRunner(ctx, dbCtx, taskID, repo, doc, targetSlots, driftedLockedSlots, operatorID)
}

func (o *GenerationOrchestrator) executeSingleSlotRetry(
	ctx context.Context,
	task *models.GenTask,
	slotTaskID uint,
	operatorID uint,
) {
	o.executeSingleSlotRetryWithAgentRunner(ctx, task, slotTaskID, operatorID)
}

func (o *GenerationOrchestrator) loadDocTypeAssetFromRevision(rev *models.DocTypeRevision, slug string) (*doctype.AssetBundle, error) {
	var meta doctype.Meta
	if err := json.Unmarshal(rev.MetaJSON, &meta); err != nil {
		return nil, fmt.Errorf("解析 DocType %s 修订元数据失败: %w", slug, err)
	}
	return &doctype.AssetBundle{
		Slug:               slug,
		Meta:               meta,
		RawMetaJSON:        rev.MetaJSON,
		TemplateMD:         rev.TemplateMD,
		GenerationPromptMD: rev.GenerationPromptMD,
		RefinePromptMD:     rev.RefinePromptMD,
		AggregateHash:      rev.AggregateHash,
		PromptHash:         rev.PromptHash,
	}, nil
}

func (o *GenerationOrchestrator) failRetrySlot(ctx context.Context, st *models.GenSlotTask, msg string) {
	now := time.Now()
	st.Status = models.SlotTaskFailed
	st.ErrorMessage = msg
	st.FinishedAt = &now
	_ = o.taskRepo.UpdateSlotTask(ctx, st)
	o.EventHub().Publish(TaskEventVO{
		TaskID:    st.TaskID,
		Type:      "slot_failed",
		SlotID:    st.SlotID,
		Summary:   "槽位重试失败：" + msg,
		Timestamp: now,
	})
}

func (o *GenerationOrchestrator) markTaskFailed(ctx context.Context, taskID uint, fromStatus, errCode, errMsg string) {
	now := time.Now()
	updates := map[string]any{
		"error_code":    errCode,
		"error_message": errMsg,
		"finished_at":   now,
	}
	_ = o.taskRepo.TransitionTaskStatus(ctx, taskID, fromStatus, models.TaskStatusFailed, updates)
}

func (o *GenerationOrchestrator) markTaskCanceled(ctx context.Context, taskID uint, fromStatus string) {
	now := time.Now()
	_ = o.taskRepo.TransitionTaskStatus(ctx, taskID, fromStatus, models.TaskStatusCanceled, map[string]any{
		"error_code":    "TASK_CANCELED",
		"error_message": "任务已被取消",
		"finished_at":   now,
	})
}

func (o *GenerationOrchestrator) registerCancel(taskID uint, cancel context.CancelFunc) {
	o.cancelMu.Lock()
	defer o.cancelMu.Unlock()
	o.cancelFuncs[taskID] = cancel
}

func (o *GenerationOrchestrator) triggerCancel(taskID uint) {
	o.cancelMu.Lock()
	cancel, ok := o.cancelFuncs[taskID]
	o.cancelMu.Unlock()
	if ok && cancel != nil {
		cancel()
	}
}

func (o *GenerationOrchestrator) unregisterCancel(taskID uint) {
	o.cancelMu.Lock()
	defer o.cancelMu.Unlock()
	delete(o.cancelFuncs, taskID)
}

func assembleFullMarkdown(templateMD string, sections []models.DocumentSectionSnapshot) string {
	out := templateMD
	var orphans []models.DocumentSectionSnapshot
	for _, s := range sections {
		if s.IsOrphan {
			orphans = append(orphans, s)
			continue
		}
		marker := fmt.Sprintf("<!-- slot:%s -->", s.SlotID)
		replacement := marker + "\n" + strings.TrimSpace(s.Markdown) + "\n"
		if strings.Contains(out, marker) {
			out = strings.Replace(out, marker, replacement, 1)
		} else {
			out += fmt.Sprintf("\n## %s\n%s\n%s\n", s.Title, marker, strings.TrimSpace(s.Markdown))
		}
	}
	if len(orphans) > 0 {
		out += "\n## [孤立章节 - 待人工处置]\n"
		for _, oSec := range orphans {
			out += fmt.Sprintf("\n### %s (`%s`)\n%s\n", oSec.Title, oSec.SlotID, strings.TrimSpace(oSec.Markdown))
		}
	}
	return out
}

func buildDocumentTitle(repoName, subdir, displayName string) string {
	if subdir != "" {
		return fmt.Sprintf("%s (%s) %s", repoName, subdir, displayName)
	}
	return fmt.Sprintf("%s %s", repoName, displayName)
}

func sha256Hex(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

func toGenTaskDetailVO(t *models.GenTask, repoName, commitSHA string, slots []models.GenSlotTask) GenTaskDetailVO {
	var docTypes []string
	_ = json.Unmarshal(t.DocTypesJSON, &docTypes)
	if docTypes == nil {
		docTypes = []string{}
	}

	var slotVOs []GenSlotTaskVO
	if len(slots) > 0 {
		slotVOs = make([]GenSlotTaskVO, 0, len(slots))
		for i := range slots {
			slotVOs = append(slotVOs, toGenSlotTaskVO(&slots[i]))
		}
	}

	var targetSlots []string
	if len(t.TargetSlotsJSON) > 2 {
		_ = json.Unmarshal(t.TargetSlotsJSON, &targetSlots)
	}

	var briefRaw json.RawMessage
	if trimmed := strings.TrimSpace(string(t.GenerationBriefJSON)); trimmed != "" && trimmed != "{}" && trimmed != "null" {
		briefRaw = json.RawMessage(trimmed)
	}

	return GenTaskDetailVO{
		ID:               t.ID,
		ParentTaskID:     t.ParentTaskID,
		RepoID:           t.RepoID,
		RepoName:         repoName,
		Subdirectory:     t.Subdirectory,
		RefName:          t.RefName,
		SnapshotID:       t.SnapshotID,
		CommitSHA:        commitSHA,
		TaskKind:         t.TaskKind,
		Engine:           models.NormalizeEngine(t.Engine),
		ModelOverride:    t.ModelOverride,
		RunAttemptID:     t.RunAttemptID,
		InstanceGen:      t.InstanceGen,
		AgentSessionID:   t.AgentSessionID,
		PromptMsgID:      t.PromptMsgID,
		BaseRevisionNo:   t.BaseRevisionNo,
		PreGenSessionID:  t.PreGenSessionID,
		Priority:         t.Priority,
		DocTypes:         docTypes,
		TargetDocumentID: t.TargetDocumentID,
		TargetSlots:      targetSlots,
		IntentKind:       models.NormalizeIntentKind(t.IntentKind),
		GenerationBrief:  briefRaw,
		Status:           t.Status,
		ProgressPercent:  t.ProgressPercent,
		ErrorCode:        t.ErrorCode,
		ErrorMessage:     t.ErrorMessage,
		SlotTasks:        slotVOs,
		ReferenceDocs:    unmarshalTaskRefDocSnapshots(t.ReferenceDocSnapshotJSON),
		TriggeredBy:      t.TriggeredBy,
		StartedAt:        t.StartedAt,
		FinishedAt:       t.FinishedAt,
		CreatedAt:        t.CreatedAt,
	}
}

func toGenSlotTaskVO(s *models.GenSlotTask) GenSlotTaskVO {
	return GenSlotTaskVO{
		ID:                s.ID,
		DocTypeSlug:       s.DocTypeSlug,
		DocTypeRevisionID: s.DocTypeRevisionID,
		SlotID:            s.SlotID,
		DocumentID:        s.DocumentID,
		Status:            s.Status,
		AttemptCount:      s.AttemptCount,
		ModelName:         s.ModelName,
		ErrorMessage:      s.ErrorMessage,
		StartedAt:         s.StartedAt,
		FinishedAt:        s.FinishedAt,
	}
}

func (o *GenerationOrchestrator) resolveTaskRefDocSnapshots(task *models.GenTask) []models.TaskReferenceDocSnapshot {
	if task == nil {
		return nil
	}
	return unmarshalTaskRefDocSnapshots(task.ReferenceDocSnapshotJSON)
}

func (o *GenerationOrchestrator) isWholeRepoRollup(ctx context.Context, repoID uint, subdir string) bool {
	if strings.TrimSpace(subdir) != "" {
		return false
	}
	if o.moduleRepo != nil {
		if mods, err := o.moduleRepo.ListModulesByRepo(ctx, repoID); err == nil {
			activeCount := 0
			for _, m := range mods {
				if m.Status == models.ModuleStatusActive && strings.TrimSpace(m.Subdirectory) != "" {
					activeCount++
				}
			}
			if activeCount >= 2 {
				return true
			}
		}
	}
	if o.masterRepo != nil {
		if elems, err := o.masterRepo.ListArchElementsByRepo(ctx, repoID); err == nil {
			subCount := 0
			for _, el := range elems {
				if el.Type == models.RefDocScopeModule && el.RepoID != nil && *el.RepoID == repoID && strings.TrimSpace(el.Subdirectory) != "" {
					subCount++
				}
			}
			if subCount >= 2 {
				return true
			}
		}
	}
	return false
}

func truncateRunes(s string, maxRunes int) string {
	if maxRunes <= 0 {
		return s
	}
	r := []rune(s)
	if len(r) <= maxRunes {
		return s
	}
	return string(r[:maxRunes])
}

func (o *GenerationOrchestrator) buildReviewGuidanceMap(ctx context.Context, docID uint) map[string][]string {
	if o == nil || o.reviewRepo == nil || docID == 0 {
		return nil
	}
	rows, err := o.reviewRepo.ListPersistentByDocument(ctx, docID)
	if err != nil || len(rows) == 0 {
		return nil
	}
	out := make(map[string][]string)
	for _, r := range rows {
		text := strings.TrimSpace(r.Content)
		if text == "" {
			continue
		}
		line := fmt.Sprintf("[%s #%d] %s", r.Category, r.CommentNo, text)
		if r.ScopeType == models.ReviewScopeGlobal || strings.TrimSpace(r.SlotID) == "" {
			out[""] = append(out[""], "[全局约束] "+line)
		} else {
			out[r.SlotID] = append(out[r.SlotID], line)
		}
	}
	return out
}
