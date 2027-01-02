package services

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"path/filepath"
	"sort"
	"strings"
	"sync/atomic"
	"time"

	"code-archdoc/config"
	"code-archdoc/models"
	"code-archdoc/pkg/agent"
	"code-archdoc/pkg/doctype"
	"code-archdoc/pkg/repomap"
	"code-archdoc/pkg/verifier"
	commonModels "code-common/backend/models"

	"github.com/google/uuid"
	"gorm.io/datatypes"
)

type docTypeExecPlan struct {
	slug                 string
	asset                *doctype.AssetBundle
	revID                uint
	existingDoc          *models.Document
	priorCommitSHA       string
	priorEvRows          []models.SectionEvidence
	priorOrdered         []models.DocumentSectionSnapshot
	priorSections        map[string]models.DocumentSectionSnapshot
	priorEvAnchors       map[string][]models.EvidenceAnchor
	priorPreGenSessionID *uint
	priorIntentKind      string
	priorProposedItems   []verifier.ProposedItemSpec
	reviewGuidance       map[string][]string
}

// WithAgentRunner 注入 ADR-15 单常驻 OpenCode AgentRunner 防腐层及可选并发上限。
func (o *GenerationOrchestrator) WithAgentRunner(runner agent.AgentRunner, maxConcurrency int) *GenerationOrchestrator {
	o.agentRunner = runner
	if o.eventHub == nil {
		o.eventHub = NewTaskEventHub()
	}
	if maxConcurrency > 0 {
		o.opencodeSem = make(chan struct{}, maxConcurrency)
	}
	return o
}

// WithOpenCodeModelService 注入统一 OpenCode 模型目录与默认模型解析服务。
func (o *GenerationOrchestrator) WithOpenCodeModelService(svc *OpenCodeModelService) *GenerationOrchestrator {
	o.ocModelSvc = svc
	return o
}

// EventHub 返回实时任务进度事件总线（供 GET /api/tasks/:task_id/events SSE 订阅）。
func (o *GenerationOrchestrator) EventHub() *TaskEventHub {
	if o.eventHub == nil {
		o.eventHub = NewTaskEventHub()
	}
	return o.eventHub
}

func (o *GenerationOrchestrator) buildAgentModelRef(dbCtx context.Context, modelOverride, preferredModel string) (agent.ModelRef, error) {
	if o.ocModelSvc != nil {
		return o.ocModelSvc.ResolveAgentModelRef(dbCtx, modelOverride, preferredModel)
	}
	ep, cfg, err := ResolveLLMEndpoint(dbCtx, o.govRepo, preferredModel)
	if err != nil {
		return agent.ModelRef{}, err
	}
	label := strings.TrimSpace(cfg.ModelName)
	if strings.TrimSpace(cfg.OpenCodeModel) != "" {
		label = strings.TrimSpace(cfg.OpenCodeModel)
	}
	return agent.ModelRef{
		ProviderID:    "archdoc_ep",
		ModelID:       strings.TrimSpace(ep.ModelName),
		BaseURL:       strings.TrimSpace(ep.BaseURL),
		APIKey:        ep.APIKey,
		OpenCodeModel: strings.TrimSpace(cfg.OpenCodeModel),
		Label:         truncateRunes("[opencode] "+label, 128),
	}, nil
}

func (o *GenerationOrchestrator) resolvePreGenWarmHandoff(
	dbCtx context.Context,
	task *models.GenTask,
	commitSHA string,
	refSnaps []models.TaskReferenceDocSnapshot,
	viewDir string,
	operatorID uint,
) (warmSessionID string, warmInstanceGen int64, skipEnvTour bool) {
	if task == nil || task.PreGenSessionID == nil || *task.PreGenSessionID == 0 || o.preGenRepo == nil || o.agentRunner == nil {
		return "", 0, false
	}
	pg, err := o.preGenRepo.GetByID(dbCtx, *task.PreGenSessionID)
	if err != nil || pg == nil {
		return "", 0, false
	}
	sid := strings.TrimSpace(pg.AgentSessionID)
	if sid == "" || pg.InstanceGen <= 0 {
		return "", 0, false
	}
	// ADR-16 D-2 6 项强校验（前 5 项在服务层校验，第 6 项 ProbeSession+SwitchModel 在 ServeClient.RunDocument 中校验并自动回退）：
	// 1. instance_gen 一致
	hc := o.agentRunner.HealthCheck(dbCtx)
	if !hc.Available || (hc.InstanceGen > 0 && pg.InstanceGen != hc.InstanceGen) {
		return "", 0, false
	}
	// 2. commit_sha 一致
	if strings.TrimSpace(pg.CommitSHA) == "" || strings.TrimSpace(pg.CommitSHA) != strings.TrimSpace(commitSHA) {
		return "", 0, false
	}
	// 3. ref_docs_digest 一致
	if strings.TrimSpace(pg.RefDocsDigest) != ComputeRefDocsDigest(refSnaps) {
		return "", 0, false
	}
	// 4. 操作者一致（当前写权已在提交阶段通过 ScopeWrite 核验）
	if pg.CreatedBy != operatorID {
		return "", 0, false
	}
	// 5. 导出只读 WorkDir 路径一致
	if strings.TrimSpace(pg.WorkDirSnapshot) == "" || filepath.Clean(pg.WorkDirSnapshot) != filepath.Clean(viewDir) {
		return "", 0, false
	}
	return sid, pg.InstanceGen, true
}

func (o *GenerationOrchestrator) formatTaskBriefContext(task *models.GenTask) string {
	if task == nil || len(task.GenerationBriefJSON) == 0 {
		return ""
	}
	txt, err := agent.FormatGenerationBriefJSONForPrompt(task.IntentKind, task.GenerationBriefJSON)
	if err != nil {
		log.Printf("[%s] 格式化任务写作说明失败（安全降级忽略）: %v", config.ServiceName, err)
		return ""
	}
	return txt
}

func (o *GenerationOrchestrator) buildRepoMapSummaryText(rm *repomap.RepoMap) string {
	if rm == nil {
		return ""
	}
	var sb strings.Builder
	fmt.Fprintf(&sb, "- 范围: %q | 有效文件数: %d | 总代码行: %d | 降噪跳过: %d\n",
		rm.ScopePath, rm.TotalFiles, rm.TotalLOC, rm.SkippedFiles)
	if len(rm.EntryMarkers) > 0 {
		limit := min(len(rm.EntryMarkers), 20)
		sb.WriteString("- 入口/构建标记: " + strings.Join(rm.EntryMarkers[:limit], ", ") + "\n")
	}
	if len(rm.Directories) > 0 {
		sb.WriteString("- 核心目录分布:\n")
		limit := min(len(rm.Directories), 25)
		for _, d := range rm.Directories[:limit] {
			p := d.Path
			if p == "" {
				p = "."
			}
			fmt.Fprintf(&sb, "  - %s/ (%d files, %d LOC)\n", p, d.FileCount, d.LOC)
		}
	}
	if len(rm.ProtoContracts) > 0 {
		sb.WriteString("- 精确 Proto 契约:\n")
		for _, pf := range rm.ProtoContracts {
			var svcs []string
			for _, s := range pf.Services {
				svcs = append(svcs, fmt.Sprintf("%s(%d RPCs)", s.FullName, len(s.RPCs)))
			}
			fmt.Fprintf(&sb, "  - %s (pkg=%s, services=%s, messages=%d)\n",
				pf.FilePath, pf.Package, strings.Join(svcs, ", "), len(pf.Messages))
		}
	}
	if rm.CrossModuleBoundary != nil && (len(rm.CrossModuleBoundary.OutboundModules) > 0 || len(rm.CrossModuleBoundary.InboundModules) > 0) {
		fmt.Fprintf(&sb, "- 跨模块边界: outbound=%v inbound=%v\n",
			rm.CrossModuleBoundary.OutboundModules, rm.CrossModuleBoundary.InboundModules)
	}
	return sb.String()
}

func (o *GenerationOrchestrator) recordAgentUsageObservational(
	dbCtx context.Context,
	taskID *uint,
	docID *uint,
	repoID uint,
	slug string,
	dtRevID *uint,
	slotID string,
	runAttemptID string,
	stage string,
	modelLabel string,
	usage agent.UsageSummary,
	latencyMs int64,
	status string,
	errCode string,
	operatorID uint,
) {
	if o.govRepo == nil {
		return
	}
	// ADR-15 §5.1：按去重后的已完成步骤分别记录（严禁累加步进与累计双来源）；写失败不影响任务终态
	if len(usage.StepDetails) > 0 {
		for _, st := range usage.StepDetails {
			row := &models.LLMUsageLog{
				TaskID:             taskID,
				DocumentID:         docID,
				RepoID:             repoID,
				DocTypeSlug:        slug,
				DocTypeRevisionID:  dtRevID,
				SlotID:             slotID,
				Engine:             models.EngineOpenCode,
				RunAttemptID:       runAttemptID,
				StepKey:            st.StepKey,
				Stage:              stage,
				ModelName:          truncateRunes(modelLabel, 128),
				PromptTokens:       st.PromptTokens,
				CachedPromptTokens: st.CachedPromptTokens,
				CompletionTokens:   st.CompletionTokens,
				LatencyMs:          latencyMs,
				Status:             status,
				ErrorCode:          errCode,
				OperatorID:         operatorID,
			}
			if err := o.govRepo.RecordLLMUsage(dbCtx, row); err != nil {
				log.Printf("[%s] 观测用量流水写入失败（不影响任务终态）: %v", config.ServiceName, err)
			}
		}
		return
	}
	row := &models.LLMUsageLog{
		TaskID:             taskID,
		DocumentID:         docID,
		RepoID:             repoID,
		DocTypeSlug:        slug,
		DocTypeRevisionID:  dtRevID,
		SlotID:             slotID,
		Engine:             models.EngineOpenCode,
		RunAttemptID:       runAttemptID,
		StepKey:            "summary",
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
	if err := o.govRepo.RecordLLMUsage(dbCtx, row); err != nil {
		log.Printf("[%s] 观测用量流水写入失败（不影响任务终态）: %v", config.ServiceName, err)
	}
}

func (o *GenerationOrchestrator) collectActiveModuleSubdirs(dbCtx context.Context, repoID uint) []string {
	if o.moduleRepo == nil {
		return nil
	}
	mods, err := o.moduleRepo.ListModulesByRepo(dbCtx, repoID)
	if err != nil {
		return nil
	}
	out := make([]string, 0, len(mods))
	for _, m := range mods {
		if m.Status == models.ModuleStatusActive && strings.TrimSpace(m.Subdirectory) != "" {
			out = append(out, m.Subdirectory)
		}
	}
	return out
}

func (o *GenerationOrchestrator) prepareAgentWorkspace(
	ctx context.Context,
	dbCtx context.Context,
	repo *commonModels.Repository,
	subdir string,
	refName string,
) (repoRoot, viewDir, commitSHA string, rm *repomap.RepoMap, cleanup func(), err error) {
	modNames := o.collectActiveModuleSubdirs(dbCtx, repo.ID)
	snapReady, snapErr := o.snapSvc.EnsureSnapshotWithModules(ctx, repo, subdir, refName, modNames)
	if snapErr != nil {
		return "", "", "", nil, nil, snapErr
	}
	repoRoot = snapReady.RepoRoot
	gitSrcDir := snapReady.GitRepoDir
	if gitSrcDir == "" {
		gitSrcDir = repoRoot
	}
	rm = snapReady.RepoMap
	if snapReady.Snapshot != nil {
		commitSHA = snapReady.Snapshot.CommitSHA
	}
	var vErr error
	if o.snapSvc.IsSharedCodesMode() {
		// 共享模式：ExportReadOnlySubmoduleView 内部仅在秒级 git archive 阶段持两层共享读锁
		viewDir, cleanup, vErr = o.snapSvc.ExportReadOnlySubmoduleView(ctx, repo.ID, gitSrcDir, commitSHA, subdir)
	} else {
		vErr = o.snapSvc.WithRepoReadLock(repo.ID, func() error {
			var innerErr error
			viewDir, cleanup, innerErr = o.snapSvc.ExportReadOnlySubmoduleView(ctx, repo.ID, gitSrcDir, commitSHA, subdir)
			return innerErr
		})
	}
	if vErr != nil {
		if cleanup != nil {
			cleanup()
		}
		return "", "", "", nil, nil, vErr
	}
	if repoRoot == "" && o.snapSvc.IsSharedCodesMode() {
		repoRoot = viewDir
	}
	if cleanup == nil {
		cleanup = func() {}
	}
	return repoRoot, viewDir, commitSHA, rm, cleanup, nil
}

// executeGenerateTaskWithAgentRunner 使用 ADR-15 单常驻 OpenCode + 纯 Go RepoMap + 四级 Verifier 执行单文档生成。
// 取消全部业务 Token/文件配额拒单；逐槽位实时落盘并在中断/超时后保留已完成槽位。
func (o *GenerationOrchestrator) executeGenerateTaskWithAgentRunner(
	ctx context.Context,
	dbCtx context.Context,
	taskID uint,
	task *models.GenTask,
	repo *commonModels.Repository,
	slugs []string,
	operatorID uint,
) {
	if o.agentRunner == nil {
		o.markTaskFailed(dbCtx, taskID, models.TaskStatusExtracting, "ENGINE_UNAVAILABLE", "OpenCode 运行时未初始化或不可用")
		return
	}

	releaseRepoLease := o.leaseMgr.AcquireRepo(repo.ID)
	defer releaseRepoLease()

	// 1. 同步沙箱、构建纯 Go RepoMap 并导出无 .git 子模块只读视图
	o.EventHub().Publish(TaskEventVO{
		TaskID:    taskID,
		Type:      "step",
		Summary:   "正在同步代码仓并构建轻量代码地图...",
		Timestamp: time.Now(),
	})
	repoRoot, viewDir, commitSHA, rm, cleanupView, prepErr := o.prepareAgentWorkspace(ctx, dbCtx, repo, task.Subdirectory, task.RefName)
	if cleanupView != nil {
		defer cleanupView()
	}
	if prepErr != nil {
		if ctx.Err() != nil {
			o.markTaskCanceled(dbCtx, taskID, models.TaskStatusExtracting)
			return
		}
		o.markTaskFailed(dbCtx, taskID, models.TaskStatusExtracting, "EXTRACT_FAILED", prepErr.Error())
		return
	}

	snapRec, snapErr := o.ensureLightweightSnapshot(dbCtx, repo.ID, task.Subdirectory, task.RefName, commitSHA, rm)
	if snapErr != nil {
		o.markTaskFailed(dbCtx, taskID, models.TaskStatusExtracting, "SNAPSHOT_SAVE_FAILED", snapErr.Error())
		return
	}
	snapID := snapRec.ID
	releaseSnapLease := o.leaseMgr.AcquireSnapshot(snapID)
	defer releaseSnapLease()

	// 2. 加载 DocType v2 资产与历史锁定槽位（不执行任何 Token/文件业务配额熔断）
	plans := make([]*docTypeExecPlan, 0, len(slugs))
	for _, slug := range slugs {
		dtModel, dtRev, dtErr := o.docTypeRepo.GetBySlug(dbCtx, slug)
		if dtErr != nil || dtModel == nil || dtRev == nil {
			o.markTaskFailed(dbCtx, taskID, models.TaskStatusExtracting, "DOC_TYPE_NOT_FOUND", fmt.Sprintf("加载文档类型 %s 失败", slug))
			return
		}
		asset, loadErr := o.loadDocTypeAssetFromRevision(dtRev, slug)
		if loadErr != nil {
			o.markTaskFailed(dbCtx, taskID, models.TaskStatusExtracting, "DOC_TYPE_INVALID", loadErr.Error())
			return
		}
		plan := &docTypeExecPlan{
			slug:           slug,
			asset:          asset,
			revID:          dtRev.ID,
			priorSections:  make(map[string]models.DocumentSectionSnapshot),
			priorEvAnchors: make(map[string][]models.EvidenceAnchor),
		}
		if exDoc, exErr := o.docRepo.GetByScope(dbCtx, repo.ID, task.Subdirectory, snapRec.RefName, slug); exErr == nil && exDoc != nil {
			plan.existingDoc = exDoc
			plan.reviewGuidance = o.buildReviewGuidanceMap(dbCtx, exDoc.ID)
			if exDoc.CurrentRevisionNo > 0 {
				if prevRev, prevEvs, pErr := o.docRepo.GetRevisionWithSections(dbCtx, exDoc.ID, exDoc.CurrentRevisionNo); pErr == nil && prevRev != nil {
					plan.priorCommitSHA = prevRev.CommitSHA
					plan.priorPreGenSessionID = prevRev.PreGenSessionID
					plan.priorIntentKind = prevRev.IntentKind
					plan.priorProposedItems = unmarshalVerifierProposedItems(prevRev.ProposedItemsJSON)
					plan.priorEvRows = prevEvs
					snaps := overlaySectionMetadata(unmarshalSectionSnapshots(prevRev.SectionsJSON), prevEvs)
					plan.priorOrdered = snaps
					for _, sn := range snaps {
						plan.priorSections[sn.SlotID] = sn
					}
					for _, ev := range prevEvs {
						var anchors []models.EvidenceAnchor
						_ = json.Unmarshal(ev.EvidencesJSON, &anchors)
						plan.priorEvAnchors[ev.SlotID] = anchors
					}
				}
			}
		}
		plans = append(plans, plan)
	}

	refSnaps := o.resolveTaskRefDocSnapshots(task)
	wholeRepoRollup := o.isWholeRepoRollup(dbCtx, repo.ID, task.Subdirectory)

	runAttemptID := uuid.NewString()
	baseRevNo := 0
	if len(plans) > 0 && plans[0].existingDoc != nil {
		baseRevNo = plans[0].existingDoc.CurrentRevisionNo
	}

	if err := o.taskRepo.TransitionTaskStatus(dbCtx, taskID, models.TaskStatusExtracting, models.TaskStatusGenerating, map[string]any{
		"snapshot_id":      snapID,
		"run_attempt_id":   runAttemptID,
		"base_revision_no": baseRevNo,
		"progress_percent": 20,
	}); err != nil {
		return
	}

	releaseOCSlot, semErr := o.acquireOpenCodeSlot(ctx)
	if semErr != nil {
		o.markTaskCanceled(dbCtx, taskID, models.TaskStatusGenerating)
		return
	}
	defer releaseOCSlot()

	repoMapSummary := o.buildRepoMapSummaryText(rm)
	refDir, refDocsCtx := o.prepareAgentRefDocs(refSnaps)
	var moduleDigestsV2 []verifier.ModuleDigestSpec
	var moduleDigestsCtx string
	if wholeRepoRollup && len(plans) > 0 {
		moduleDigestsV2, moduleDigestsCtx = o.buildWholeRepoModuleDigestsV2(dbCtx, repo.ID, task.RefName, plans[0].asset.Meta)
	}

	taskTimeout := time.Duration(config.AppConfig.OpenCode.EffectiveTimeoutSeconds()) * time.Second
	idleTimeout := time.Duration(config.AppConfig.OpenCode.EffectiveIdleTimeoutSeconds()) * time.Second

	for _, plan := range plans {
		modelRef, mErr := o.buildAgentModelRef(dbCtx, task.ModelOverride, plan.asset.Meta.PreferredModel)
		if mErr != nil {
			o.markTaskFailed(dbCtx, taskID, models.TaskStatusGenerating, "LLM_CONFIG_INVALID", mErr.Error())
			return
		}

		// 批量创建槽位子任务记录（locked 直接标记 skipped_locked）
		slotTaskSlice := make([]models.GenSlotTask, 0, len(plan.asset.Meta.Slots))
		promptSlots := make([]agent.SlotPromptSpec, 0, len(plan.asset.Meta.Slots))
		totalActive := 0
		for _, sl := range plan.asset.Meta.Slots {
			prior, hasPrior := plan.priorSections[sl.SlotID]
			effOwnership := sl.Ownership
			if hasPrior && prior.Ownership != "" {
				effOwnership = prior.Ownership
			}
			st := models.GenSlotTask{
				TaskID:            taskID,
				DocTypeSlug:       plan.slug,
				DocTypeRevisionID: plan.revID,
				SlotID:            sl.SlotID,
				Status:            models.SlotTaskPending,
				ModelName:         modelRef.Label,
			}
			if effOwnership == models.OwnershipLocked && hasPrior && strings.TrimSpace(prior.Markdown) != "" {
				nowT := time.Now()
				st.Status = models.SlotTaskSkippedLocked
				st.OutputMarkdown = prior.Markdown
				st.FinishedAt = &nowT
			} else {
				totalActive++
				promptSlots = append(promptSlots, agent.SlotPromptSpec{
					SlotID:                 sl.SlotID,
					Title:                  sl.Title,
					Ownership:              effOwnership,
					Required:               sl.Required,
					MinChars:               sl.MinChars,
					Instruction:            sl.EffectiveInstruction(),
					AcceptanceCriteria:     append([]string(nil), sl.AcceptanceCriteria...),
					FocusGlobs:             append([]string(nil), sl.FocusGlobs...),
					ExistingMarkdown:       prior.Markdown,
					AllowInitialLockedSeed: effOwnership == models.OwnershipLocked,
				})
			}
			slotTaskSlice = append(slotTaskSlice, st)
		}
		if err := o.taskRepo.CreateSlotTasks(dbCtx, slotTaskSlice); err != nil {
			o.markTaskFailed(dbCtx, taskID, models.TaskStatusGenerating, "SLOT_CREATE_FAILED", err.Error())
			return
		}
		slotTaskByID := make(map[string]*models.GenSlotTask, len(slotTaskSlice))
		for i := range slotTaskSlice {
			slotTaskByID[slotTaskSlice[i].SlotID] = &slotTaskSlice[i]
		}

		var completedCount atomic.Int32
		started := time.Now()
		var lastSessionID string
		var lastPromptMsgID string
		var lastInstanceGen int64

		onEvent := func(ev agent.AgentEvent) {
			updates := map[string]any{}
			if ev.SessionID != "" && ev.SessionID != lastSessionID {
				lastSessionID = ev.SessionID
				updates["agent_session_id"] = ev.SessionID
			}
			if ev.InstanceGen > 0 && ev.InstanceGen != lastInstanceGen {
				lastInstanceGen = ev.InstanceGen
				updates["instance_gen"] = ev.InstanceGen
			}
			if ev.PromptMsgID != "" && ev.PromptMsgID != lastPromptMsgID {
				lastPromptMsgID = ev.PromptMsgID
				updates["prompt_msg_id"] = ev.PromptMsgID
			}
			if len(updates) > 0 {
				_ = o.taskRepo.UpdateTaskFields(dbCtx, taskID, updates)
			}
			o.EventHub().PublishFromAgentEvent(taskID, int(completedCount.Load()), totalActive, ev)
		}

		onSlotCompleted := func(out agent.SlotOutput) error {
			st := slotTaskByID[out.SlotID]
			if st == nil {
				return nil
			}
			nowT := time.Now()
			anchorsJSON, _ := json.Marshal(out.CitedAnchors)
			st.Status = models.SlotTaskCompleted
			st.OutputMarkdown = out.Markdown
			st.CitedAnchorsJSON = datatypes.JSON(anchorsJSON)
			st.FinishedAt = &nowT
			st.AttemptCount++
			_ = o.taskRepo.UpdateSlotTask(dbCtx, st)

			done := int(completedCount.Add(1))
			pct := 25
			if totalActive > 0 {
				pct = 25 + (done*60)/totalActive
			}
			_ = o.taskRepo.UpdateTaskFields(dbCtx, taskID, map[string]any{"progress_percent": pct})
			return nil
		}

		var docRes *agent.DocGenResult
		var runErr error
		if len(promptSlots) > 0 {
			o.EventHub().Publish(TaskEventVO{
				TaskID:     taskID,
				Type:       "step",
				TotalSlots: totalActive,
				Summary:    fmt.Sprintf("工作区与参考文档目录就绪，开始生成 %d 个章节槽位", len(promptSlots)),
				Timestamp:  time.Now(),
			})
			warmSID, warmGen, skipEnv := o.resolvePreGenWarmHandoff(dbCtx, task, commitSHA, refSnaps, viewDir, operatorID)
			docRes, runErr = o.agentRunner.RunDocument(ctx, agent.DocGenRequest{
				RunAttemptID:           runAttemptID,
				BaseRevisionNo:         baseRevNo,
				WorkDir:                viewDir,
				RefDir:                 refDir,
				Model:                  modelRef,
				DocTypeSlug:            plan.slug,
				DocTypeName:            plan.asset.Meta.DisplayName,
				SystemPrompt:           plan.asset.GenerationPromptMD,
				RepoMapSummary:         repoMapSummary,
				RefDocsContext:         refDocsCtx,
				ModuleDigestsContext:   moduleDigestsCtx,
				ReviewGuidance:         flattenReviewGuidance(plan.reviewGuidance),
				IntentKind:             models.NormalizeIntentKind(task.IntentKind),
				GenerationBriefContext: o.formatTaskBriefContext(task),
				WarmSessionID:          warmSID,
				WarmInstanceGen:        warmGen,
				SkipWorkspaceBootstrap: skipEnv,
				Slots:                  promptSlots,
				BatchSize:              1,
				TaskTimeout:            taskTimeout,
				IdleTimeout:            idleTimeout,
				OnSlotCompleted:        onSlotCompleted,
			}, onEvent)
		} else {
			docRes = &agent.DocGenResult{Slots: map[string]agent.SlotOutput{}}
		}

		latencyMs := time.Since(started).Milliseconds()
		statusStr := "success"
		errCode := ""
		if runErr != nil {
			statusStr = "failed"
			switch {
			case errors.Is(runErr, agent.ErrInterrupted) || ctx.Err() != nil:
				statusStr = "canceled"
				errCode = "CANCELED"
			case errors.Is(runErr, agent.ErrTaskTimeout):
				errCode = "TASK_TIMEOUT"
			case errors.Is(runErr, agent.ErrIdleTimeout):
				errCode = "IDLE_TIMEOUT"
			case errors.Is(runErr, agent.ErrRunnerUnavailable):
				errCode = "ENGINE_UNAVAILABLE"
			default:
				errCode = "AGENT_RUN_FAILED"
			}
		}

		var usageSum agent.UsageSummary
		if docRes != nil {
			usageSum = docRes.Usage
			if docRes.SessionID != "" {
				updates := map[string]any{
					"agent_session_id": docRes.SessionID,
					"prompt_msg_id":    docRes.PromptMsgID,
				}
				if docRes.InstanceGen > 0 {
					updates["instance_gen"] = docRes.InstanceGen
				}
				_ = o.taskRepo.UpdateTaskFields(dbCtx, taskID, updates)
			}
		}
		o.recordAgentUsageObservational(
			dbCtx, &taskID, nil, repo.ID, plan.slug, &plan.revID, "",
			runAttemptID, "doc_gen", modelRef.Label, usageSum, latencyMs, statusStr, errCode, operatorID,
		)

		// 标记未完成槽位状态（保留已完成槽位）
		for _, sl := range promptSlots {
			if docRes != nil {
				if _, ok := docRes.Slots[sl.SlotID]; ok {
					continue
				}
			}
			if st := slotTaskByID[sl.SlotID]; st != nil && st.Status != models.SlotTaskCompleted {
				nowT := time.Now()
				if statusStr == "canceled" {
					st.Status = models.SlotTaskCanceled
					if runErr != nil {
						st.ErrorMessage = runErr.Error()
					}
				} else {
					st.Status = models.SlotTaskFailed
					st.ErrorMessage = formatMissingSlotError(runErr, docRes, sl.SlotID)
				}
				st.FinishedAt = &nowT
				_ = o.taskRepo.UpdateSlotTask(dbCtx, st)
				if st.Status == models.SlotTaskFailed {
					o.EventHub().Publish(TaskEventVO{
						TaskID:         taskID,
						Type:           "slot_failed",
						SlotID:         sl.SlotID,
						CompletedSlots: int(completedCount.Load()),
						TotalSlots:     totalActive,
						Summary:        "槽位生成失败：" + st.ErrorMessage,
						Timestamp:      nowT,
					})
				}
			}
		}

		completedMap := map[string]agent.SlotOutput{}
		if docRes != nil && len(docRes.Slots) > 0 {
			completedMap = docRes.Slots
		}

		// 若被取消且有部分槽位已完成，先落盘部分修订再置 canceled（保持 Verifying 不可转 Canceled 的状态机契约）
		if runErr != nil && statusStr == "canceled" {
			if len(completedMap) > 0 {
				if docID, pErr := o.persistAgentGeneratedDocument(
					dbCtx, taskID, repo, task.Subdirectory, task.RefName, snapID, commitSHA,
					viewDir, repoRoot, rm, moduleDigestsV2, plan, completedMap, refSnaps, models.RevSourceAIGenerate, nil, nil, operatorID,
				); pErr == nil {
					for _, st := range slotTaskByID {
						st.DocumentID = &docID
						_ = o.taskRepo.UpdateSlotTask(dbCtx, st)
					}
				}
			}
			o.markTaskCanceled(dbCtx, taskID, models.TaskStatusGenerating)
			o.EventHub().Publish(TaskEventVO{TaskID: taskID, Type: "interrupted", Summary: "任务已中断，已完成槽位已落盘保留", Timestamp: time.Now()})
			return
		}

		if len(completedMap) == 0 && (runErr != nil || len(promptSlots) > 0) {
			failCode := errCode
			failMsg := ""
			if runErr != nil {
				failMsg = runErr.Error()
			} else {
				failCode = "ALL_SLOTS_FAILED"
				failMsg = "所有章节槽位均未生成成功，请重试"
			}
			o.markTaskFailed(dbCtx, taskID, models.TaskStatusGenerating, failCode, failMsg)
			o.EventHub().Publish(TaskEventVO{TaskID: taskID, Type: "failed", Summary: failMsg, Timestamp: time.Now()})
			return
		}

		// 3. generating -> verifying：四级证据 + 强制不可关闭 Gate 4 校验并落库
		if err := o.taskRepo.TransitionTaskStatus(dbCtx, taskID, models.TaskStatusGenerating, models.TaskStatusVerifying, map[string]any{
			"progress_percent": 90,
		}); err != nil {
			return
		}
		o.EventHub().Publish(TaskEventVO{
			TaskID:         taskID,
			Type:           "step",
			CompletedSlots: int(completedCount.Load()),
			TotalSlots:     totalActive,
			Summary:        "全部章节生成完成，正在执行四级证据校验与落盘...",
			Timestamp:      time.Now(),
		})

		docID, pErr := o.persistAgentGeneratedDocument(
			dbCtx, taskID, repo, task.Subdirectory, task.RefName, snapID, commitSHA,
			viewDir, repoRoot, rm, moduleDigestsV2, plan, completedMap, refSnaps, models.RevSourceAIGenerate, nil, nil, operatorID,
		)
		if pErr != nil {
			o.markTaskFailed(dbCtx, taskID, models.TaskStatusVerifying, "PERSIST_FAILED", pErr.Error())
			o.EventHub().Publish(TaskEventVO{TaskID: taskID, Type: "failed", Summary: pErr.Error(), Timestamp: time.Now()})
			return
		}
		for _, st := range slotTaskByID {
			st.DocumentID = &docID
			_ = o.taskRepo.UpdateSlotTask(dbCtx, st)
		}

		if runErr != nil {
			// 超时/部分失败：已完成槽位已持久化落盘，任务收口为 failed
			o.markTaskFailed(dbCtx, taskID, models.TaskStatusVerifying, errCode, runErr.Error())
			o.EventHub().Publish(TaskEventVO{TaskID: taskID, Type: "failed", Summary: runErr.Error(), Timestamp: time.Now()})
			return
		}
	}

	finNow := time.Now()
	_ = o.taskRepo.TransitionTaskStatus(dbCtx, taskID, models.TaskStatusVerifying, models.TaskStatusReady, map[string]any{
		"progress_percent": 100,
		"finished_at":      finNow,
	})
	o.EventHub().Publish(TaskEventVO{
		TaskID:    taskID,
		Type:      "succeeded",
		Summary:   "文档生成并校验完成",
		Timestamp: finNow,
	})
}

// executeIncrementalRefreshWithAgentRunner 通过单常驻 OpenCode 执行章节级增量刷新（ADR-15 D-2.2）：
// 仅对 targetSlots \ lockedSlots 发起 OpenCode 调用；未受影响章节与 locked 章节 content_sha256 严格字节级不变。
func (o *GenerationOrchestrator) executeIncrementalRefreshWithAgentRunner(
	ctx context.Context,
	dbCtx context.Context,
	taskID uint,
	repo *commonModels.Repository,
	doc *models.Document,
	targetSlots []string,
	driftedLockedSlots map[string]bool,
	operatorID uint,
) {
	if o.agentRunner == nil {
		o.markTaskFailed(dbCtx, taskID, models.TaskStatusExtracting, "ENGINE_UNAVAILABLE", "OpenCode 运行时未初始化或不可用")
		return
	}

	releaseRepoLease := o.leaseMgr.AcquireRepo(repo.ID)
	defer releaseRepoLease()

	latestDoc, err := o.docRepo.GetByID(dbCtx, doc.ID)
	if err != nil {
		o.markTaskFailed(dbCtx, taskID, models.TaskStatusExtracting, "DOC_NOT_FOUND", err.Error())
		return
	}
	if latestDoc.CurrentRevisionNo <= 0 {
		o.markTaskFailed(dbCtx, taskID, models.TaskStatusExtracting, "DOC_NO_REVISION", "目标文档尚无基础修订")
		return
	}
	prevRev, prevEvs, err := o.docRepo.GetRevisionWithSections(dbCtx, latestDoc.ID, latestDoc.CurrentRevisionNo)
	if err != nil {
		o.markTaskFailed(dbCtx, taskID, models.TaskStatusExtracting, "REV_NOT_FOUND", err.Error())
		return
	}

	taskRow, _, _ := o.taskRepo.GetTaskWithSlots(dbCtx, taskID)
	refSnaps := o.resolveTaskRefDocSnapshots(taskRow)
	wholeRepoRollup := o.isWholeRepoRollup(dbCtx, repo.ID, latestDoc.Subdirectory)

	o.EventHub().Publish(TaskEventVO{
		TaskID:    taskID,
		Type:      "step",
		Summary:   "正在同步代码仓并构建轻量代码地图...",
		Timestamp: time.Now(),
	})
	repoRoot, viewDir, commitSHA, rm, cleanupView, prepErr := o.prepareAgentWorkspace(ctx, dbCtx, repo, latestDoc.Subdirectory, latestDoc.RefName)
	if cleanupView != nil {
		defer cleanupView()
	}
	if prepErr != nil {
		if ctx.Err() != nil {
			o.markTaskCanceled(dbCtx, taskID, models.TaskStatusExtracting)
			return
		}
		o.markTaskFailed(dbCtx, taskID, models.TaskStatusExtracting, "EXTRACT_FAILED", prepErr.Error())
		return
	}

	snapRec, snapErr := o.ensureLightweightSnapshot(dbCtx, repo.ID, latestDoc.Subdirectory, latestDoc.RefName, commitSHA, rm)
	if snapErr != nil {
		o.markTaskFailed(dbCtx, taskID, models.TaskStatusExtracting, "SNAPSHOT_SAVE_FAILED", snapErr.Error())
		return
	}
	snapID := snapRec.ID
	releaseSnapLease := o.leaseMgr.AcquireSnapshot(snapID)
	defer releaseSnapLease()

	dtModel, dtRev, dtErr := o.docTypeRepo.GetBySlug(dbCtx, latestDoc.DocTypeSlug)
	if dtErr != nil || dtModel == nil || dtRev == nil {
		o.markTaskFailed(dbCtx, taskID, models.TaskStatusExtracting, "DOC_TYPE_NOT_FOUND", "加载文档类型修订失败")
		return
	}
	asset, loadErr := o.loadDocTypeAssetFromRevision(dtRev, latestDoc.DocTypeSlug)
	if loadErr != nil {
		o.markTaskFailed(dbCtx, taskID, models.TaskStatusExtracting, "DOC_TYPE_INVALID", loadErr.Error())
		return
	}

	priorOrdered := overlaySectionMetadata(unmarshalSectionSnapshots(prevRev.SectionsJSON), prevEvs)
	plan := &docTypeExecPlan{
		slug:                 latestDoc.DocTypeSlug,
		asset:                asset,
		revID:                dtRev.ID,
		existingDoc:          latestDoc,
		priorCommitSHA:       prevRev.CommitSHA,
		priorPreGenSessionID: prevRev.PreGenSessionID,
		priorIntentKind:      prevRev.IntentKind,
		priorProposedItems:   unmarshalVerifierProposedItems(prevRev.ProposedItemsJSON),
		priorOrdered:         priorOrdered,
		priorEvRows:          prevEvs,
		priorSections:        make(map[string]models.DocumentSectionSnapshot, len(priorOrdered)),
		priorEvAnchors:       make(map[string][]models.EvidenceAnchor, len(prevEvs)),
		reviewGuidance:       o.buildReviewGuidanceMap(dbCtx, latestDoc.ID),
	}
	for _, sn := range priorOrdered {
		plan.priorSections[sn.SlotID] = sn
	}
	for _, ev := range prevEvs {
		var anchors []models.EvidenceAnchor
		_ = json.Unmarshal(ev.EvidencesJSON, &anchors)
		plan.priorEvAnchors[ev.SlotID] = anchors
	}

	targetSet := make(map[string]bool, len(targetSlots))
	for _, sid := range targetSlots {
		if strings.TrimSpace(sid) != "" {
			targetSet[strings.TrimSpace(sid)] = true
		}
	}

	incModelOverride := ""
	if taskRow != nil {
		incModelOverride = taskRow.ModelOverride
	}
	modelRef, mErr := o.buildAgentModelRef(dbCtx, incModelOverride, asset.Meta.PreferredModel)
	if mErr != nil {
		o.markTaskFailed(dbCtx, taskID, models.TaskStatusExtracting, "LLM_CONFIG_INVALID", mErr.Error())
		return
	}

	runAttemptID := uuid.NewString()
	if err := o.taskRepo.TransitionTaskStatus(dbCtx, taskID, models.TaskStatusExtracting, models.TaskStatusGenerating, map[string]any{
		"snapshot_id":      snapID,
		"run_attempt_id":   runAttemptID,
		"base_revision_no": latestDoc.CurrentRevisionNo,
		"progress_percent": 20,
	}); err != nil {
		return
	}

	releaseOCSlot, semErr := o.acquireOpenCodeSlot(ctx)
	if semErr != nil {
		o.markTaskCanceled(dbCtx, taskID, models.TaskStatusGenerating)
		return
	}
	defer releaseOCSlot()

	slotTaskSlice := make([]models.GenSlotTask, 0, len(asset.Meta.Slots))
	promptSlots := make([]agent.SlotPromptSpec, 0)
	for _, sl := range asset.Meta.Slots {
		if !targetSet[sl.SlotID] {
			continue
		}
		prior, hasPrior := plan.priorSections[sl.SlotID]
		effOwnership := sl.Ownership
		if hasPrior && prior.Ownership != "" {
			effOwnership = prior.Ownership
		}
		docIDCopy := latestDoc.ID
		st := models.GenSlotTask{
			TaskID:            taskID,
			DocTypeSlug:       plan.slug,
			DocTypeRevisionID: plan.revID,
			SlotID:            sl.SlotID,
			DocumentID:        &docIDCopy,
			Status:            models.SlotTaskPending,
			ModelName:         modelRef.Label,
		}
		if effOwnership == models.OwnershipLocked {
			nowT := time.Now()
			st.Status = models.SlotTaskSkippedLocked
			st.OutputMarkdown = prior.Markdown
			st.FinishedAt = &nowT
		} else {
			promptSlots = append(promptSlots, agent.SlotPromptSpec{
				SlotID:             sl.SlotID,
				Title:              sl.Title,
				Ownership:          effOwnership,
				Required:           sl.Required,
				MinChars:           sl.MinChars,
				Instruction:        sl.EffectiveInstruction(),
				AcceptanceCriteria: append([]string(nil), sl.AcceptanceCriteria...),
				FocusGlobs:         append([]string(nil), sl.FocusGlobs...),
				ExistingMarkdown:   prior.Markdown,
			})
		}
		slotTaskSlice = append(slotTaskSlice, st)
	}
	if len(slotTaskSlice) > 0 {
		_ = o.taskRepo.CreateSlotTasks(dbCtx, slotTaskSlice)
	}
	slotTaskByID := make(map[string]*models.GenSlotTask, len(slotTaskSlice))
	for i := range slotTaskSlice {
		slotTaskByID[slotTaskSlice[i].SlotID] = &slotTaskSlice[i]
	}

	var moduleDigestsV2 []verifier.ModuleDigestSpec
	var moduleDigestsCtx string
	if wholeRepoRollup {
		moduleDigestsV2, moduleDigestsCtx = o.buildWholeRepoModuleDigestsV2(dbCtx, repo.ID, latestDoc.RefName, asset.Meta)
	}

	var completedCount atomic.Int32
	totalActive := len(promptSlots)
	started := time.Now()
	taskTimeout := time.Duration(config.AppConfig.OpenCode.EffectiveTimeoutSeconds()) * time.Second
	idleTimeout := time.Duration(config.AppConfig.OpenCode.EffectiveIdleTimeoutSeconds()) * time.Second

	var docRes *agent.DocGenResult
	var runErr error
	if len(promptSlots) > 0 {
		o.EventHub().Publish(TaskEventVO{
			TaskID:     taskID,
			Type:       "step",
			TotalSlots: totalActive,
			Summary:    fmt.Sprintf("工作区与参考文档目录就绪，开始增量刷新 %d 个章节槽位", len(promptSlots)),
			Timestamp:  time.Now(),
		})
		incRefDir, incRefCtx := o.prepareAgentRefDocs(refSnaps)
		incIntentKind := models.IntentKindReverseFocus
		if taskRow != nil {
			incIntentKind = models.NormalizeIntentKind(taskRow.IntentKind)
		}
		docRes, runErr = o.agentRunner.RunDocument(ctx, agent.DocGenRequest{
			RunAttemptID:           runAttemptID,
			BaseRevisionNo:         latestDoc.CurrentRevisionNo,
			WorkDir:                viewDir,
			RefDir:                 incRefDir,
			Model:                  modelRef,
			DocTypeSlug:            plan.slug,
			DocTypeName:            asset.Meta.DisplayName,
			SystemPrompt:           asset.GenerationPromptMD,
			RepoMapSummary:         o.buildRepoMapSummaryText(rm),
			RefDocsContext:         incRefCtx,
			ModuleDigestsContext:   moduleDigestsCtx,
			ReviewGuidance:         flattenReviewGuidance(plan.reviewGuidance),
			IntentKind:             incIntentKind,
			GenerationBriefContext: o.formatTaskBriefContext(taskRow),
			Slots:                  promptSlots,
			BatchSize:              1,
			TaskTimeout:            taskTimeout,
			IdleTimeout:            idleTimeout,
			OnSlotCompleted: func(out agent.SlotOutput) error {
				if st := slotTaskByID[out.SlotID]; st != nil {
					nowT := time.Now()
					anchorsJSON, _ := json.Marshal(out.CitedAnchors)
					st.Status = models.SlotTaskCompleted
					st.OutputMarkdown = out.Markdown
					st.CitedAnchorsJSON = datatypes.JSON(anchorsJSON)
					st.FinishedAt = &nowT
					st.AttemptCount++
					_ = o.taskRepo.UpdateSlotTask(dbCtx, st)
				}
				done := int(completedCount.Add(1))
				pct := 25 + (done*60)/max(totalActive, 1)
				_ = o.taskRepo.UpdateTaskFields(dbCtx, taskID, map[string]any{"progress_percent": pct})
				return nil
			},
		}, func(ev agent.AgentEvent) {
			if ev.SessionID != "" {
				_ = o.taskRepo.UpdateTaskFields(dbCtx, taskID, map[string]any{"agent_session_id": ev.SessionID})
			}
			if ev.PromptMsgID != "" {
				_ = o.taskRepo.UpdateTaskFields(dbCtx, taskID, map[string]any{"prompt_msg_id": ev.PromptMsgID})
			}
			o.EventHub().PublishFromAgentEvent(taskID, int(completedCount.Load()), totalActive, ev)
		})
	} else {
		docRes = &agent.DocGenResult{Slots: map[string]agent.SlotOutput{}}
	}

	latencyMs := time.Since(started).Milliseconds()
	statusStr, errCode := "success", ""
	if runErr != nil {
		statusStr, errCode = "failed", "AGENT_RUN_FAILED"
		if errors.Is(runErr, agent.ErrInterrupted) || ctx.Err() != nil {
			statusStr, errCode = "canceled", "CANCELED"
		}
	}
	var usageSum agent.UsageSummary
	if docRes != nil {
		usageSum = docRes.Usage
	}
	docIDCopy := latestDoc.ID
	o.recordAgentUsageObservational(
		dbCtx, &taskID, &docIDCopy, repo.ID, plan.slug, &plan.revID, "",
		runAttemptID, "incremental_refresh", modelRef.Label, usageSum, latencyMs, statusStr, errCode, operatorID,
	)

	// 标记未完成槽位状态（保留已完成槽位）
	for _, sl := range promptSlots {
		if docRes != nil {
			if _, ok := docRes.Slots[sl.SlotID]; ok {
				continue
			}
		}
		if st := slotTaskByID[sl.SlotID]; st != nil && st.Status != models.SlotTaskCompleted {
			nowT := time.Now()
			if statusStr == "canceled" {
				st.Status = models.SlotTaskCanceled
				if runErr != nil {
					st.ErrorMessage = runErr.Error()
				}
			} else {
				st.Status = models.SlotTaskFailed
				st.ErrorMessage = formatMissingSlotError(runErr, docRes, sl.SlotID)
			}
			st.FinishedAt = &nowT
			_ = o.taskRepo.UpdateSlotTask(dbCtx, st)
			if st.Status == models.SlotTaskFailed {
				o.EventHub().Publish(TaskEventVO{
					TaskID:         taskID,
					Type:           "slot_failed",
					SlotID:         sl.SlotID,
					CompletedSlots: int(completedCount.Load()),
					TotalSlots:     totalActive,
					Summary:        "槽位增量刷新失败：" + st.ErrorMessage,
					Timestamp:      nowT,
				})
			}
		}
	}

	if runErr != nil && statusStr == "canceled" {
		o.markTaskCanceled(dbCtx, taskID, models.TaskStatusGenerating)
		o.EventHub().Publish(TaskEventVO{TaskID: taskID, Type: "interrupted", Summary: "增量刷新已中断", Timestamp: time.Now()})
		return
	}
	if len(promptSlots) > 0 && (docRes == nil || len(docRes.Slots) == 0) {
		failCode := errCode
		failMsg := ""
		if runErr != nil {
			failMsg = runErr.Error()
		} else {
			failCode = "ALL_SLOTS_FAILED"
			failMsg = "所有待刷新章节槽位均未生成成功，请重试"
		}
		o.markTaskFailed(dbCtx, taskID, models.TaskStatusGenerating, failCode, failMsg)
		o.EventHub().Publish(TaskEventVO{TaskID: taskID, Type: "failed", Summary: failMsg, Timestamp: time.Now()})
		return
	}
	if runErr != nil && (docRes == nil || len(docRes.Slots) == 0) {
		o.markTaskFailed(dbCtx, taskID, models.TaskStatusGenerating, errCode, runErr.Error())
		o.EventHub().Publish(TaskEventVO{TaskID: taskID, Type: "failed", Summary: runErr.Error(), Timestamp: time.Now()})
		return
	}

	if err := o.taskRepo.TransitionTaskStatus(dbCtx, taskID, models.TaskStatusGenerating, models.TaskStatusVerifying, map[string]any{
		"progress_percent": 90,
	}); err != nil {
		return
	}
	o.EventHub().Publish(TaskEventVO{
		TaskID:         taskID,
		Type:           "step",
		CompletedSlots: int(completedCount.Load()),
		TotalSlots:     totalActive,
		Summary:        "增量刷新生成完成，正在执行四级证据校验与落盘...",
		Timestamp:      time.Now(),
	})

	generated := map[string]agent.SlotOutput{}
	if docRes != nil {
		generated = docRes.Slots
	}

	if _, pErr := o.persistAgentGeneratedDocument(
		dbCtx, taskID, repo, latestDoc.Subdirectory, latestDoc.RefName, snapID, commitSHA,
		viewDir, repoRoot, rm, moduleDigestsV2, plan, generated, refSnaps,
		models.RevSourceIncrementalRefresh, targetSet, driftedLockedSlots, operatorID,
	); pErr != nil {
		o.markTaskFailed(dbCtx, taskID, models.TaskStatusVerifying, "PERSIST_FAILED", pErr.Error())
		o.EventHub().Publish(TaskEventVO{TaskID: taskID, Type: "failed", Summary: pErr.Error(), Timestamp: time.Now()})
		return
	}

	if runErr != nil {
		o.markTaskFailed(dbCtx, taskID, models.TaskStatusVerifying, errCode, runErr.Error())
		o.EventHub().Publish(TaskEventVO{TaskID: taskID, Type: "failed", Summary: runErr.Error(), Timestamp: time.Now()})
		return
	}

	finNow := time.Now()
	_ = o.taskRepo.TransitionTaskStatus(dbCtx, taskID, models.TaskStatusVerifying, models.TaskStatusReady, map[string]any{
		"progress_percent": 100,
		"finished_at":      finNow,
	})
	o.EventHub().Publish(TaskEventVO{TaskID: taskID, Type: "succeeded", Summary: "增量刷新完成", Timestamp: finNow})
}

// executeSingleSlotRetryWithAgentRunner 经单常驻 OpenCode 执行单槽位独立重试，保留兄弟与锁定槽位并在全部通过时收敛失败主任务至 ready。
func (o *GenerationOrchestrator) executeSingleSlotRetryWithAgentRunner(
	ctx context.Context,
	task *models.GenTask,
	slotTaskID uint,
	operatorID uint,
) {
	dbCtx := context.Background()
	slotTask, err := o.taskRepo.GetSlotTask(dbCtx, task.ID, slotTaskID)
	if err != nil {
		return
	}
	if o.agentRunner == nil {
		o.failRetrySlot(dbCtx, slotTask, "OpenCode 运行时未初始化")
		return
	}

	repo, err := o.masterRepo.GetRepository(dbCtx, task.RepoID)
	if err != nil {
		o.failRetrySlot(dbCtx, slotTask, "查询仓库失败: "+err.Error())
		return
	}

	releaseRepoLease := o.leaseMgr.AcquireRepo(task.RepoID)
	defer releaseRepoLease()

	startAt := time.Now()
	slotTask.Status = models.SlotTaskRunning
	slotTask.StartedAt = &startAt
	_ = o.taskRepo.UpdateSlotTask(dbCtx, slotTask)
	o.EventHub().Publish(TaskEventVO{
		TaskID:    task.ID,
		Type:      "step",
		SlotID:    slotTask.SlotID,
		Summary:   "正在同步代码仓并准备单槽位只读工作区...",
		Timestamp: startAt,
	})

	repoRoot, viewDir, commitSHA, rm, cleanupView, prepErr := o.prepareAgentWorkspace(ctx, dbCtx, repo, task.Subdirectory, task.RefName)
	if cleanupView != nil {
		defer cleanupView()
	}
	if prepErr != nil {
		o.failRetrySlot(dbCtx, slotTask, "准备只读工作区失败: "+prepErr.Error())
		return
	}
	snapRec, snapErr := o.ensureLightweightSnapshot(dbCtx, repo.ID, task.Subdirectory, task.RefName, commitSHA, rm)
	if snapErr != nil {
		o.failRetrySlot(dbCtx, slotTask, "保存快照失败: "+snapErr.Error())
		return
	}

	dtRev, err := o.docTypeRepo.GetRevisionByID(dbCtx, slotTask.DocTypeRevisionID)
	if err != nil {
		o.failRetrySlot(dbCtx, slotTask, "加载 DocType 修订失败: "+err.Error())
		return
	}
	asset, err := o.loadDocTypeAssetFromRevision(dtRev, slotTask.DocTypeSlug)
	if err != nil {
		o.failRetrySlot(dbCtx, slotTask, err.Error())
		return
	}
	var targetSlot *doctype.SlotSpec
	for i := range asset.Meta.Slots {
		if asset.Meta.Slots[i].SlotID == slotTask.SlotID {
			targetSlot = &asset.Meta.Slots[i]
			break
		}
	}
	if targetSlot == nil {
		o.failRetrySlot(dbCtx, slotTask, "目标槽位不存在于当前 DocType 修订")
		return
	}

	modelRef, mErr := o.buildAgentModelRef(dbCtx, task.ModelOverride, asset.Meta.PreferredModel)
	if mErr != nil {
		o.failRetrySlot(dbCtx, slotTask, mErr.Error())
		return
	}

	refSnaps := o.resolveTaskRefDocSnapshots(task)
	wholeRepoRollup := o.isWholeRepoRollup(dbCtx, repo.ID, task.Subdirectory)
	var moduleDigestsV2 []verifier.ModuleDigestSpec
	var moduleDigestsCtx string
	if wholeRepoRollup {
		moduleDigestsV2, moduleDigestsCtx = o.buildWholeRepoModuleDigestsV2(dbCtx, repo.ID, task.RefName, asset.Meta)
	}

	plan := &docTypeExecPlan{
		slug:           slotTask.DocTypeSlug,
		asset:          asset,
		revID:          dtRev.ID,
		priorSections:  make(map[string]models.DocumentSectionSnapshot),
		priorEvAnchors: make(map[string][]models.EvidenceAnchor),
	}
	if exDoc, exErr := o.docRepo.GetByScope(dbCtx, repo.ID, task.Subdirectory, task.RefName, slotTask.DocTypeSlug); exErr == nil && exDoc != nil {
		plan.existingDoc = exDoc
		plan.reviewGuidance = o.buildReviewGuidanceMap(dbCtx, exDoc.ID)
		if exDoc.CurrentRevisionNo > 0 {
			if prevRev, prevEvs, pErr := o.docRepo.GetRevisionWithSections(dbCtx, exDoc.ID, exDoc.CurrentRevisionNo); pErr == nil && prevRev != nil {
				plan.priorCommitSHA = prevRev.CommitSHA
				plan.priorPreGenSessionID = prevRev.PreGenSessionID
				plan.priorIntentKind = prevRev.IntentKind
				plan.priorProposedItems = unmarshalVerifierProposedItems(prevRev.ProposedItemsJSON)
				plan.priorEvRows = prevEvs
				plan.priorOrdered = overlaySectionMetadata(unmarshalSectionSnapshots(prevRev.SectionsJSON), prevEvs)
				for _, sn := range plan.priorOrdered {
					plan.priorSections[sn.SlotID] = sn
				}
				for _, ev := range prevEvs {
					var anchors []models.EvidenceAnchor
					_ = json.Unmarshal(ev.EvidencesJSON, &anchors)
					plan.priorEvAnchors[ev.SlotID] = anchors
				}
			}
		}
	}

	effOwnership := targetSlot.Ownership
	priorMD := strings.TrimSpace(plan.priorSections[targetSlot.SlotID].Markdown)
	if priorOwn := strings.TrimSpace(plan.priorSections[targetSlot.SlotID].Ownership); priorOwn != "" {
		effOwnership = priorOwn
	}
	if effOwnership == models.OwnershipLocked && priorMD != "" {
		o.failRetrySlot(dbCtx, slotTask, "该章节已处于人工锁定状态且存在既有正文，禁止 AI 自动覆盖；如需重新生成，请先在工作台将该章节解锁为 auto/hybrid，或直接手工编辑")
		return
	}

	releaseOCSlot, semErr := o.acquireOpenCodeSlot(ctx)
	if semErr != nil {
		o.failRetrySlot(dbCtx, slotTask, "重试已取消")
		return
	}
	defer releaseOCSlot()

	runAttemptID := uuid.NewString()
	taskTimeout := time.Duration(config.AppConfig.OpenCode.EffectiveTimeoutSeconds()) * time.Second
	idleTimeout := time.Duration(config.AppConfig.OpenCode.EffectiveIdleTimeoutSeconds()) * time.Second

	retryRefDir, retryRefCtx := o.prepareAgentRefDocs(refSnaps)
	o.EventHub().Publish(TaskEventVO{
		TaskID:    task.ID,
		Type:      "step",
		SlotID:    targetSlot.SlotID,
		Summary:   fmt.Sprintf("工作区就绪，开始重试生成章节 %s", targetSlot.Title),
		Timestamp: time.Now(),
	})
	res, runErr := o.agentRunner.RunDocument(ctx, agent.DocGenRequest{
		RunAttemptID:           runAttemptID,
		WorkDir:                viewDir,
		RefDir:                 retryRefDir,
		Model:                  modelRef,
		DocTypeSlug:            plan.slug,
		DocTypeName:            asset.Meta.DisplayName,
		SystemPrompt:           asset.GenerationPromptMD,
		RepoMapSummary:         o.buildRepoMapSummaryText(rm),
		RefDocsContext:         retryRefCtx,
		ModuleDigestsContext:   moduleDigestsCtx,
		ReviewGuidance:         flattenReviewGuidance(plan.reviewGuidance),
		IntentKind:             models.NormalizeIntentKind(task.IntentKind),
		GenerationBriefContext: o.formatTaskBriefContext(task),
		Slots: []agent.SlotPromptSpec{{
			SlotID:                 targetSlot.SlotID,
			Title:                  targetSlot.Title,
			Ownership:              effOwnership,
			Required:               targetSlot.Required,
			MinChars:               targetSlot.MinChars,
			Instruction:            targetSlot.EffectiveInstruction(),
			AcceptanceCriteria:     append([]string(nil), targetSlot.AcceptanceCriteria...),
			FocusGlobs:             append([]string(nil), targetSlot.FocusGlobs...),
			ExistingMarkdown:       priorMD,
			AllowInitialLockedSeed: effOwnership == models.OwnershipLocked && priorMD == "",
		}},
		BatchSize:   1,
		TaskTimeout: taskTimeout,
		IdleTimeout: idleTimeout,
	}, func(ev agent.AgentEvent) {
		if ev.SlotID == "" {
			ev.SlotID = targetSlot.SlotID
		}
		o.EventHub().PublishFromAgentEvent(task.ID, 0, 1, ev)
	})

	if runErr != nil || res == nil {
		msg := "单槽位重试失败"
		if runErr != nil {
			msg = formatMissingSlotError(runErr, res, targetSlot.SlotID)
		}
		o.failRetrySlot(dbCtx, slotTask, msg)
		return
	}

	out, ok := res.Slots[targetSlot.SlotID]
	if !ok {
		o.failRetrySlot(dbCtx, slotTask, formatMissingSlotError(nil, res, targetSlot.SlotID))
		return
	}

	finT := time.Now()
	anchorsJSON, _ := json.Marshal(out.CitedAnchors)
	slotTask.Status = models.SlotTaskCompleted
	slotTask.OutputMarkdown = out.Markdown
	slotTask.CitedAnchorsJSON = datatypes.JSON(anchorsJSON)
	slotTask.ErrorMessage = ""
	slotTask.FinishedAt = &finT
	_ = o.taskRepo.UpdateSlotTask(dbCtx, slotTask)

	targetSet := map[string]bool{targetSlot.SlotID: true}
	docID, pErr := o.persistAgentGeneratedDocument(
		dbCtx, task.ID, repo, task.Subdirectory, task.RefName, snapRec.ID, commitSHA,
		viewDir, repoRoot, rm, moduleDigestsV2, plan, map[string]agent.SlotOutput{targetSlot.SlotID: out},
		refSnaps, models.RevSourceAIGenerate, targetSet, nil, operatorID,
	)
	if pErr != nil {
		o.failRetrySlot(dbCtx, slotTask, "落盘重试章节失败: "+pErr.Error())
		return
	}
	slotTask.DocumentID = &docID
	_ = o.taskRepo.UpdateSlotTask(dbCtx, slotTask)

	// 回填同一 DocType 兄弟槽位的 DocumentID，并若主任务此前因全败/部分失败置为 failed，则立即收敛为 ready（对齐原单槽位恢复契约）
	if _, allSlots, gErr := o.taskRepo.GetTaskWithSlots(dbCtx, task.ID); gErr == nil {
		for i := range allSlots {
			if allSlots[i].DocTypeSlug == plan.slug && (allSlots[i].DocumentID == nil || *allSlots[i].DocumentID == 0) {
				allSlots[i].DocumentID = &docID
				_ = o.taskRepo.UpdateSlotTask(dbCtx, &allSlots[i])
			}
		}
	}
	o.EventHub().Publish(TaskEventVO{
		TaskID:         task.ID,
		Type:           "slot_done",
		SlotID:         targetSlot.SlotID,
		CompletedSlots: 1,
		TotalSlots:     1,
		Summary:        fmt.Sprintf("重试成功：章节 %s 已生成并校验落盘", targetSlot.Title),
		Timestamp:      time.Now(),
	})
	if task.Status == models.TaskStatusFailed {
		doneAt := time.Now()
		_ = o.taskRepo.RecoverFailedTaskToReady(dbCtx, task.ID, map[string]any{
			"progress_percent": 100,
			"error_code":       "",
			"error_message":    "",
			"finished_at":      doneAt,
		})
		o.EventHub().Publish(TaskEventVO{
			TaskID:    task.ID,
			Type:      "succeeded",
			SlotID:    targetSlot.SlotID,
			Summary:   "单槽位重试完成，任务已恢复为就绪",
			Timestamp: doneAt,
		})
	}
}

func formatMissingSlotError(runErr error, docRes *agent.DocGenResult, slotID string) string {
	if runErr != nil {
		switch {
		case errors.Is(runErr, agent.ErrTaskTimeout):
			return "单次任务执行超时（达到时长硬上限）：" + runErr.Error()
		case errors.Is(runErr, agent.ErrIdleTimeout):
			return "模型长时间无响应（看门狗超时）：" + runErr.Error()
		case errors.Is(runErr, agent.ErrSecretBlocked):
			return "输出命中安全凭据保护门禁（Gate 4）被阻断：" + runErr.Error()
		case errors.Is(runErr, agent.ErrDuplicateSlotID):
			return "模型返回的 JSON 存在重复槽位键，解析被拒绝：" + runErr.Error()
		case errors.Is(runErr, agent.ErrRunnerUnavailable):
			return "OpenCode 运行时不可用：" + runErr.Error()
		default:
			return runErr.Error()
		}
	}
	if docRes != nil && strings.TrimSpace(docRes.StopReason) != "" {
		return strings.TrimSpace(docRes.StopReason)
	}
	return fmt.Sprintf("模型未返回槽位「%s」的有效 JSON 章节输出；可点击「重试槽位」单独重跑，若持续失败请切换模型或进入工作台手工补充", slotID)
}

func (o *GenerationOrchestrator) persistAgentGeneratedDocument(
	dbCtx context.Context,
	taskID uint,
	repo *commonModels.Repository,
	subdir string,
	refName string,
	snapID uint,
	commitSHA string,
	scopeRoot string,
	repoRoot string,
	rm *repomap.RepoMap,
	moduleDigestsV2 []verifier.ModuleDigestSpec,
	plan *docTypeExecPlan,
	generated map[string]agent.SlotOutput,
	refSnaps []models.TaskReferenceDocSnapshot,
	revSource string,
	refreshOnlySlots map[string]bool,
	driftedLockedSlots map[string]bool,
	operatorID uint,
) (uint, error) {
	priorRefCitsBySlot := make(map[string][]models.RefDocCitation)
	for _, ev := range plan.priorEvRows {
		var cits []models.RefDocCitation
		if err := json.Unmarshal(ev.RefCitationsJSON, &cits); err == nil && len(cits) > 0 {
			priorRefCitsBySlot[ev.SlotID] = cits
		}
	}

	verifySections := make([]verifier.SectionInput, 0, len(plan.asset.Meta.Slots))
	secSnaps := make([]models.DocumentSectionSnapshot, 0, len(plan.asset.Meta.Slots))
	preservedSlots := make(map[string]bool)

	for idx, sl := range plan.asset.Meta.Slots {
		prior, hasPrior := plan.priorSections[sl.SlotID]
		effOwnership := sl.Ownership
		if hasPrior && prior.Ownership != "" {
			effOwnership = prior.Ownership
		}
		md := ""
		var cands []verifier.CitedAnchorCandidate
		keepPrior := false
		if effOwnership == models.OwnershipLocked && hasPrior && strings.TrimSpace(prior.Markdown) != "" {
			keepPrior = true
		} else if len(refreshOnlySlots) > 0 && !refreshOnlySlots[sl.SlotID] && hasPrior {
			keepPrior = true
		}

		if keepPrior {
			preservedSlots[sl.SlotID] = true
			md = prior.Markdown
			for _, pa := range plan.priorEvAnchors[sl.SlotID] {
				cands = append(cands, verifier.CitedAnchorCandidate{
					Scope:      pa.Scope,
					FilePath:   pa.FilePath,
					SymbolKind: pa.SymbolKind,
					FQSymbol:   pa.FQSymbol,
					LineStart:  pa.LineStart,
					LineEnd:    pa.LineEnd,
				})
			}
		} else if out, ok := generated[sl.SlotID]; ok {
			md = out.Markdown
			cands = out.CitedAnchors
		} else if hasPrior {
			preservedSlots[sl.SlotID] = true
			md = prior.Markdown
		}

		verifySections = append(verifySections, verifier.SectionInput{
			SlotID:       sl.SlotID,
			Title:        sl.Title,
			Markdown:     md,
			CitedAnchors: cands,
		})
		sum := sha256.Sum256([]byte(md))
		needsReview := prior.NeedsDriftReview
		if driftedLockedSlots != nil && driftedLockedSlots[sl.SlotID] {
			needsReview = true
		}
		secSnaps = append(secSnaps, models.DocumentSectionSnapshot{
			SlotID:           sl.SlotID,
			SectionOrder:     idx + 1,
			Title:            sl.Title,
			Ownership:        effOwnership,
			Markdown:         md,
			ContentSHA256:    hex.EncodeToString(sum[:]),
			NeedsDriftReview: needsReview,
		})
	}

	activeRefSpecs := toVerifierRefDocSpecs(refSnaps)
	var historicalRefSpecs []verifier.RefDocSpec
	if plan.existingDoc != nil && len(plan.priorEvRows) > 0 {
		historicalRefSpecs = extractHistoricalRefDocSpecs(plan.priorEvRows)
	}

	var (
		revPreGenID      = plan.priorPreGenSessionID
		revIntentKind    = models.NormalizeIntentKind(plan.priorIntentKind)
		revProposedItems = plan.priorProposedItems
	)
	if taskRow, _, tErr := o.taskRepo.GetTaskWithSlots(dbCtx, taskID); tErr == nil && taskRow != nil {
		if taskRow.PreGenSessionID != nil && *taskRow.PreGenSessionID > 0 {
			revPreGenID = taskRow.PreGenSessionID
		}
		if strings.TrimSpace(taskRow.IntentKind) != "" {
			revIntentKind = models.NormalizeIntentKind(taskRow.IntentKind)
		}
		if extracted := extractProposedItemsFromBriefJSON(taskRow.GenerationBriefJSON); len(extracted) > 0 {
			revProposedItems = extracted
		}
	}
	if revIntentKind == models.IntentKindReverseFocus && plan.asset != nil && strings.TrimSpace(plan.asset.Meta.DefaultIntentKind) == models.IntentKindFeatureDesign && plan.priorIntentKind == "" {
		revIntentKind = models.IntentKindFeatureDesign
	}

	vRes := o.verifier.Verify(verifier.VerifyInput{
		CommitSHA:         commitSHA,
		RepoMap:           rm,
		ScopeRoot:         scopeRoot,
		RepoRoot:          repoRoot,
		ModuleDigestsV2:   moduleDigestsV2,
		ActiveRefDocs:     activeRefSpecs,
		HistoricalRefDocs: historicalRefSpecs,
		IntentKind:        revIntentKind,
		ProposedItems:     revProposedItems,
		Slots:             plan.asset.Meta.Slots,
		Policy:            plan.asset.Meta.VerifyPolicy,
		Sections:          verifySections,
	})

	fullMD := assembleDocumentMarkdown(plan.asset.TemplateMD, secSnaps)
	sectionsJSON, _ := json.Marshal(secSnaps)
	reportJSON, _ := json.Marshal(vRes.Report)

	title := fmt.Sprintf("%s - %s", repo.Name, plan.asset.Meta.DisplayName)
	if subdir != "" {
		title = fmt.Sprintf("%s/%s - %s", repo.Name, subdir, plan.asset.Meta.DisplayName)
	}

	doc, err := o.docRepo.GetOrCreateDocument(dbCtx, &models.Document{
		RepoID:            repo.ID,
		Subdirectory:      subdir,
		RefName:           refName,
		DocTypeSlug:       plan.slug,
		DocTypeRevisionID: plan.revID,
		Title:             title,
		Status:            models.DocStatusDraft,
	})
	if err != nil {
		return 0, err
	}

	changeSummary := "OpenCode Agent-First 生成"
	if revSource == models.RevSourceIncrementalRefresh {
		changeSummary = "OpenCode 章节级增量刷新"
	}

	proposedItemsJSON := datatypes.JSON("[]")
	if len(revProposedItems) > 0 {
		if b, mErr := json.Marshal(revProposedItems); mErr == nil {
			proposedItemsJSON = datatypes.JSON(b)
		}
	}

	rev := &models.DocumentRevision{
		DocumentID:         doc.ID,
		SnapshotID:         snapID,
		CommitSHA:          commitSHA,
		DocTypeRevisionID:  plan.revID,
		Source:             revSource,
		SourceRefID:        &taskID,
		PreGenSessionID:    revPreGenID,
		IntentKind:         revIntentKind,
		ProposedItemsJSON:  proposedItemsJSON,
		ChangeSummary:      changeSummary,
		SectionsJSON:       datatypes.JSON(sectionsJSON),
		FullMarkdown:       fullMD,
		VerifierPassed:     vRes.Report.Passed,
		CanApprove:         vRes.Report.CanApprove,
		SlotCoverageRate:   vRes.Report.SlotCoverageRate,
		VerifierReportJSON: datatypes.JSON(reportJSON),
		CreatedBy:          operatorID,
	}

	evRows := make([]models.SectionEvidence, 0, len(secSnaps))
	for _, sn := range secSnaps {
		var anchors []models.EvidenceAnchor
		if preservedSlots[sn.SlotID] && len(plan.priorEvAnchors[sn.SlotID]) > 0 {
			anchors = plan.priorEvAnchors[sn.SlotID]
		} else {
			anchors = convertVerifierAnchorsV2(vRes.SectionEvidences[sn.SlotID])
		}
		evJSON, _ := json.Marshal(anchors)

		var refCits []models.RefDocCitation
		if preservedSlots[sn.SlotID] && len(priorRefCitsBySlot[sn.SlotID]) > 0 {
			refCits = priorRefCitsBySlot[sn.SlotID]
		} else {
			refCits = convertVerifierRefCitations(vRes.SectionRefCitations[sn.SlotID])
		}
		refCitJSON, _ := json.Marshal(refCits)
		sumJSON, _ := json.Marshal(vRes.SectionSummaries[sn.SlotID])
		evRows = append(evRows, models.SectionEvidence{
			DocumentID:          doc.ID,
			SlotID:              sn.SlotID,
			SectionOrder:        sn.SectionOrder,
			Title:               sn.Title,
			Ownership:           sn.Ownership,
			IsOrphan:            sn.IsOrphan,
			ManuallyEdited:      sn.ManuallyEdited,
			NeedsDriftReview:    sn.NeedsDriftReview,
			ContentSHA256:       sn.ContentSHA256,
			VerifierSummaryJSON: datatypes.JSON(sumJSON),
			EvidencesJSON:       datatypes.JSON(evJSON),
			RefCitationsJSON:    datatypes.JSON(refCitJSON),
		})
	}

	if err := o.docRepo.AppendRevisionWithOptimisticLock(dbCtx, doc, doc.CurrentRevisionNo, rev, evRows); err != nil {
		return 0, err
	}

	if o.govRepo != nil {
		_ = o.govRepo.RecordQualityMetric(dbCtx, &models.QualityMetric{
			RepoID:            repo.ID,
			DocumentID:        doc.ID,
			DocTypeSlug:       plan.slug,
			DocTypeRevisionID: plan.revID,
			MetricEvent:       models.MetricEventAIDraftVerified,
			SlotCoverageRate:  vRes.Report.SlotCoverageRate,
			VerifierBlocked:   !vRes.Report.CanApprove || vRes.Report.BlockerCount > 0,
		})
	}

	return doc.ID, nil
}

func convertVerifierAnchorsV2(in []verifier.EvidenceAnchor) []models.EvidenceAnchor {
	if len(in) == 0 {
		return []models.EvidenceAnchor{}
	}
	out := make([]models.EvidenceAnchor, 0, len(in))
	for _, a := range in {
		out = append(out, models.EvidenceAnchor{
			AnchorID:           a.AnchorID,
			AnchorKey:          a.AnchorKey,
			Scope:              a.Scope,
			FilePath:           a.FilePath,
			SymbolKind:         a.SymbolKind,
			FQSymbol:           a.FQSymbol,
			CommitSHA:          a.CommitSHA,
			ContentFingerprint: a.ContentFingerprint,
			LineStart:          a.LineStart,
			LineEnd:            a.LineEnd,
			EvidenceLevel:      a.EvidenceLevel,
			SnippetHash:        a.SnippetHash,
			SnippetHashAlgo:    a.SnippetHashAlgo,
			Confidence:         a.Confidence,
			Reason:             a.Reason,
		})
	}
	return out
}

func convertVerifierRefCitations(in []verifier.RefDocCitation) []models.RefDocCitation {
	if len(in) == 0 {
		return []models.RefDocCitation{}
	}
	out := make([]models.RefDocCitation, 0, len(in))
	for _, c := range in {
		out = append(out, models.RefDocCitation{
			CitationKey:  c.CitationKey,
			DocID:        c.DocID,
			VersionNo:    c.VersionNo,
			SectionID:    c.SectionID,
			SectionTitle: c.SectionTitle,
			DocTitle:     c.DocTitle,
			ScopeLevel:   c.ScopeLevel,
			Stale:        c.Stale,
		})
	}
	return out
}

func (o *GenerationOrchestrator) ensureLightweightSnapshot(
	dbCtx context.Context,
	repoID uint,
	subdir string,
	refName string,
	commitSHA string,
	rm *repomap.RepoMap,
) (*models.RepoSnapshot, error) {
	if existing, err := o.snapSvc.snapRepo.FindByKey(dbCtx, repoID, subdir, refName, commitSHA, "2.0"); err == nil && existing != nil {
		_ = o.snapSvc.snapRepo.TouchSnapshotAccessed(dbCtx, existing.ID, time.Now())
		return existing, nil
	}
	stats := models.SnapshotStats{
		LanguageBytes:      make(map[string]int64),
		LanguageFiles:      make(map[string]int),
		NoiseSkippedByRule: make(map[string]int),
	}
	totalFiles, skippedFiles, totalLOC := 0, 0, 0
	if rm != nil {
		totalFiles = rm.TotalFiles
		skippedFiles = rm.SkippedFiles
		totalLOC = rm.TotalLOC
		stats.ParseDiagnostics = len(rm.ParseDiagnostics)
		for lang, ls := range rm.LanguageStats {
			stats.LanguageBytes[lang] = ls.Bytes
			stats.LanguageFiles[lang] = ls.Files
		}
		for k, v := range rm.SkippedNoiseSummary {
			stats.NoiseSkippedByRule[k] = v
		}
	}
	statsJSON, _ := json.Marshal(stats)
	snap := &models.RepoSnapshot{
		RepoID:          repoID,
		Subdirectory:    subdir,
		RefName:         refName,
		CommitSHA:       commitSHA,
		IRSchemaVersion: "2.0",
		Status:          "ready",
		EffectiveFiles:  totalFiles,
		SkippedFiles:    skippedFiles,
		TotalLOC:        totalLOC,
		StatsJSON:       datatypes.JSON(statsJSON),
		LastAccessedAt:  time.Now(),
	}
	if err := o.snapSvc.snapRepo.UpsertSnapshot(dbCtx, snap); err != nil {
		return nil, err
	}
	return snap, nil
}

func (o *GenerationOrchestrator) buildWholeRepoModuleDigestsV2(
	dbCtx context.Context,
	repoID uint,
	refName string,
	meta doctype.Meta,
) ([]verifier.ModuleDigestSpec, string) {
	if o.moduleRepo == nil || o.docRepo == nil {
		return nil, ""
	}
	mods, err := o.moduleRepo.ListModulesByRepo(dbCtx, repoID)
	if err != nil || len(mods) == 0 {
		return nil, ""
	}
	targetSlug := meta.Name
	targetSlot := ""
	maxChars := 600
	if meta.ModuleDigestSource != nil {
		if meta.ModuleDigestSource.DocTypeSlug != "" {
			targetSlug = meta.ModuleDigestSource.DocTypeSlug
		}
		targetSlot = meta.ModuleDigestSource.SlotID
		if meta.ModuleDigestSource.MaxChars > 0 {
			maxChars = meta.ModuleDigestSource.MaxChars
		}
	}

	var specs []verifier.ModuleDigestSpec
	var sb strings.Builder
	for _, m := range mods {
		if m.Status != models.ModuleStatusActive {
			continue
		}
		doc, dErr := o.docRepo.GetByScope(dbCtx, repoID, m.Subdirectory, refName, targetSlug)
		if dErr != nil || doc == nil || doc.CurrentRevisionNo <= 0 {
			continue
		}
		revNo := doc.CurrentRevisionNo
		source := "draft"
		if doc.Status == models.DocStatusApproved && doc.PublishedRevisionID != nil {
			source = "approved"
		}
		rev, _, rErr := o.docRepo.GetRevisionWithSections(dbCtx, doc.ID, revNo)
		if rErr != nil || rev == nil {
			continue
		}
		sections := unmarshalSectionSnapshots(rev.SectionsJSON)
		var picked *models.DocumentSectionSnapshot
		for i := range sections {
			if targetSlot == "" || sections[i].SlotID == targetSlot {
				picked = &sections[i]
				break
			}
		}
		if picked == nil {
			continue
		}
		digest := truncateRunes(strings.TrimSpace(picked.Markdown), maxChars)
		specs = append(specs, verifier.ModuleDigestSpec{
			Subdirectory:  m.Subdirectory,
			DocTypeSlug:   targetSlug,
			SlotID:        picked.SlotID,
			Source:        source,
			ContentSHA256: picked.ContentSHA256,
		})
		fmt.Fprintf(&sb, "### 模块 `%s` (%s)\n%s\n\n", m.Subdirectory, source, digest)
	}
	return specs, sb.String()
}

func (o *GenerationOrchestrator) prepareAgentRefDocs(snaps []models.TaskReferenceDocSnapshot) (string, string) {
	if len(snaps) == 0 {
		return "", ""
	}
	var (
		refDir        string
		exportedPaths map[uint]string
	)
	if o.refDocSvc != nil {
		dir, paths, err := o.refDocSvc.ExportReadOnlyRefView(snaps)
		if err != nil {
			log.Printf("[%s] 导出只读参考文档视图失败（降级为元数据提示）: %v", config.ServiceName, err)
		} else {
			refDir = dir
			exportedPaths = paths
		}
	}
	return refDir, buildAgentRefDocsContext(snaps, refDir, exportedPaths)
}

func flattenReviewGuidance(m map[string][]string) string {
	if len(m) == 0 {
		return ""
	}
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var sb strings.Builder
	for _, k := range keys {
		for _, item := range m[k] {
			if strings.TrimSpace(item) != "" {
				fmt.Fprintf(&sb, "- [%s] %s\n", k, strings.TrimSpace(item))
			}
		}
	}
	return sb.String()
}

func assembleDocumentMarkdown(templateMD string, sections []models.DocumentSectionSnapshot) string {
	out := templateMD
	for _, sn := range sections {
		marker := fmt.Sprintf("<!-- slot:%s -->", sn.SlotID)
		if strings.Contains(out, marker) {
			out = strings.Replace(out, marker, strings.TrimSpace(sn.Markdown), 1)
		} else if strings.TrimSpace(sn.Markdown) != "" {
			out = strings.TrimRight(out, "\n") + "\n\n## " + sn.Title + "\n\n" + strings.TrimSpace(sn.Markdown) + "\n"
		}
	}
	return out
}

func toVerifierRefDocSpecs(snaps []models.TaskReferenceDocSnapshot) []verifier.RefDocSpec {
	return snapshotsToVerifierSpecs(snaps)
}

func extractHistoricalRefDocSpecs(evRows []models.SectionEvidence) []verifier.RefDocSpec {
	seen := make(map[string]bool)
	var out []verifier.RefDocSpec
	for _, row := range evRows {
		var cits []models.RefDocCitation
		if err := json.Unmarshal(row.RefCitationsJSON, &cits); err != nil {
			continue
		}
		for _, c := range cits {
			key := fmt.Sprintf("%d@%d", c.DocID, c.VersionNo)
			if seen[key] {
				continue
			}
			seen[key] = true
			out = append(out, verifier.RefDocSpec{
				DocID:      c.DocID,
				Title:      c.DocTitle,
				VersionNo:  c.VersionNo,
				ScopeLevel: c.ScopeLevel,
			})
		}
	}
	return out
}

// ComputeRefDocsDigest 计算当前生效参考文档集合与版本号的确定性聚合哈希（供 Chat Session 接力与无感重建判定）。
func ComputeRefDocsDigest(snaps []models.TaskReferenceDocSnapshot) string {
	if len(snaps) == 0 {
		return ""
	}
	parts := make([]string, 0, len(snaps))
	for _, s := range snaps {
		parts = append(parts, fmt.Sprintf("%d@v%d:%s", s.DocID, s.VersionNo, s.ContentSHA256))
	}
	sort.Strings(parts)
	sum := sha256.Sum256([]byte(strings.Join(parts, "|")))
	return hex.EncodeToString(sum[:])[:16]
}

// unmarshalVerifierProposedItems 解析修订或蓝图中固化的拟新增契约清单（ADR-16 Wave 3）。
func unmarshalVerifierProposedItems(raw datatypes.JSON) []verifier.ProposedItemSpec {
	if len(raw) <= 2 {
		return nil
	}
	var items []verifier.ProposedItemSpec
	if err := json.Unmarshal(raw, &items); err != nil || len(items) == 0 {
		return nil
	}
	out := make([]verifier.ProposedItemSpec, 0, len(items))
	for _, it := range items {
		it.FilePath = strings.TrimSpace(it.FilePath)
		it.SymbolKind = strings.TrimSpace(it.SymbolKind)
		it.FQSymbol = strings.TrimSpace(it.FQSymbol)
		it.Note = strings.TrimSpace(it.Note)
		if it.FilePath == "" && it.FQSymbol == "" {
			continue
		}
		out = append(out, it)
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// extractProposedItemsFromBriefJSON 从 GenTask.GenerationBriefJSON（支持 FrozenBlueprint 或直接数组载荷）提取拟新增契约清单。
func extractProposedItemsFromBriefJSON(raw datatypes.JSON) []verifier.ProposedItemSpec {
	if len(raw) <= 2 {
		return nil
	}
	var obj struct {
		ProposedItems []verifier.ProposedItemSpec `json:"proposed_items"`
	}
	if err := json.Unmarshal(raw, &obj); err != nil || len(obj.ProposedItems) == 0 {
		return nil
	}
	out := make([]verifier.ProposedItemSpec, 0, len(obj.ProposedItems))
	for _, it := range obj.ProposedItems {
		it.FilePath = strings.TrimSpace(it.FilePath)
		it.SymbolKind = strings.TrimSpace(it.SymbolKind)
		it.FQSymbol = strings.TrimSpace(it.FQSymbol)
		it.Note = strings.TrimSpace(it.Note)
		if it.FilePath == "" && it.FQSymbol == "" {
			continue
		}
		out = append(out, it)
	}
	if len(out) == 0 {
		return nil
	}
	return out
}
