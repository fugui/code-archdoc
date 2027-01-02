package services

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"code-archdoc/config"
	"code-archdoc/models"
	"code-archdoc/pkg/agent"
	"code-archdoc/pkg/doctype"
	"code-archdoc/pkg/sandbox"
	"code-archdoc/pkg/verifier"
	commonModels "code-common/backend/models"

	"github.com/google/uuid"
	"gorm.io/datatypes"
)

var (
	// ErrPreGenBusyConflict 会话正在执行推理或当前状态不允许该跃迁（HTTP 409 PREGEN_BUSY_CONFLICT）。
	ErrPreGenBusyConflict = errors.New("当前引导共创会话正忙或状态不允许该操作，请稍后重试")
	// ErrPreGenMaxRoundsExceeded 追问轮次已达上限（HTTP 400 PREGEN_MAX_ROUNDS_EXCEEDED）。
	ErrPreGenMaxRoundsExceeded = errors.New("已达到问答追问轮次上限，请直接整理生成写作蓝图")
	// ErrPreGenForbidden 无权查看或修改该未确认引导共创会话（HTTP 403 FORBIDDEN）。
	ErrPreGenForbidden = errors.New("无权访问或修改他人的未确认引导共创草稿")
	// ErrPreGenConfirmedImmutable 已确认进入正式生成的会话不可取消或篡改（HTTP 409 CONFLICT）。
	ErrPreGenConfirmedImmutable = errors.New("该引导共创会话已确认并创建生成任务，不可取消")
)

// CreatePreGenSessionRequest 对应 POST /api/pregen-sessions 入参。
type CreatePreGenSessionRequest struct {
	RepoID           uint             `json:"repo_id"`
	Subdirectory     string           `json:"subdirectory"`
	RefName          string           `json:"ref_name"`
	DocTypeSlug      string           `json:"doc_type_slug"`
	DocKey           string           `json:"doc_key,omitempty"`
	ArchElementID    *uint            `json:"arch_element_id,omitempty"`
	Mode             string           `json:"mode,omitempty"`        // generate | regenerate
	IntentKind       string           `json:"intent_kind,omitempty"` // reverse_focus | feature_design
	Model            string           `json:"model,omitempty"`
	ExcludeRefDocIDs []uint           `json:"exclude_ref_doc_ids,omitempty"`
	UserBrief        *agent.UserBrief `json:"user_brief,omitempty"`
}

// UpdatePreGenDraftRequest 对应 PATCH /api/pregen-sessions/:id 防抖暂存入参（免写审计）。
type UpdatePreGenDraftRequest struct {
	Mode             *string                `json:"mode,omitempty"`
	IntentKind       *string                `json:"intent_kind,omitempty"`
	Model            *string                `json:"model,omitempty"`
	ExcludeRefDocIDs []uint                 `json:"exclude_ref_doc_ids,omitempty"`
	HasExcludeRefIDs bool                   `json:"-"`
	UserBrief        *agent.UserBrief       `json:"user_brief,omitempty"`
	DraftAnswers     []agent.PreGenAnswer   `json:"draft_answers,omitempty"`
	HasDraftAnswers  bool                   `json:"-"`
	FrozenBlueprint  *agent.FrozenBlueprint `json:"frozen_blueprint,omitempty"`
}

// AnalyzePreGenRequest 对应 POST /api/pregen-sessions/:id/analyze 入参。
type AnalyzePreGenRequest struct {
	UserBrief        *agent.UserBrief     `json:"user_brief,omitempty"`
	IntentKind       string               `json:"intent_kind,omitempty"`
	Mode             string               `json:"mode,omitempty"`
	Model            string               `json:"model,omitempty"`
	ExcludeRefDocIDs []uint               `json:"exclude_ref_doc_ids,omitempty"`
	PriorAnswers     []agent.PreGenAnswer `json:"prior_answers,omitempty"`
	FollowUpHint     string               `json:"follow_up_hint,omitempty"`
}

// SynthesizePreGenRequest 对应 POST /api/pregen-sessions/:id/synthesize 入参。
type SynthesizePreGenRequest struct {
	Answers []agent.PreGenAnswer `json:"answers"`
}

// ConfirmPreGenRequest 对应 POST /api/pregen-sessions/:id/confirm 入参。
type ConfirmPreGenRequest struct {
	FrozenBlueprint *agent.FrozenBlueprint `json:"frozen_blueprint,omitempty"`
	Mode            string                 `json:"mode,omitempty"`
	Model           string                 `json:"model,omitempty"`
}

// PreGenSessionVO 是对外暴露的前置对齐会话视图（含实时漂移标记、模板显示名与既有锁定槽位提示）。
type PreGenSessionVO struct {
	ID                 uint                              `json:"id"`
	RepoID             uint                              `json:"repo_id"`
	Subdirectory       string                            `json:"subdirectory"`
	RefName            string                            `json:"ref_name"`
	DocTypeSlug        string                            `json:"doc_type_slug"`
	DocTypeDisplayName string                            `json:"doc_type_display_name"`
	DocKey             string                            `json:"doc_key,omitempty"`
	ArchElementID      *uint                             `json:"arch_element_id,omitempty"`
	Mode               string                            `json:"mode"`
	IntentKind         string                            `json:"intent_kind"`
	Status             string                            `json:"status"`
	RoundCount         int                               `json:"round_count"`
	MaxRounds          int                               `json:"max_rounds"`
	CommitSHA          string                            `json:"commit_sha,omitempty"`
	RefDocsDigest      string                            `json:"ref_docs_digest,omitempty"`
	ExcludeRefDocIDs   []uint                            `json:"exclude_ref_doc_ids"`
	RefDocSnapshots    []models.TaskReferenceDocSnapshot `json:"ref_doc_snapshots,omitempty"`
	ModelOverride      string                            `json:"model_override,omitempty"`
	InstanceGen        int64                             `json:"instance_gen,omitempty"`
	AgentSessionID     string                            `json:"agent_session_id,omitempty"`
	UserBrief          agent.UserBrief                   `json:"user_brief"`
	Findings           agent.PreGenFindings              `json:"findings"`
	Rounds             []agent.PreGenRound               `json:"rounds"`
	FrozenBlueprint    *agent.FrozenBlueprint            `json:"frozen_blueprint,omitempty"`
	GeneratedTaskID    *uint                             `json:"generated_task_id,omitempty"`
	LastError          string                            `json:"last_error,omitempty"`
	ContextDrift       bool                              `json:"context_drift"`
	LockedSlotIDs      []string                          `json:"locked_slot_ids,omitempty"`
	CreatedBy          uint                              `json:"created_by"`
	LastActivityAt     time.Time                         `json:"last_activity_at"`
	ExpiresAt          time.Time                         `json:"expires_at"`
	CreatedAt          time.Time                         `json:"created_at"`
	UpdatedAt          time.Time                         `json:"updated_at"`
}

// PreGenConfirmVO 对应 POST /api/pregen-sessions/:id/confirm (202) 响应。
type PreGenConfirmVO struct {
	Session *PreGenSessionVO `json:"session"`
	Task    GenTaskDetailVO  `json:"task"`
}

// PreGenSSEEmitter 推送脱敏 SSE 事件帧（stage / tool_call / result / done / error）。
type PreGenSSEEmitter func(event string, payload any) error

// PreGenService 编排 ADR-16 前置交互对齐会话全生命周期、乐观锁防重入、零挂起占槽与即时中断回退。
type PreGenService struct {
	preGenRepo  PreGenSessionRepo
	masterRepo  SharedMasterRepo
	docTypeRepo DocTypeRepo
	docRepo     DocumentRepo
	snapRepo    SnapshotRepo
	taskRepo    TaskRepo
	govRepo     GovernanceRepo
	rbacSvc     *RBACService
	genSvc      *GenerationOrchestrator
	refDocSvc   *RefDocService
	leaseMgr    *ActiveLeaseManager

	turnsMu     sync.Mutex
	activeTurns map[uint]context.CancelFunc
}

func NewPreGenService(
	preGenRepo PreGenSessionRepo,
	masterRepo SharedMasterRepo,
	docTypeRepo DocTypeRepo,
	docRepo DocumentRepo,
	snapRepo SnapshotRepo,
	taskRepo TaskRepo,
	govRepo GovernanceRepo,
	rbacSvc *RBACService,
	genSvc *GenerationOrchestrator,
	refDocSvc *RefDocService,
	leaseMgr *ActiveLeaseManager,
) *PreGenService {
	if leaseMgr == nil {
		leaseMgr = NewActiveLeaseManager()
	}
	return &PreGenService{
		preGenRepo:  preGenRepo,
		masterRepo:  masterRepo,
		docTypeRepo: docTypeRepo,
		docRepo:     docRepo,
		snapRepo:    snapRepo,
		taskRepo:    taskRepo,
		govRepo:     govRepo,
		rbacSvc:     rbacSvc,
		genSvc:      genSvc,
		refDocSvc:   refDocSvc,
		leaseMgr:    leaseMgr,
		activeTurns: make(map[uint]context.CancelFunc),
	}
}

// CancelAll 立即取消全部活跃推理轮次并触发优雅回退（接入 main.go SIGTERM 停机钩子，ADR-16 D-3.2）。
func (s *PreGenService) CancelAll() {
	s.turnsMu.Lock()
	cancels := make([]context.CancelFunc, 0, len(s.activeTurns))
	for _, fn := range s.activeTurns {
		if fn != nil {
			cancels = append(cancels, fn)
		}
	}
	s.turnsMu.Unlock()
	for _, fn := range cancels {
		fn()
	}
}

func (s *PreGenService) registerTurn(id uint, cancel context.CancelFunc) {
	s.turnsMu.Lock()
	defer s.turnsMu.Unlock()
	s.activeTurns[id] = cancel
}

func (s *PreGenService) unregisterTurn(id uint) {
	s.turnsMu.Lock()
	defer s.turnsMu.Unlock()
	delete(s.activeTurns, id)
}

func (s *PreGenService) cancelActiveTurn(id uint) bool {
	s.turnsMu.Lock()
	fn, ok := s.activeTurns[id]
	s.turnsMu.Unlock()
	if ok && fn != nil {
		fn()
		return true
	}
	return false
}

func (s *PreGenService) isOwnerOrAdmin(user *commonModels.User, createdBy uint) bool {
	if user == nil {
		return false
	}
	if user.ID == createdBy {
		return true
	}
	return user.HasRole(config.AdminRole)
}

// GetActiveDraft 查询当前用户在目标作用域下最近 1 条未完成草稿（GET /api/pregen-sessions/active）。
func (s *PreGenService) GetActiveDraft(
	ctx context.Context,
	user *commonModels.User,
	repoID uint,
	subdir, refName, docTypeSlug string,
) (*PreGenSessionVO, error) {
	if user == nil || repoID == 0 {
		return nil, fmt.Errorf("%w: repo_id 必填", ErrInvalidPreGenParam)
	}
	normSubdir, err := sandbox.NormalizeSubdir(subdir)
	if err != nil {
		return nil, err
	}
	sess, err := s.preGenRepo.FindLatestActiveByScope(ctx, user.ID, repoID, normSubdir, strings.TrimSpace(refName), strings.TrimSpace(docTypeSlug))
	if err != nil {
		if errors.Is(err, models.ErrNotFound) {
			return nil, nil
		}
		return nil, err
	}
	return s.buildSessionVO(ctx, sess), nil
}

// CreateSession 创建前置对齐会话草稿，归档同用户同四元组旧 draft，并保持单用户活跃草稿 <= 20 条（POST /api/pregen-sessions）。
func (s *PreGenService) CreateSession(
	ctx context.Context,
	user *commonModels.User,
	req CreatePreGenSessionRequest,
) (*PreGenSessionVO, error) {
	if user == nil || req.RepoID == 0 {
		return nil, fmt.Errorf("%w: repo_id 必填", ErrInvalidPreGenParam)
	}
	normSubdir, err := sandbox.NormalizeSubdir(req.Subdirectory)
	if err != nil {
		return nil, err
	}
	slug := strings.TrimSpace(req.DocTypeSlug)
	if err := doctype.ValidateSlug(slug); err != nil {
		return nil, fmt.Errorf("%w: %s", ErrDocTypeInactive, slug)
	}
	dt, rev, dtErr := s.docTypeRepo.GetBySlug(ctx, slug)
	if dtErr != nil || dt == nil || !dt.IsActive || rev == nil {
		return nil, fmt.Errorf("%w: %s", ErrDocTypeInactive, slug)
	}

	repo, err := s.masterRepo.GetRepository(ctx, req.RepoID)
	if err != nil {
		return nil, err
	}

	refName, err := s.genSvc.resolveAndValidateTaskBranch(ctx, repo, req.RefName)
	if err != nil {
		return nil, err
	}

	mode := strings.TrimSpace(req.Mode)
	if mode == "" {
		mode = models.TaskKindGenerate
	}
	if mode != models.TaskKindGenerate && mode != models.TaskKindRegenerate {
		return nil, fmt.Errorf("%w: mode 仅支持 generate 或 regenerate", ErrInvalidPreGenParam)
	}

	intentKind := models.NormalizeIntentKind(req.IntentKind)
	if !models.IsValidIntentKind(intentKind) {
		return nil, fmt.Errorf("%w: intent_kind 仅支持 reverse_focus 或 feature_design", ErrInvalidPreGenParam)
	}

	modelOverride := strings.TrimSpace(req.Model)
	if modelOverride != "" && strings.Contains(modelOverride, "/") {
		if err := ValidateOpenCodeModelID(modelOverride); err != nil {
			return nil, fmt.Errorf("%w: %v", ErrInvalidPreGenParam, err)
		}
	}

	briefJSON, bErr := validateAndMarshalUserBrief(req.UserBrief, false)
	if bErr != nil {
		return nil, bErr
	}

	excludeJSON, _ := json.Marshal(dedupUintSlice(req.ExcludeRefDocIDs))
	now := time.Now()
	sess := &models.PreGenSession{
		RepoID:               repo.ID,
		Subdirectory:         normSubdir,
		RefName:              refName,
		DocTypeSlug:          slug,
		DocKey:               strings.TrimSpace(req.DocKey),
		ArchElementID:        req.ArchElementID,
		Mode:                 mode,
		IntentKind:           intentKind,
		Status:               models.PreGenStatusDraft,
		RoundCount:           0,
		MaxRounds:            agent.DefaultPreGenMaxRounds,
		ExcludeRefDocIDsJSON: datatypes.JSON(excludeJSON),
		ModelOverride:        modelOverride,
		UserBriefJSON:        briefJSON,
		CreatedBy:            user.ID,
		LastActivityAt:       now,
		ExpiresAt:            now.Add(7 * 24 * time.Hour),
	}
	if err := s.preGenRepo.Create(ctx, sess); err != nil {
		return nil, fmt.Errorf("创建引导共创会话失败: %w", err)
	}
	_ = s.preGenRepo.ArchiveStaleDraftsInScope(ctx, user.ID, repo.ID, normSubdir, refName, slug, sess.ID)
	_ = s.preGenRepo.TrimExcessActiveDrafts(ctx, user.ID, 20)

	return s.buildSessionVO(ctx, sess), nil
}

// GetSession 查询会话完整详情：未确认态仅创建者或管理员可读；confirmed 态对具备作用域读权限的审阅人只读开放（GET /api/pregen-sessions/:id）。
func (s *PreGenService) GetSession(ctx context.Context, user *commonModels.User, id uint) (*PreGenSessionVO, error) {
	sess, err := s.preGenRepo.GetByID(ctx, id)
	if err != nil {
		return nil, err
	}
	if sess.Status != models.PreGenStatusConfirmed && !s.isOwnerOrAdmin(user, sess.CreatedBy) {
		return nil, ErrPreGenForbidden
	}
	return s.buildSessionVO(ctx, sess), nil
}

// UpdateDraft 防抖暂存草稿字段（PATCH /api/pregen-sessions/:id）：强制过 Gate 4，免写 commonAudit。
func (s *PreGenService) UpdateDraft(
	ctx context.Context,
	user *commonModels.User,
	id uint,
	req UpdatePreGenDraftRequest,
) (*PreGenSessionVO, error) {
	sess, err := s.preGenRepo.GetByID(ctx, id)
	if err != nil {
		return nil, err
	}
	if !s.isOwnerOrAdmin(user, sess.CreatedBy) {
		return nil, ErrPreGenForbidden
	}
	if !isInStatuses(sess.Status, models.PreGenActiveDraftStatuses) {
		return nil, ErrPreGenBusyConflict
	}

	updates := map[string]any{}
	if req.Mode != nil {
		m := strings.TrimSpace(*req.Mode)
		if m != models.TaskKindGenerate && m != models.TaskKindRegenerate {
			return nil, fmt.Errorf("%w: mode 非法", ErrInvalidPreGenParam)
		}
		updates["mode"] = m
	}
	if req.IntentKind != nil {
		ik := models.NormalizeIntentKind(*req.IntentKind)
		if !models.IsValidIntentKind(ik) {
			return nil, fmt.Errorf("%w: intent_kind 非法", ErrInvalidPreGenParam)
		}
		updates["intent_kind"] = ik
	}
	if req.Model != nil {
		mo := strings.TrimSpace(*req.Model)
		if mo != "" && strings.Contains(mo, "/") {
			if err := ValidateOpenCodeModelID(mo); err != nil {
				return nil, fmt.Errorf("%w: %v", ErrInvalidPreGenParam, err)
			}
		}
		updates["model_override"] = mo
	}
	if req.HasExcludeRefIDs {
		b, _ := json.Marshal(dedupUintSlice(req.ExcludeRefDocIDs))
		updates["exclude_ref_doc_ids_json"] = datatypes.JSON(b)
	}
	if req.UserBrief != nil {
		bJSON, bErr := validateAndMarshalUserBrief(req.UserBrief, false)
		if bErr != nil {
			return nil, bErr
		}
		updates["user_brief_json"] = bJSON
	}
	if req.HasDraftAnswers || len(req.DraftAnswers) > 0 {
		if err := agent.ValidatePreGenAnswers(req.DraftAnswers); err != nil {
			return nil, fmt.Errorf("%w: %v", ErrInvalidPreGenParam, err)
		}
		if findings := scanAnswersGate4(req.DraftAnswers); len(findings) > 0 {
			return nil, &PreGenSecretBlockedError{Findings: findings}
		}
		rounds := unmarshalPreGenRounds(sess.RoundsJSON)
		if len(rounds) > 0 {
			rounds = mergeAnswersIntoRounds(rounds, req.DraftAnswers, req.HasDraftAnswers && len(req.DraftAnswers) == 0)
			b, _ := json.Marshal(rounds)
			updates["rounds_json"] = datatypes.JSON(b)
		}
	}
	if req.FrozenBlueprint != nil {
		if err := agent.ValidateFrozenBlueprint(req.FrozenBlueprint); err != nil {
			return nil, fmt.Errorf("%w: %v", ErrInvalidPreGenParam, err)
		}
		effIntent := sess.IntentKind
		if req.IntentKind != nil {
			effIntent = models.NormalizeIntentKind(*req.IntentKind)
		}
		if effIntent != models.IntentKindFeatureDesign {
			req.FrozenBlueprint.ProposedItems = nil
		}
		if findings := verifier.ScanChannelText(nil, "pregen_blueprint", req.FrozenBlueprint.CombinedText()); len(findings) > 0 {
			return nil, &PreGenSecretBlockedError{Findings: findings}
		}
		b, _ := json.Marshal(req.FrozenBlueprint)
		updates["frozen_blueprint_json"] = datatypes.JSON(b)
	}

	if len(updates) > 0 {
		ok, uErr := s.preGenRepo.UpdateDraftFields(ctx, sess.ID, models.PreGenActiveDraftStatuses, updates)
		if uErr != nil {
			return nil, uErr
		}
		if !ok {
			return nil, ErrPreGenBusyConflict
		}
	}
	updated, err := s.preGenRepo.GetByID(ctx, sess.ID)
	if err != nil {
		return nil, err
	}
	return s.buildSessionVO(ctx, updated), nil
}

// PreparedPreGenTurn 保存校验通过且已获乐观锁的推理上下文，供 Handler 在写 SSE 头前完成同步校验。
type PreparedPreGenTurn struct {
	Session        *models.PreGenSession
	Repo           *commonModels.Repository
	Asset          *doctype.AssetBundle
	DocTypeRevID   uint
	PrevRoundCount int
	Brief          *agent.UserBrief
	FollowUpHint   string
	Rounds         []agent.PreGenRound
	Findings       agent.PreGenFindings
	OperatorID     uint
}

// PrepareAnalyze 执行前置校验、Gate 4 扫描与数据库条件乐观锁跃迁（-> analyzing），确保 HTTP 400/403/409/422/503 在写 SSE 头前同步返回。
func (s *PreGenService) PrepareAnalyze(
	ctx context.Context,
	user *commonModels.User,
	id uint,
	req AnalyzePreGenRequest,
) (*PreparedPreGenTurn, error) {
	sess, err := s.preGenRepo.GetByID(ctx, id)
	if err != nil {
		return nil, err
	}
	if !s.isOwnerOrAdmin(user, sess.CreatedBy) {
		return nil, ErrPreGenForbidden
	}
	if sess.RoundCount >= sess.MaxRounds {
		return nil, ErrPreGenMaxRoundsExceeded
	}
	if _, engErr := s.genSvc.CheckEngineAvailable(ctx, models.EngineOpenCode); engErr != nil {
		return nil, engErr
	}

	// 合并并校验 UserBrief（Step 1 首次分析要求 goal >= 10 字）
	brief := unmarshalUserBrief(sess.UserBriefJSON)
	if req.UserBrief != nil {
		brief = req.UserBrief
	}
	briefJSON, bErr := validateAndMarshalUserBrief(brief, true)
	if bErr != nil {
		return nil, bErr
	}
	normBrief := agent.NormalizeUserBrief(brief)

	followUpHint := strings.TrimSpace(req.FollowUpHint)
	if followUpHint != "" {
		if findings := verifier.ScanChannelText(nil, "pregen_followup", followUpHint); len(findings) > 0 {
			return nil, &PreGenSecretBlockedError{Findings: findings}
		}
	}

	rounds := unmarshalPreGenRounds(sess.RoundsJSON)
	if len(req.PriorAnswers) > 0 {
		if err := agent.ValidatePreGenAnswers(req.PriorAnswers); err != nil {
			return nil, fmt.Errorf("%w: %v", ErrInvalidPreGenParam, err)
		}
		if findings := scanAnswersGate4(req.PriorAnswers); len(findings) > 0 {
			return nil, &PreGenSecretBlockedError{Findings: findings}
		}
		if len(rounds) > 0 {
			rounds = mergeAnswersIntoRounds(rounds, req.PriorAnswers, false)
		}
	}

	intentKind := sess.IntentKind
	if strings.TrimSpace(req.IntentKind) != "" {
		ik := models.NormalizeIntentKind(req.IntentKind)
		if !models.IsValidIntentKind(ik) {
			return nil, fmt.Errorf("%w: intent_kind 非法", ErrInvalidPreGenParam)
		}
		intentKind = ik
	}
	mode := sess.Mode
	if strings.TrimSpace(req.Mode) != "" {
		m := strings.TrimSpace(req.Mode)
		if m != models.TaskKindGenerate && m != models.TaskKindRegenerate {
			return nil, fmt.Errorf("%w: mode 非法", ErrInvalidPreGenParam)
		}
		mode = m
	}
	modelOverride := sess.ModelOverride
	if strings.TrimSpace(req.Model) != "" {
		mo := strings.TrimSpace(req.Model)
		if strings.Contains(mo, "/") {
			if err := ValidateOpenCodeModelID(mo); err != nil {
				return nil, fmt.Errorf("%w: %v", ErrInvalidPreGenParam, err)
			}
		}
		modelOverride = mo
	}

	repo, err := s.masterRepo.GetRepository(ctx, sess.RepoID)
	if err != nil {
		return nil, err
	}
	dtModel, dtRev, dtErr := s.docTypeRepo.GetBySlug(ctx, sess.DocTypeSlug)
	if dtErr != nil || dtModel == nil || !dtModel.IsActive || dtRev == nil {
		return nil, fmt.Errorf("%w: %s", ErrDocTypeInactive, sess.DocTypeSlug)
	}
	asset, loadErr := s.genSvc.loadDocTypeAssetFromRevision(dtRev, sess.DocTypeSlug)
	if loadErr != nil {
		return nil, loadErr
	}

	runAttemptID := uuid.NewString()
	updates := map[string]any{
		"user_brief_json": briefJSON,
		"intent_kind":     intentKind,
		"mode":            mode,
		"model_override":  modelOverride,
		"run_attempt_id":  runAttemptID,
		"last_error":      "",
	}
	if len(rounds) > 0 {
		rb, _ := json.Marshal(rounds)
		updates["rounds_json"] = datatypes.JSON(rb)
	}
	if req.ExcludeRefDocIDs != nil {
		eb, _ := json.Marshal(dedupUintSlice(req.ExcludeRefDocIDs))
		updates["exclude_ref_doc_ids_json"] = datatypes.JSON(eb)
	}

	// 允许从 blueprint_ready 返回 Step 2 直接发起增量追问（ADR-16 状态机 blueprint_ready -> awaiting_answers -> analyzing）
	allowedFrom := []string{
		models.PreGenStatusDraft,
		models.PreGenStatusAwaitingAnswers,
		models.PreGenStatusBlueprintReady,
		models.PreGenStatusFailed,
	}
	ok, tErr := s.preGenRepo.TransitionPreGenStatus(ctx, sess.ID, allowedFrom, models.PreGenStatusAnalyzing, updates)
	if tErr != nil {
		return nil, tErr
	}
	if !ok {
		return nil, ErrPreGenBusyConflict
	}

	fresh, err := s.preGenRepo.GetByID(ctx, sess.ID)
	if err != nil {
		return nil, err
	}
	return &PreparedPreGenTurn{
		Session:        fresh,
		Repo:           repo,
		Asset:          asset,
		DocTypeRevID:   dtRev.ID,
		PrevRoundCount: sess.RoundCount,
		Brief:          normBrief,
		FollowUpHint:   followUpHint,
		Rounds:         rounds,
		Findings:       unmarshalPreGenFindings(fresh.FindingsJSON),
		OperatorID:     user.ID,
	}, nil
}

// ExecuteAnalyzeStream 在 SSE 连接内执行只读探索与澄清问题生成；仅推理期间瞬时持有并发槽与租约，断连/失败无损回退。
func (s *PreGenService) ExecuteAnalyzeStream(ctx context.Context, prep *PreparedPreGenTurn, emit PreGenSSEEmitter) {
	dbCtx := context.Background()
	sess := prep.Session
	targetRound := prep.PrevRoundCount + 1

	turnTimeout := time.Duration(config.AppConfig.OpenCode.EffectivePreGenTurnTimeoutSeconds()) * time.Second
	turnCtx, turnCancel := context.WithTimeout(ctx, turnTimeout)
	defer turnCancel()
	s.registerTurn(sess.ID, turnCancel)
	defer s.unregisterTurn(sess.ID)

	committed := false
	var activeAgentSessionID string
	defer func() {
		if committed {
			return
		}
		if activeAgentSessionID != "" && s.genSvc != nil && s.genSvc.agentRunner != nil {
			_ = s.genSvc.agentRunner.Interrupt(context.Background(), activeAgentSessionID)
		}
		rollbackStatus := models.PreGenStatusFailed
		rollbackMsg := "预分析执行失败，请重试"
		if prep.PrevRoundCount >= 1 {
			// ADR-16 D-3.1：Round 2 追问失败/中断绝不覆盖 Round 1 成果，无损回退 awaiting_answers
			rollbackStatus = models.PreGenStatusAwaitingAnswers
			rollbackMsg = "追问轮次已中断或失败，已保留上一轮问答结果"
		} else if ctx.Err() != nil {
			rollbackStatus = models.PreGenStatusDraft
			rollbackMsg = ""
		}
		_, _ = s.preGenRepo.TransitionPreGenStatus(dbCtx, sess.ID, []string{models.PreGenStatusAnalyzing}, rollbackStatus, map[string]any{
			"last_error": rollbackMsg,
		})
	}()

	emitErr := func(code, msg string) {
		_ = emit("error", map[string]any{"code": code, "message": msg})
	}

	_ = emit("stage", map[string]any{"stage": "preparing_workspace", "round": targetRound})

	// 瞬时持有仓库租约与 OpenCode 并发槽，轮次结束瞬间释放（零挂起占用铁律）
	releaseRepoLease := s.leaseMgr.AcquireRepo(prep.Repo.ID)
	defer releaseRepoLease()

	releaseSlot, semErr := s.genSvc.acquireOpenCodeSlot(turnCtx)
	if semErr != nil {
		emitErr("CLIENT_DISCONNECTED", "预分析已取消或中断")
		return
	}
	defer releaseSlot()

	_, viewDir, commitSHA, rm, cleanupView, prepErr := s.genSvc.prepareAgentWorkspace(turnCtx, dbCtx, prep.Repo, sess.Subdirectory, sess.RefName)
	if cleanupView != nil {
		defer cleanupView()
	}
	if prepErr != nil {
		if ctx.Err() != nil {
			emitErr("CLIENT_DISCONNECTED", "工作区准备已中断")
			return
		}
		emitErr("AGENT_RUN_FAILED", "准备工作区失败: "+prepErr.Error())
		return
	}

	// 解析当前作用域生效参考文档与摘要
	var refSnaps []models.TaskReferenceDocSnapshot
	if s.refDocSvc != nil {
		var excludeIDs []uint
		_ = json.Unmarshal(sess.ExcludeRefDocIDsJSON, &excludeIDs)
		repoIDCopy := prep.Repo.ID
		if eff, rErr := s.refDocSvc.ResolveEffectiveRefDocs(dbCtx, ResolveEffectiveRefDocsRequest{
			ArchElementID: sess.ArchElementID,
			RepoID:        &repoIDCopy,
			Subdirectory:  sess.Subdirectory,
			DocTypeSlug:   sess.DocTypeSlug,
			ExcludeDocIDs: excludeIDs,
		}, nil); rErr == nil && eff != nil {
			refSnaps = eff.Snapshots
		}
	}
	refDocsDigest := ComputeRefDocsDigest(refSnaps)
	refDir, refDocsCtx := s.genSvc.prepareAgentRefDocs(refSnaps)
	repoMapSummary := s.genSvc.buildRepoMapSummaryText(rm)

	modelRef, mErr := s.genSvc.buildAgentModelRef(dbCtx, sess.ModelOverride, prep.Asset.Meta.PreferredModel)
	if mErr != nil {
		emitErr("AGENT_RUN_FAILED", "模型配置解析失败: "+mErr.Error())
		return
	}

	// 检查是否可复用同一预分析会话（Round 2 追问）
	hc := s.genSvc.agentRunner.HealthCheck(turnCtx)
	reuseSessionID := ""
	reuseGen := int64(0)
	includeEnvTour := true
	if strings.TrimSpace(sess.AgentSessionID) != "" && sess.InstanceGen > 0 &&
		(hc.InstanceGen == 0 || sess.InstanceGen == hc.InstanceGen) &&
		strings.TrimSpace(sess.CommitSHA) == strings.TrimSpace(commitSHA) &&
		strings.TrimSpace(sess.RefDocsDigest) == refDocsDigest &&
		strings.TrimSpace(sess.WorkDirSnapshot) != "" &&
		filepath.Clean(sess.WorkDirSnapshot) == filepath.Clean(viewDir) {
		if probeErr := s.genSvc.agentRunner.ProbeSession(turnCtx, sess.AgentSessionID, viewDir); probeErr == nil {
			reuseSessionID = strings.TrimSpace(sess.AgentSessionID)
			reuseGen = sess.InstanceGen
			includeEnvTour = false
		}
	}

	slotTitles := make([]string, 0, len(prep.Asset.Meta.Slots))
	for _, sl := range prep.Asset.Meta.Slots {
		slotTitles = append(slotTitles, fmt.Sprintf("%s (%s)", sl.Title, sl.SlotID))
	}
	promptText, pErr := agent.BuildPreGenAnalyzePrompt(
		sess.DocTypeSlug, prep.Asset.Meta.DisplayName, sess.IntentKind,
		slotTitles, repoMapSummary, refDocsCtx, prep.Brief, prep.Rounds, prep.FollowUpHint, includeEnvTour,
	)
	if pErr != nil {
		emitErr("AGENT_RUN_FAILED", "构造预分析提示词失败: "+pErr.Error())
		return
	}

	_ = emit("stage", map[string]any{"stage": "exploring_code", "round": targetRound})

	started := time.Now()
	onEvent := func(ev agent.AgentEvent) {
		if ev.SessionID != "" {
			activeAgentSessionID = ev.SessionID
		}
		// ADR-16 §3.2 / D-6.3：仅转发脱敏 tool_call，绝不向前端透传未闭合 JSON delta
		if ev.Type == "tool" && strings.TrimSpace(ev.ToolName) != "" {
			summary := strings.TrimSpace(ev.Summary)
			if len(verifier.ScanChannelText(nil, "pregen_tool", summary)) > 0 {
				summary = "读取项目受控上下文"
			}
			_ = emit("tool_call", map[string]any{
				"round":     targetRound,
				"tool_name": ev.ToolName,
				"summary":   summary,
			})
		}
	}

	turnRes, runErr := s.genSvc.agentRunner.SendChatTurn(turnCtx, agent.ChatTurnRequest{
		SessionID:    reuseSessionID,
		InstanceGen:  reuseGen,
		RunAttemptID: sess.RunAttemptID,
		WorkDir:      viewDir,
		RefDir:       refDir,
		Model:        modelRef,
		Prompt:       promptText,
		TaskTimeout:  turnTimeout,
		IdleTimeout:  turnTimeout,
	}, onEvent)
	if runErr != nil {
		s.recordPreGenUsage(dbCtx, sess, prep.DocTypeRevID, "pregen_analyze", modelRef.Label, agent.UsageSummary{}, time.Since(started).Milliseconds(), "failed", "AGENT_RUN_FAILED", prep.OperatorID)
		if errors.Is(runErr, agent.ErrSecretBlocked) {
			emitErr("PREGEN_SECRET_BLOCKED", "预分析流式输出命中 Gate 4 凭据阻断")
			return
		}
		if ctx.Err() != nil {
			emitErr("CLIENT_DISCONNECTED", "预分析已中断")
			return
		}
		emitErr("AGENT_RUN_FAILED", "预分析推理失败: "+runErr.Error())
		return
	}
	activeAgentSessionID = turnRes.SessionID
	totalUsage := turnRes.Usage

	// 抗围栏严格解析 + 失败时同会话单次自愈格式修复重试（ADR-16 D-3.1）
	parsed, parseErr := agent.ParsePreGenAnalyzeOutput(turnRes.AnswerText)
	if parseErr != nil {
		repairPrompt := agent.BuildPreGenJSONRepairPrompt("预分析与澄清问答", parseErr)
		repairRes, repairErr := s.genSvc.agentRunner.SendChatTurn(turnCtx, agent.ChatTurnRequest{
			SessionID:    turnRes.SessionID,
			InstanceGen:  turnRes.InstanceGen,
			RunAttemptID: sess.RunAttemptID + "-repair",
			WorkDir:      viewDir,
			RefDir:       refDir,
			Model:        modelRef,
			Prompt:       repairPrompt,
			TaskTimeout:  turnTimeout,
			IdleTimeout:  turnTimeout,
		}, onEvent)
		if repairErr == nil && repairRes != nil {
			turnRes = repairRes
			totalUsage.PromptTokens += repairRes.Usage.PromptTokens
			totalUsage.CachedPromptTokens += repairRes.Usage.CachedPromptTokens
			totalUsage.CompletionTokens += repairRes.Usage.CompletionTokens
			parsed, parseErr = agent.ParsePreGenAnalyzeOutput(repairRes.AnswerText)
		}
	}
	if parseErr != nil {
		s.recordPreGenUsage(dbCtx, sess, prep.DocTypeRevID, "pregen_analyze", modelRef.Label, totalUsage, time.Since(started).Milliseconds(), "failed", "JSON_PARSE_FAILED", prep.OperatorID)
		emitErr("AGENT_RUN_FAILED", "模型预分析输出格式异常，已保留草稿，请重试或跳过问答直接生成: "+parseErr.Error())
		return
	}

	// 落库与推送前端前执行全文不可关闭 Gate 4 凭据硬扫描（ADR-16 D-5.3）
	parsedJSONBytes, _ := json.Marshal(parsed)
	if secFindings := verifier.ScanChannelText(nil, "pregen_analyze_output", string(parsedJSONBytes)); len(secFindings) > 0 {
		s.recordPreGenUsage(dbCtx, sess, prep.DocTypeRevID, "pregen_analyze", modelRef.Label, totalUsage, time.Since(started).Milliseconds(), "failed", "PREGEN_SECRET_BLOCKED", prep.OperatorID)
		emitErr("PREGEN_SECRET_BLOCKED", "预分析结果命中 Gate 4 凭据防泄漏门禁，已拦截落库")
		return
	}

	// 合并发现并追加本轮问答（绝不覆盖 Round 1）
	mergedFindings := mergePreGenFindings(prep.Findings, parsed)
	newRound := agent.PreGenRound{
		Round:     targetRound,
		Questions: parsed.Questions,
	}
	nextRounds := append(append([]agent.PreGenRound(nil), prep.Rounds...), newRound)

	findingsJSON, _ := json.Marshal(mergedFindings)
	roundsJSON, _ := json.Marshal(nextRounds)
	refSnapsJSON, _ := json.Marshal(refSnaps)

	ok, transErr := s.preGenRepo.TransitionPreGenStatus(dbCtx, sess.ID, []string{models.PreGenStatusAnalyzing}, models.PreGenStatusAwaitingAnswers, map[string]any{
		"round_count":            targetRound,
		"commit_sha":             commitSHA,
		"work_dir_snapshot":      filepath.Clean(viewDir),
		"ref_docs_digest":        refDocsDigest,
		"ref_doc_snapshots_json": datatypes.JSON(refSnapsJSON),
		"instance_gen":           turnRes.InstanceGen,
		"agent_session_id":       turnRes.SessionID,
		"last_prompt_msg_id":     turnRes.PromptMsgID,
		"findings_json":          datatypes.JSON(findingsJSON),
		"rounds_json":            datatypes.JSON(roundsJSON),
		"last_error":             "",
	})
	if transErr != nil || !ok {
		emitErr("PREGEN_BUSY_CONFLICT", "保存预分析结果失败，会话状态已变化")
		return
	}
	committed = true

	latencyMs := time.Since(started).Milliseconds()
	s.recordPreGenUsage(dbCtx, sess, prep.DocTypeRevID, "pregen_analyze", modelRef.Label, totalUsage, latencyMs, "success", "", prep.OperatorID)

	updated, _ := s.preGenRepo.GetByID(dbCtx, sess.ID)
	vo := s.buildSessionVO(dbCtx, updated)
	_ = emit("result", vo)
	_ = emit("done", map[string]any{
		"session_id":        sess.ID,
		"status":            models.PreGenStatusAwaitingAnswers,
		"prompt_tokens":     totalUsage.PromptTokens,
		"completion_tokens": totalUsage.CompletionTokens,
		"latency_ms":        latencyMs,
	})
}

// PrepareSynthesize 执行问答作答校验、Gate 4 扫描与数据库条件乐观锁跃迁（-> synthesizing）。
func (s *PreGenService) PrepareSynthesize(
	ctx context.Context,
	user *commonModels.User,
	id uint,
	req SynthesizePreGenRequest,
) (*PreparedPreGenTurn, error) {
	sess, err := s.preGenRepo.GetByID(ctx, id)
	if err != nil {
		return nil, err
	}
	if !s.isOwnerOrAdmin(user, sess.CreatedBy) {
		return nil, ErrPreGenForbidden
	}
	if _, engErr := s.genSvc.CheckEngineAvailable(ctx, models.EngineOpenCode); engErr != nil {
		return nil, engErr
	}
	if err := agent.ValidatePreGenAnswers(req.Answers); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrInvalidPreGenParam, err)
	}
	if findings := scanAnswersGate4(req.Answers); len(findings) > 0 {
		return nil, &PreGenSecretBlockedError{Findings: findings}
	}

	repo, err := s.masterRepo.GetRepository(ctx, sess.RepoID)
	if err != nil {
		return nil, err
	}
	dtModel, dtRev, dtErr := s.docTypeRepo.GetBySlug(ctx, sess.DocTypeSlug)
	if dtErr != nil || dtModel == nil || !dtModel.IsActive || dtRev == nil {
		return nil, fmt.Errorf("%w: %s", ErrDocTypeInactive, sess.DocTypeSlug)
	}
	asset, loadErr := s.genSvc.loadDocTypeAssetFromRevision(dtRev, sess.DocTypeSlug)
	if loadErr != nil {
		return nil, loadErr
	}

	rounds := unmarshalPreGenRounds(sess.RoundsJSON)
	if len(rounds) > 0 && len(req.Answers) > 0 {
		rounds = mergeAnswersIntoRounds(rounds, req.Answers, false)
	}
	roundsJSON, _ := json.Marshal(rounds)
	runAttemptID := uuid.NewString()

	allowedFrom := []string{models.PreGenStatusAwaitingAnswers, models.PreGenStatusBlueprintReady}
	ok, tErr := s.preGenRepo.TransitionPreGenStatus(ctx, sess.ID, allowedFrom, models.PreGenStatusSynthesizing, map[string]any{
		"rounds_json":    datatypes.JSON(roundsJSON),
		"run_attempt_id": runAttemptID,
		"last_error":     "",
	})
	if tErr != nil {
		return nil, tErr
	}
	if !ok {
		return nil, ErrPreGenBusyConflict
	}

	fresh, err := s.preGenRepo.GetByID(ctx, sess.ID)
	if err != nil {
		return nil, err
	}
	return &PreparedPreGenTurn{
		Session:        fresh,
		Repo:           repo,
		Asset:          asset,
		DocTypeRevID:   dtRev.ID,
		PrevRoundCount: fresh.RoundCount,
		Brief:          unmarshalUserBrief(fresh.UserBriefJSON),
		Rounds:         rounds,
		Findings:       unmarshalPreGenFindings(fresh.FindingsJSON),
		OperatorID:     user.ID,
	}, nil
}

// ExecuteSynthesizeStream 在 SSE 连接内汇总问答生成可编辑《写作蓝图与设计契约》；失败/断连无损回退 awaiting_answers 保留全部问答成果。
func (s *PreGenService) ExecuteSynthesizeStream(ctx context.Context, prep *PreparedPreGenTurn, emit PreGenSSEEmitter) {
	dbCtx := context.Background()
	sess := prep.Session

	turnTimeout := time.Duration(config.AppConfig.OpenCode.EffectivePreGenTurnTimeoutSeconds()) * time.Second
	turnCtx, turnCancel := context.WithTimeout(ctx, turnTimeout)
	defer turnCancel()
	s.registerTurn(sess.ID, turnCancel)
	defer s.unregisterTurn(sess.ID)

	committed := false
	var activeAgentSessionID string
	defer func() {
		if committed {
			return
		}
		if activeAgentSessionID != "" && s.genSvc != nil && s.genSvc.agentRunner != nil {
			_ = s.genSvc.agentRunner.Interrupt(context.Background(), activeAgentSessionID)
		}
		msg := "蓝图汇总已中断或失败，已保留全部问答结果，请重试"
		if ctx.Err() != nil {
			msg = ""
		}
		_, _ = s.preGenRepo.TransitionPreGenStatus(dbCtx, sess.ID, []string{models.PreGenStatusSynthesizing}, models.PreGenStatusAwaitingAnswers, map[string]any{
			"last_error": msg,
		})
	}()

	emitErr := func(code, msg string) {
		_ = emit("error", map[string]any{"code": code, "message": msg})
	}

	_ = emit("stage", map[string]any{"stage": "synthesizing_blueprint", "round": sess.RoundCount})

	releaseRepoLease := s.leaseMgr.AcquireRepo(prep.Repo.ID)
	defer releaseRepoLease()

	releaseSlot, semErr := s.genSvc.acquireOpenCodeSlot(turnCtx)
	if semErr != nil {
		emitErr("CLIENT_DISCONNECTED", "蓝图汇总已中断")
		return
	}
	defer releaseSlot()

	_, viewDir, commitSHA, _, cleanupView, prepErr := s.genSvc.prepareAgentWorkspace(turnCtx, dbCtx, prep.Repo, sess.Subdirectory, sess.RefName)
	if cleanupView != nil {
		defer cleanupView()
	}
	if prepErr != nil {
		emitErr("AGENT_RUN_FAILED", "准备工作区失败: "+prepErr.Error())
		return
	}

	var refSnaps []models.TaskReferenceDocSnapshot
	_ = json.Unmarshal(sess.RefDocSnapshotsJSON, &refSnaps)
	currentRefDigest := ComputeRefDocsDigest(refSnaps)
	if s.refDocSvc != nil {
		var excludeIDs []uint
		_ = json.Unmarshal(sess.ExcludeRefDocIDsJSON, &excludeIDs)
		repoIDCopy := prep.Repo.ID
		if eff, rErr := s.refDocSvc.ResolveEffectiveRefDocs(dbCtx, ResolveEffectiveRefDocsRequest{
			ArchElementID: sess.ArchElementID,
			RepoID:        &repoIDCopy,
			Subdirectory:  sess.Subdirectory,
			DocTypeSlug:   sess.DocTypeSlug,
			ExcludeDocIDs: excludeIDs,
		}, nil); rErr == nil && eff != nil {
			refSnaps = eff.Snapshots
			currentRefDigest = ComputeRefDocsDigest(refSnaps)
		}
	}
	refDir, _ := s.genSvc.prepareAgentRefDocs(refSnaps)

	modelRef, mErr := s.genSvc.buildAgentModelRef(dbCtx, sess.ModelOverride, prep.Asset.Meta.PreferredModel)
	if mErr != nil {
		emitErr("AGENT_RUN_FAILED", "模型配置解析失败: "+mErr.Error())
		return
	}

	// 读取既有文档锁定槽位，传递给蓝图汇总提示
	lockedSet := s.loadLockedSlotsMap(dbCtx, sess)
	slotSpecs := make([]agent.SlotPromptSpec, 0, len(prep.Asset.Meta.Slots))
	for _, sl := range prep.Asset.Meta.Slots {
		own := sl.Ownership
		existing := ""
		if lockedSet[sl.SlotID] {
			own = models.OwnershipLocked
			existing = "[locked]"
		}
		slotSpecs = append(slotSpecs, agent.SlotPromptSpec{
			SlotID:           sl.SlotID,
			Title:            sl.Title,
			Ownership:        own,
			Required:         sl.Required,
			ExistingMarkdown: existing,
		})
	}

	promptText, pErr := agent.BuildPreGenSynthesizePrompt(
		sess.DocTypeSlug, prep.Asset.Meta.DisplayName, sess.IntentKind,
		slotSpecs, prep.Brief, &prep.Findings, prep.Rounds,
	)
	if pErr != nil {
		emitErr("AGENT_RUN_FAILED", "构造蓝图汇总提示词失败: "+pErr.Error())
		return
	}

	hc := s.genSvc.agentRunner.HealthCheck(turnCtx)
	reuseSessionID := ""
	reuseGen := int64(0)
	if strings.TrimSpace(sess.AgentSessionID) != "" && sess.InstanceGen > 0 &&
		(hc.InstanceGen == 0 || sess.InstanceGen == hc.InstanceGen) &&
		strings.TrimSpace(sess.CommitSHA) != "" &&
		strings.TrimSpace(sess.CommitSHA) == strings.TrimSpace(commitSHA) &&
		strings.TrimSpace(sess.RefDocsDigest) == currentRefDigest &&
		strings.TrimSpace(sess.WorkDirSnapshot) != "" &&
		filepath.Clean(sess.WorkDirSnapshot) == filepath.Clean(viewDir) {
		if probeErr := s.genSvc.agentRunner.ProbeSession(turnCtx, sess.AgentSessionID, viewDir); probeErr == nil {
			reuseSessionID = strings.TrimSpace(sess.AgentSessionID)
			reuseGen = sess.InstanceGen
		}
	}

	started := time.Now()
	onEvent := func(ev agent.AgentEvent) {
		if ev.SessionID != "" {
			activeAgentSessionID = ev.SessionID
		}
		if ev.Type == "tool" && strings.TrimSpace(ev.ToolName) != "" {
			summary := strings.TrimSpace(ev.Summary)
			if len(verifier.ScanChannelText(nil, "pregen_tool", summary)) > 0 {
				summary = "读取项目受控上下文"
			}
			_ = emit("tool_call", map[string]any{
				"round":     sess.RoundCount,
				"tool_name": ev.ToolName,
				"summary":   summary,
			})
		}
	}

	turnRes, runErr := s.genSvc.agentRunner.SendChatTurn(turnCtx, agent.ChatTurnRequest{
		SessionID:    reuseSessionID,
		InstanceGen:  reuseGen,
		RunAttemptID: sess.RunAttemptID,
		WorkDir:      viewDir,
		RefDir:       refDir,
		Model:        modelRef,
		Prompt:       promptText,
		TaskTimeout:  turnTimeout,
		IdleTimeout:  turnTimeout,
	}, onEvent)
	if runErr != nil {
		s.recordPreGenUsage(dbCtx, sess, prep.DocTypeRevID, "pregen_synthesize", modelRef.Label, agent.UsageSummary{}, time.Since(started).Milliseconds(), "failed", "AGENT_RUN_FAILED", prep.OperatorID)
		if errors.Is(runErr, agent.ErrSecretBlocked) {
			emitErr("PREGEN_SECRET_BLOCKED", "蓝图汇总流式输出命中 Gate 4 凭据阻断")
			return
		}
		if ctx.Err() != nil {
			emitErr("CLIENT_DISCONNECTED", "蓝图汇总已中断")
			return
		}
		emitErr("AGENT_RUN_FAILED", "蓝图汇总推理失败: "+runErr.Error())
		return
	}
	activeAgentSessionID = turnRes.SessionID
	totalUsage := turnRes.Usage

	bp, parseErr := agent.ParseFrozenBlueprint(turnRes.AnswerText)
	if parseErr != nil {
		repairPrompt := agent.BuildPreGenJSONRepairPrompt("整理冻结写作蓝图", parseErr)
		repairRes, repairErr := s.genSvc.agentRunner.SendChatTurn(turnCtx, agent.ChatTurnRequest{
			SessionID:    turnRes.SessionID,
			InstanceGen:  turnRes.InstanceGen,
			RunAttemptID: sess.RunAttemptID + "-repair",
			WorkDir:      viewDir,
			RefDir:       refDir,
			Model:        modelRef,
			Prompt:       repairPrompt,
			TaskTimeout:  turnTimeout,
			IdleTimeout:  turnTimeout,
		}, onEvent)
		if repairErr == nil && repairRes != nil {
			turnRes = repairRes
			totalUsage.PromptTokens += repairRes.Usage.PromptTokens
			totalUsage.CachedPromptTokens += repairRes.Usage.CachedPromptTokens
			totalUsage.CompletionTokens += repairRes.Usage.CompletionTokens
			bp, parseErr = agent.ParseFrozenBlueprint(repairRes.AnswerText)
		}
	}
	if parseErr != nil {
		s.recordPreGenUsage(dbCtx, sess, prep.DocTypeRevID, "pregen_synthesize", modelRef.Label, totalUsage, time.Since(started).Milliseconds(), "failed", "JSON_PARSE_FAILED", prep.OperatorID)
		emitErr("AGENT_RUN_FAILED", "蓝图 JSON 格式解析失败，已保留问答结果，请重试: "+parseErr.Error())
		return
	}

	// 确保未作答问题显式出现在 assumptions[]（杜绝静默脑补）
	ensureUnansweredAssumptions(bp, prep.Rounds)
	if sess.IntentKind != models.IntentKindFeatureDesign {
		bp.ProposedItems = nil
	}

	if secFindings := verifier.ScanChannelText(nil, "pregen_synthesize_output", bp.CombinedText()); len(secFindings) > 0 {
		s.recordPreGenUsage(dbCtx, sess, prep.DocTypeRevID, "pregen_synthesize", modelRef.Label, totalUsage, time.Since(started).Milliseconds(), "failed", "PREGEN_SECRET_BLOCKED", prep.OperatorID)
		emitErr("PREGEN_SECRET_BLOCKED", "蓝图输出命中 Gate 4 凭据防泄漏门禁，已拦截落库")
		return
	}

	bpJSON, _ := json.Marshal(bp)
	updates := map[string]any{
		"frozen_blueprint_json": datatypes.JSON(bpJSON),
		"instance_gen":          turnRes.InstanceGen,
		"agent_session_id":      turnRes.SessionID,
		"last_prompt_msg_id":    turnRes.PromptMsgID,
		"work_dir_snapshot":     filepath.Clean(viewDir),
		"last_error":            "",
	}
	if strings.TrimSpace(sess.CommitSHA) == "" && strings.TrimSpace(commitSHA) != "" {
		updates["commit_sha"] = commitSHA
	}
	ok, transErr := s.preGenRepo.TransitionPreGenStatus(dbCtx, sess.ID, []string{models.PreGenStatusSynthesizing}, models.PreGenStatusBlueprintReady, updates)
	if transErr != nil || !ok {
		emitErr("PREGEN_BUSY_CONFLICT", "保存蓝图失败，会话状态已变化")
		return
	}
	committed = true

	latencyMs := time.Since(started).Milliseconds()
	s.recordPreGenUsage(dbCtx, sess, prep.DocTypeRevID, "pregen_synthesize", modelRef.Label, totalUsage, latencyMs, "success", "", prep.OperatorID)

	updated, _ := s.preGenRepo.GetByID(dbCtx, sess.ID)
	vo := s.buildSessionVO(dbCtx, updated)
	_ = emit("result", vo)
	_ = emit("done", map[string]any{
		"session_id":        sess.ID,
		"status":            models.PreGenStatusBlueprintReady,
		"prompt_tokens":     totalUsage.PromptTokens,
		"completion_tokens": totalUsage.CompletionTokens,
		"latency_ms":        latencyMs,
	})
}

// ConfirmSession 原子保存最终微调蓝图并创建关联 GenTask（POST /api/pregen-sessions/:id/confirm -> 202）：
// 强幂等保护：已 confirmed 且有 generated_task_id 时直接返回既有任务；若队列满返 429 则保持 blueprint_ready 不丢草稿。
func (s *PreGenService) ConfirmSession(
	ctx context.Context,
	user *commonModels.User,
	id uint,
	req ConfirmPreGenRequest,
) (*PreGenConfirmVO, error) {
	sess, err := s.preGenRepo.GetByID(ctx, id)
	if err != nil {
		return nil, err
	}
	if !s.isOwnerOrAdmin(user, sess.CreatedBy) {
		return nil, ErrPreGenForbidden
	}

	// 强幂等保护：已 confirmed 且已创建任务时直接返回既有任务详情
	if sess.Status == models.PreGenStatusConfirmed && sess.GeneratedTaskID != nil && *sess.GeneratedTaskID > 0 {
		if existingVO, gErr := s.genSvc.GetTaskDetail(ctx, *sess.GeneratedTaskID); gErr == nil && existingVO != nil {
			return &PreGenConfirmVO{
				Session: s.buildSessionVO(ctx, sess),
				Task:    *existingVO,
			}, nil
		}
	}

	if sess.Status != models.PreGenStatusBlueprintReady {
		return nil, ErrPreGenBusyConflict
	}

	var bp *agent.FrozenBlueprint
	if req.FrozenBlueprint != nil {
		bp = req.FrozenBlueprint
	} else {
		var parsed agent.FrozenBlueprint
		if err := json.Unmarshal(sess.FrozenBlueprintJSON, &parsed); err != nil {
			return nil, fmt.Errorf("%w: 当前会话缺少有效蓝图", ErrInvalidPreGenParam)
		}
		bp = &parsed
	}
	if err := agent.ValidateFrozenBlueprint(bp); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrInvalidPreGenParam, err)
	}
	if models.NormalizeIntentKind(sess.IntentKind) != models.IntentKindFeatureDesign {
		bp.ProposedItems = nil
	}
	if findings := verifier.ScanChannelText(nil, "pregen_confirm", bp.CombinedText()); len(findings) > 0 {
		return nil, &PreGenSecretBlockedError{Findings: findings}
	}
	bpJSON, _ := json.Marshal(bp)

	mode := sess.Mode
	if strings.TrimSpace(req.Mode) != "" {
		mode = strings.TrimSpace(req.Mode)
	}
	modelOverride := sess.ModelOverride
	if strings.TrimSpace(req.Model) != "" {
		modelOverride = strings.TrimSpace(req.Model)
	}
	var excludeIDs []uint
	_ = json.Unmarshal(sess.ExcludeRefDocIDsJSON, &excludeIDs)

	// 先提交生成任务（若队列满返 429 QUEUE_FULL，则会话安全保留在 blueprint_ready）
	sessIDCopy := sess.ID
	submitResp, subErr := s.genSvc.SubmitGenerateTask(ctx, GenerateTaskRequest{
		RepoID:           sess.RepoID,
		Subdirectory:     sess.Subdirectory,
		RefName:          sess.RefName,
		DocTypes:         []string{sess.DocTypeSlug},
		Mode:             mode,
		Model:            modelOverride,
		ArchElementID:    sess.ArchElementID,
		ExcludeRefDocIDs: excludeIDs,
		IntentKind:       sess.IntentKind,
		PreGenSessionID:  &sessIDCopy,
		rawBriefJSON:     datatypes.JSON(bpJSON),
	}, user.ID)
	if subErr != nil {
		return nil, subErr
	}

	taskID := submitResp.ID
	ok, transErr := s.preGenRepo.TransitionPreGenStatus(ctx, sess.ID, []string{models.PreGenStatusBlueprintReady}, models.PreGenStatusConfirmed, map[string]any{
		"frozen_blueprint_json": datatypes.JSON(bpJSON),
		"generated_task_id":     &taskID,
		"mode":                  mode,
		"model_override":        modelOverride,
		"last_error":            "",
	})
	if transErr != nil {
		return nil, transErr
	}
	if !ok {
		// 并发 confirm 竞态：若另一请求已置 confirmed，则取消本次多余任务并返回既有任务
		if latest, lErr := s.preGenRepo.GetByID(ctx, sess.ID); lErr == nil && latest.Status == models.PreGenStatusConfirmed && latest.GeneratedTaskID != nil {
			_, _ = s.genSvc.CancelTask(ctx, taskID)
			if existingVO, gErr := s.genSvc.GetTaskDetail(ctx, *latest.GeneratedTaskID); gErr == nil && existingVO != nil {
				return &PreGenConfirmVO{
					Session: s.buildSessionVO(ctx, latest),
					Task:    *existingVO,
				}, nil
			}
		}
		return nil, ErrPreGenBusyConflict
	}

	confirmed, _ := s.preGenRepo.GetByID(ctx, sess.ID)
	return &PreGenConfirmVO{
		Session: s.buildSessionVO(ctx, confirmed),
		Task:    submitResp.GenTaskDetailVO,
	}, nil
}

// CancelSession 取消前置对齐会话：若正在推理则立即 Interrupt 并异步 DeleteSession；confirmed 态拒绝取消返 409。
func (s *PreGenService) CancelSession(ctx context.Context, user *commonModels.User, id uint) (*PreGenSessionVO, error) {
	sess, err := s.preGenRepo.GetByID(ctx, id)
	if err != nil {
		return nil, err
	}
	if !s.isOwnerOrAdmin(user, sess.CreatedBy) {
		return nil, ErrPreGenForbidden
	}
	if sess.Status == models.PreGenStatusConfirmed {
		return nil, ErrPreGenConfirmedImmutable
	}
	if sess.Status == models.PreGenStatusCanceled || sess.Status == models.PreGenStatusExpired {
		return s.buildSessionVO(ctx, sess), nil
	}

	s.cancelActiveTurn(sess.ID)
	sid := strings.TrimSpace(sess.AgentSessionID)
	if sid != "" && s.genSvc != nil && s.genSvc.agentRunner != nil {
		_ = s.genSvc.agentRunner.Interrupt(ctx, sid)
	}

	cancelable := []string{
		models.PreGenStatusDraft,
		models.PreGenStatusAnalyzing,
		models.PreGenStatusAwaitingAnswers,
		models.PreGenStatusSynthesizing,
		models.PreGenStatusBlueprintReady,
		models.PreGenStatusFailed,
	}
	_, _ = s.preGenRepo.TransitionPreGenStatus(ctx, sess.ID, cancelable, models.PreGenStatusCanceled, map[string]any{
		"agent_session_id": "",
	})

	if sid != "" && s.genSvc != nil && s.genSvc.agentRunner != nil {
		runner := s.genSvc.agentRunner
		go func(sessionID string) {
			dCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			_ = runner.DeleteSession(dCtx, sessionID)
		}(sid)
	}

	updated, err := s.preGenRepo.GetByID(ctx, sess.ID)
	if err != nil {
		return nil, err
	}
	return s.buildSessionVO(ctx, updated), nil
}

func (s *PreGenService) buildSessionVO(ctx context.Context, sess *models.PreGenSession) *PreGenSessionVO {
	if sess == nil {
		return nil
	}
	displayName := sess.DocTypeSlug
	if s.docTypeRepo != nil {
		if dt, _, err := s.docTypeRepo.GetBySlug(ctx, sess.DocTypeSlug); err == nil && dt != nil && strings.TrimSpace(dt.DisplayName) != "" {
			displayName = dt.DisplayName
		}
	}
	var excludeIDs []uint
	_ = json.Unmarshal(sess.ExcludeRefDocIDsJSON, &excludeIDs)
	if excludeIDs == nil {
		excludeIDs = []uint{}
	}
	var refSnaps []models.TaskReferenceDocSnapshot
	_ = json.Unmarshal(sess.RefDocSnapshotsJSON, &refSnaps)

	var bpPtr *agent.FrozenBlueprint
	if trimmed := strings.TrimSpace(string(sess.FrozenBlueprintJSON)); trimmed != "" && trimmed != "{}" && trimmed != "null" {
		var bp agent.FrozenBlueprint
		if err := json.Unmarshal([]byte(trimmed), &bp); err == nil && bp.Goal != "" {
			bpPtr = &bp
		}
	}

	lockedMap := s.loadLockedSlotsMap(ctx, sess)
	lockedSlots := make([]string, 0, len(lockedMap))
	for sid := range lockedMap {
		lockedSlots = append(lockedSlots, sid)
	}

	vo := &PreGenSessionVO{
		ID:                 sess.ID,
		RepoID:             sess.RepoID,
		Subdirectory:       sess.Subdirectory,
		RefName:            sess.RefName,
		DocTypeSlug:        sess.DocTypeSlug,
		DocTypeDisplayName: displayName,
		DocKey:             sess.DocKey,
		ArchElementID:      sess.ArchElementID,
		Mode:               sess.Mode,
		IntentKind:         models.NormalizeIntentKind(sess.IntentKind),
		Status:             sess.Status,
		RoundCount:         sess.RoundCount,
		MaxRounds:          sess.MaxRounds,
		CommitSHA:          sess.CommitSHA,
		RefDocsDigest:      sess.RefDocsDigest,
		ExcludeRefDocIDs:   excludeIDs,
		RefDocSnapshots:    refSnaps,
		ModelOverride:      sess.ModelOverride,
		InstanceGen:        sess.InstanceGen,
		AgentSessionID:     sess.AgentSessionID,
		UserBrief:          *unmarshalUserBrief(sess.UserBriefJSON),
		Findings:           unmarshalPreGenFindings(sess.FindingsJSON),
		Rounds:             unmarshalPreGenRounds(sess.RoundsJSON),
		FrozenBlueprint:    bpPtr,
		GeneratedTaskID:    sess.GeneratedTaskID,
		LastError:          sess.LastError,
		ContextDrift:       s.computeContextDrift(ctx, sess, excludeIDs),
		LockedSlotIDs:      lockedSlots,
		CreatedBy:          sess.CreatedBy,
		LastActivityAt:     sess.LastActivityAt,
		ExpiresAt:          sess.ExpiresAt,
		CreatedAt:          sess.CreatedAt,
		UpdatedAt:          sess.UpdatedAt,
	}
	return vo
}

func (s *PreGenService) computeContextDrift(ctx context.Context, sess *models.PreGenSession, excludeIDs []uint) bool {
	if sess == nil || sess.Status == models.PreGenStatusDraft || sess.Status == models.PreGenStatusConfirmed {
		return false
	}
	// 1. 检查分支是否已切换
	if s.masterRepo != nil && s.genSvc != nil {
		if repo, err := s.masterRepo.GetRepository(ctx, sess.RepoID); err == nil && repo != nil {
			effBranch := s.genSvc.resolveEffectiveBranch(ctx, repo)
			if effBranch != "" && sess.RefName != "" && effBranch != sess.RefName {
				return true
			}
		}
	}
	// 2. 检查最新快照 CommitSHA 是否已变化
	if strings.TrimSpace(sess.CommitSHA) != "" && s.snapRepo != nil {
		if snaps, err := s.snapRepo.ListLatestByRepos(ctx, []uint{sess.RepoID}); err == nil {
			for _, sn := range snaps {
				if sn.Subdirectory == sess.Subdirectory && sn.RefName == sess.RefName &&
					strings.TrimSpace(sn.CommitSHA) != "" && strings.TrimSpace(sn.CommitSHA) != strings.TrimSpace(sess.CommitSHA) {
					return true
				}
			}
		}
	}
	// 3. 检查生效参考文档摘要是否已变化
	if s.refDocSvc != nil && sess.RoundCount > 0 {
		repoIDCopy := sess.RepoID
		if eff, err := s.refDocSvc.ResolveEffectiveRefDocs(ctx, ResolveEffectiveRefDocsRequest{
			ArchElementID: sess.ArchElementID,
			RepoID:        &repoIDCopy,
			Subdirectory:  sess.Subdirectory,
			DocTypeSlug:   sess.DocTypeSlug,
			ExcludeDocIDs: excludeIDs,
		}, nil); err == nil && eff != nil {
			if ComputeRefDocsDigest(eff.Snapshots) != strings.TrimSpace(sess.RefDocsDigest) {
				return true
			}
		}
	}
	return false
}

func (s *PreGenService) loadLockedSlotsMap(ctx context.Context, sess *models.PreGenSession) map[string]bool {
	out := make(map[string]bool)
	if sess == nil || s.docRepo == nil {
		return out
	}
	doc, err := s.docRepo.GetByScope(ctx, sess.RepoID, sess.Subdirectory, sess.RefName, sess.DocTypeSlug)
	if err != nil || doc == nil || doc.CurrentRevisionNo <= 0 {
		return out
	}
	rev, evs, err := s.docRepo.GetRevisionWithSections(ctx, doc.ID, doc.CurrentRevisionNo)
	if err != nil || rev == nil {
		return out
	}
	snaps := overlaySectionMetadata(unmarshalSectionSnapshots(rev.SectionsJSON), evs)
	for _, sn := range snaps {
		if sn.Ownership == models.OwnershipLocked && strings.TrimSpace(sn.Markdown) != "" {
			out[sn.SlotID] = true
		}
	}
	return out
}

func (s *PreGenService) recordPreGenUsage(
	dbCtx context.Context,
	sess *models.PreGenSession,
	dtRevID uint,
	stage string,
	modelLabel string,
	usage agent.UsageSummary,
	latencyMs int64,
	status string,
	errCode string,
	operatorID uint,
) {
	if s.govRepo == nil || sess == nil {
		return
	}
	revIDCopy := dtRevID
	row := &models.LLMUsageLog{
		RepoID:             sess.RepoID,
		DocTypeSlug:        sess.DocTypeSlug,
		DocTypeRevisionID:  &revIDCopy,
		Engine:             models.EngineOpenCode,
		RunAttemptID:       sess.RunAttemptID,
		StepKey:            stage,
		Stage:              stage,
		ModelName:          truncateRunes(modelLabel, 128),
		PromptTokens:       usage.PromptTokens,
		CachedPromptTokens: usage.CachedPromptTokens,
		CompletionTokens:   usage.CompletionTokens,
		LatencyMs:          latencyMs,
		Status:             status,
		ErrorCode:          errCode,
		OperatorID:         operatorID,
	}
	if err := s.govRepo.RecordLLMUsage(dbCtx, row); err != nil {
		log.Printf("[%s] 记录前置对齐用量失败（不影响主流程）: %v", config.ServiceName, err)
	}
}

func unmarshalUserBrief(raw datatypes.JSON) *agent.UserBrief {
	var b agent.UserBrief
	if len(raw) > 2 {
		_ = json.Unmarshal(raw, &b)
	}
	return &b
}

func unmarshalPreGenFindings(raw datatypes.JSON) agent.PreGenFindings {
	var f agent.PreGenFindings
	if len(raw) > 2 {
		_ = json.Unmarshal(raw, &f)
	}
	if f.CodeFindings == nil {
		f.CodeFindings = []agent.PreGenCodeFinding{}
	}
	if f.RefDocConstraints == nil {
		f.RefDocConstraints = []agent.PreGenRefConstraint{}
	}
	if f.ImpactRisks == nil {
		f.ImpactRisks = []agent.PreGenImpactRisk{}
	}
	return f
}

func unmarshalPreGenRounds(raw datatypes.JSON) []agent.PreGenRound {
	var rounds []agent.PreGenRound
	if len(raw) > 2 {
		_ = json.Unmarshal(raw, &rounds)
	}
	if rounds == nil {
		rounds = []agent.PreGenRound{}
	}
	return rounds
}

// mergeAnswersIntoRounds 按 question_id 将作答精准归并至各自所属轮次（杜绝 Round 1/2 串轮覆盖）。
func mergeAnswersIntoRounds(rounds []agent.PreGenRound, answers []agent.PreGenAnswer, clearAll bool) []agent.PreGenRound {
	if len(rounds) == 0 {
		return rounds
	}
	if clearAll {
		for i := range rounds {
			rounds[i].Answers = nil
		}
		return rounds
	}
	ansMap := make(map[string]agent.PreGenAnswer, len(answers))
	for _, a := range answers {
		qid := strings.TrimSpace(a.QuestionID)
		if qid != "" {
			ansMap[qid] = a
		}
	}
	for rIdx := range rounds {
		existingMap := make(map[string]agent.PreGenAnswer, len(rounds[rIdx].Answers))
		for _, a := range rounds[rIdx].Answers {
			qid := strings.TrimSpace(a.QuestionID)
			if qid != "" {
				existingMap[qid] = a
			}
		}
		roundAnswers := make([]agent.PreGenAnswer, 0, len(rounds[rIdx].Questions))
		for _, q := range rounds[rIdx].Questions {
			if a, ok := ansMap[q.ID]; ok {
				roundAnswers = append(roundAnswers, a)
			} else if a, ok := existingMap[q.ID]; ok {
				roundAnswers = append(roundAnswers, a)
			}
		}
		rounds[rIdx].Answers = roundAnswers
	}
	return rounds
}

func mergePreGenFindings(prev agent.PreGenFindings, next *agent.PreGenAnalyzeOutput) agent.PreGenFindings {
	out := agent.PreGenFindings{
		CodeFindings:      append([]agent.PreGenCodeFinding(nil), prev.CodeFindings...),
		RefDocConstraints: append([]agent.PreGenRefConstraint(nil), prev.RefDocConstraints...),
		ImpactRisks:       append([]agent.PreGenImpactRisk(nil), prev.ImpactRisks...),
	}
	if next == nil {
		return out
	}
	seenCF := make(map[string]bool, len(out.CodeFindings))
	for _, cf := range out.CodeFindings {
		seenCF[cf.FilePath+"|"+cf.Summary] = true
	}
	for _, cf := range next.CodeFindings {
		k := cf.FilePath + "|" + cf.Summary
		if !seenCF[k] {
			seenCF[k] = true
			out.CodeFindings = append(out.CodeFindings, cf)
		}
	}
	seenRC := make(map[string]bool, len(out.RefDocConstraints))
	for _, rc := range out.RefDocConstraints {
		seenRC[fmt.Sprintf("%d|%d|%s", rc.RefDocID, rc.Version, rc.Constraint)] = true
	}
	for _, rc := range next.RefDocConstraints {
		k := fmt.Sprintf("%d|%d|%s", rc.RefDocID, rc.Version, rc.Constraint)
		if !seenRC[k] {
			seenRC[k] = true
			out.RefDocConstraints = append(out.RefDocConstraints, rc)
		}
	}
	seenIR := make(map[string]bool, len(out.ImpactRisks))
	for _, ir := range out.ImpactRisks {
		seenIR[ir.Evidence+"|"+ir.Summary] = true
	}
	for _, ir := range next.ImpactRisks {
		k := ir.Evidence + "|" + ir.Summary
		if !seenIR[k] {
			seenIR[k] = true
			out.ImpactRisks = append(out.ImpactRisks, ir)
		}
	}
	return out
}

func scanAnswersGate4(answers []agent.PreGenAnswer) []verifier.SecretFinding {
	var parts []string
	for _, a := range answers {
		if s := strings.TrimSpace(a.CustomText); s != "" {
			parts = append(parts, s)
		}
	}
	if len(parts) == 0 {
		return nil
	}
	return verifier.ScanChannelText(nil, "pregen_answers", strings.Join(parts, "\n"))
}

func ensureUnansweredAssumptions(bp *agent.FrozenBlueprint, rounds []agent.PreGenRound) {
	if bp == nil {
		return
	}
	existing := make(map[string]bool, len(bp.Assumptions))
	for _, a := range bp.Assumptions {
		existing[strings.TrimSpace(a.Item)] = true
	}
	for _, r := range rounds {
		ansMap := make(map[string]agent.PreGenAnswer, len(r.Answers))
		for _, a := range r.Answers {
			ansMap[strings.TrimSpace(a.QuestionID)] = a
		}
		for _, q := range r.Questions {
			ans, hasAns := ansMap[q.ID]
			answered := hasAns && !ans.Skipped && (len(ans.SelectedOptionIDs) > 0 || strings.TrimSpace(ans.CustomText) != "")
			if answered {
				continue
			}
			recLabel := ""
			for _, opt := range q.Options {
				if opt.Recommended {
					recLabel = opt.Label
					break
				}
			}
			if recLabel == "" && len(q.Options) > 0 {
				recLabel = q.Options[0].Label
			}
			itemText := fmt.Sprintf("%s：%s", q.Title, recLabel)
			if !existing[itemText] {
				existing[itemText] = true
				bp.Assumptions = append(bp.Assumptions, agent.FrozenAssumption{
					Item:   itemText,
					Reason: fmt.Sprintf("问题 %s 未作答，按推荐方案暂定为待确认假设", q.ID),
				})
			}
		}
	}
}

func isInStatuses(cur string, allowed []string) bool {
	for _, s := range allowed {
		if cur == s {
			return true
		}
	}
	return false
}

func dedupUintSlice(in []uint) []uint {
	if len(in) == 0 {
		return []uint{}
	}
	seen := make(map[uint]bool, len(in))
	out := make([]uint, 0, len(in))
	for _, v := range in {
		if v == 0 || seen[v] {
			continue
		}
		seen[v] = true
		out = append(out, v)
	}
	return out
}
