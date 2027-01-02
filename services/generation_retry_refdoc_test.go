package services_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"code-archdoc/internal/testutil"
	"code-archdoc/models"
	"code-archdoc/pkg/agent"
	"code-archdoc/pkg/doctype"
	"code-archdoc/pkg/verifier"
	"code-archdoc/services"
	"code-common/backend/gitsync"
	commonModels "code-common/backend/models"

	"gorm.io/datatypes"
)

type retryStaticGitSyncer struct {
	dir string
	sha string
}

func (g retryStaticGitSyncer) Sync(_ context.Context, opts gitsync.SyncOptions) (*gitsync.SyncResult, error) {
	return &gitsync.SyncResult{
		LocalPath:      g.dir,
		ResolvedBranch: opts.Branch,
		CommitSHA:      g.sha,
	}, nil
}

type pollerTestAgentRunner struct {
	runDocFn   func(ctx context.Context, req agent.DocGenRequest, onEvent agent.EventHandler) (*agent.DocGenResult, error)
	chatTurnFn func(ctx context.Context, req agent.ChatTurnRequest, onEvent agent.EventHandler) (*agent.ChatTurnResult, error)
}

func (r *pollerTestAgentRunner) Name() string { return "opencode" }
func (r *pollerTestAgentRunner) HealthCheck(_ context.Context) agent.HealthStatus {
	return agent.HealthStatus{Available: true, RunnerName: "opencode", Version: "2.6.7", InstanceGen: 1}
}
func (r *pollerTestAgentRunner) RunDocument(ctx context.Context, req agent.DocGenRequest, onEvent agent.EventHandler) (*agent.DocGenResult, error) {
	if r.runDocFn != nil {
		return r.runDocFn(ctx, req, onEvent)
	}
	return &agent.DocGenResult{SessionID: "ses-stub", InstanceGen: 1, Slots: map[string]agent.SlotOutput{}}, nil
}
func (r *pollerTestAgentRunner) ContinueSession(_ context.Context, req agent.ContinueRequest, _ agent.EventHandler) (*agent.DocGenResult, error) {
	return &agent.DocGenResult{SessionID: req.SessionID, InstanceGen: req.InstanceGen, Slots: map[string]agent.SlotOutput{}}, nil
}
func (r *pollerTestAgentRunner) SendChatTurn(ctx context.Context, req agent.ChatTurnRequest, onEvent agent.EventHandler) (*agent.ChatTurnResult, error) {
	if r.chatTurnFn != nil {
		return r.chatTurnFn(ctx, req, onEvent)
	}
	return &agent.ChatTurnResult{SessionID: "ses-chat", InstanceGen: 1, PromptMsgID: "msg-1", AnswerText: "ok"}, nil
}
func (r *pollerTestAgentRunner) Interrupt(_ context.Context, _ string) error       { return nil }
func (r *pollerTestAgentRunner) ProbeSession(_ context.Context, _, _ string) error { return nil }
func (r *pollerTestAgentRunner) DeleteSession(_ context.Context, _ string) error   { return nil }

func TestSlotRetryVersionLockAndUnboundManualChatPreserve_T_ADR10_12(t *testing.T) {
	ctx := context.Background()
	db := testutil.SetupArchdocDB(t)

	var mu sync.Mutex
	var capturedRefContexts []string
	var capturedRefDirs []string

	dept := models.Department{Name: "重试锁定验证部"}
	_ = db.Create(&dept).Error
	owner := commonModels.User{
		Username:     "retry_owner",
		Name:         "负责人",
		Email:        "retry@example.com",
		DepartmentID: &dept.ID,
		Roles:        datatypes.JSON(`["user"]`),
		IsActive:     true,
	}
	_ = db.Create(&owner).Error

	wd, _ := os.Getwd()
	fixtureDir := filepath.Clean(filepath.Join(wd, "..", "testdata", "golden", "fixtures", "cpp_order_service"))
	repo := commonModels.Repository{
		Name:         "retry-order-svc",
		URL:          "git@git.internal:core/retry-order-svc.git",
		Branch:       "master",
		DepartmentID: &dept.ID,
		OwnerID:      owner.ID,
		IsActive:     true,
	}
	_ = db.Create(&repo).Error

	tmpDir := t.TempDir()
	reg, _ := doctype.NewRegistry(filepath.Join(tmpDir, "doc_types"))

	masterStore := models.NewSharedMasterStore(db)
	dtStore := models.NewDocTypeStore(db)
	docStore := models.NewDocumentStore(db)
	snapStore := models.NewSnapshotStore(db)
	taskStore := models.NewTaskStore(db)
	driftStore := models.NewDriftStore(db)
	govStore := models.NewGovernanceStore(db)
	moduleStore := models.NewModuleStore(db)
	chatStore := models.NewChatStore(db)
	reviewStore := models.NewReviewCommentStore(db)
	refDocStore := models.NewReferenceDocStore(db)

	_ = db.Create(&models.LLMConfig{
		Name:           "Retry-Model",
		BaseURL:        "http://127.0.0.1:18080/v1",
		ModelName:      "mock-retry",
		APIKey:         "dummy-retry-key",
		APIKeyMasked:   "dum***key",
		TimeoutSeconds: 15,
		IsActive:       true,
		IsDefault:      true,
	}).Error

	rbacSvc := services.NewRBACService(masterStore)
	refDocSvc, err := services.NewRefDocService(refDocStore, masterStore, rbacSvc, filepath.Join(tmpDir, "ref_docs"), 524288)
	if err != nil {
		t.Fatal(err)
	}
	dtSvc := services.NewDocTypeService(reg, dtStore)
	if _, err := dtSvc.SeedAndSyncAll(ctx); err != nil {
		t.Fatal(err)
	}
	snapSvc := services.NewSnapshotService(snapStore, retryStaticGitSyncer{dir: fixtureDir, sha: "c1c2c3d4e5f6a7b8c9d0a1b2c3d4e5f6a7b8c9d0"}, filepath.Join(tmpDir, "sandbox"), 1048576)

	var refDocID uint
	runner := &pollerTestAgentRunner{
		runDocFn: func(_ context.Context, req agent.DocGenRequest, _ agent.EventHandler) (*agent.DocGenResult, error) {
			mu.Lock()
			capturedRefContexts = append(capturedRefContexts, req.RefDocsContext)
			capturedRefDirs = append(capturedRefDirs, req.RefDir)
			mu.Unlock()
			slots := map[string]agent.SlotOutput{}
			for _, sl := range req.Slots {
				slots[sl.SlotID] = agent.SlotOutput{
					SlotID:   sl.SlotID,
					Markdown: "重试补齐后的架构内容，严格依据冻结的参考文档版本约束模块边界与接口规范。",
					CitedAnchors: []verifier.CitedAnchorCandidate{{
						Scope: "ref_doc", FilePath: "ref_doc:1", FQSymbol: "sec-1", SymbolKind: "ref_doc",
					}},
				}
			}
			return &agent.DocGenResult{SessionID: "ses-retry", InstanceGen: 1, Slots: slots}, nil
		},
		chatTurnFn: func(_ context.Context, req agent.ChatTurnRequest, _ agent.EventHandler) (*agent.ChatTurnResult, error) {
			_ = refDocID
			return &agent.ChatTurnResult{
				SessionID:   "ses-chat-retry",
				InstanceGen: 1,
				PromptMsgID: "msg-chat-1",
				AnswerText:  "Chat 精修保存成功，更新章节边界描述。",
			}, nil
		},
	}

	genSvc := services.NewGenerationOrchestrator(
		masterStore, dtStore, dtSvc, snapSvc, taskStore, docStore, govStore, 2,
	).WithModuleGovernance(moduleStore, nil, rbacSvc).
		WithRefDocService(refDocSvc).
		WithAgentRunner(runner, 2)
	revSvc := services.NewRevisionService(docStore, dtStore, masterStore, driftStore, snapSvc).
		WithReviewHooks(chatStore, reviewStore).
		WithRefDocService(refDocSvc)
	chatSvc := services.NewChatService(chatStore, docStore, dtStore, dtSvc, govStore, revSvc, snapSvc, nil, nil).
		WithReviewCommentRepo(reviewStore).
		WithModuleContext(moduleStore, masterStore).
		WithRefDocService(refDocSvc).
		WithAgentRunner(runner)
	t.Cleanup(func() { genSvc.WaitAll() })

	// 1. 创建参考文档 v1 并绑定到 repo
	refDetail, _, err := refDocSvc.CreateRefDoc(ctx, services.CreateRefDocRequest{
		Title:     "订单演进规范",
		DocKind:   models.RefDocKindArchDesign,
		ContentMD: "# 演进背景 {#sec-1}\n\nREFDOC_V1_MARKER 严禁越级调用。",
		InitialBinding: services.RefDocBindingInput{
			ScopeLevel: models.RefDocScopeRepo,
			RepoID:     &repo.ID,
		},
	}, &owner)
	if err != nil {
		t.Fatalf("CreateRefDoc 失败: %v", err)
	}
	refDocID = refDetail.ID

	// 2. 准备快照与带失败槽位的已入库任务（ReferenceDocSnapshotJSON 冻结 v1）
	snapReady, err := snapSvc.EnsureSnapshot(ctx, &repo, "", "master")
	if err != nil {
		t.Fatalf("EnsureSnapshot 失败: %v", err)
	}
	_, dtRev, _ := dtStore.GetBySlug(ctx, "system-architecture")
	eff, err := refDocSvc.ResolveEffectiveRefDocs(ctx, services.ResolveEffectiveRefDocsRequest{
		RepoID:      &repo.ID,
		DocTypeSlug: "system-architecture",
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	snapBytes, _ := json.Marshal(eff.Snapshots)
	task := &models.GenTask{
		RepoID:                   repo.ID,
		Subdirectory:             "",
		RefName:                  "master",
		SnapshotID:               &snapReady.Snapshot.ID,
		TaskKind:                 models.TaskKindGenerate,
		Engine:                   models.EngineOpenCode,
		Priority:                 models.TaskPriorityInteractive,
		DocTypesJSON:             datatypes.JSON(`["system-architecture"]`),
		ReferenceDocSnapshotJSON: datatypes.JSON(snapBytes),
		Status:                   models.TaskStatusFailed,
		ErrorCode:                "PARTIAL_FAILED",
		TriggeredBy:              owner.ID,
	}
	if err := taskStore.CreateTask(ctx, task); err != nil {
		t.Fatal(err)
	}
	slotRow := models.GenSlotTask{
		TaskID:            task.ID,
		DocTypeSlug:       "system-architecture",
		DocTypeRevisionID: dtRev.ID,
		SlotID:            "overview_boundaries",
		Status:            models.SlotTaskFailed,
		ErrorMessage:      "timeout",
	}
	if err := taskStore.CreateSlotTasks(ctx, []models.GenSlotTask{slotRow}); err != nil {
		t.Fatal(err)
	}
	_, slots, _ := taskStore.GetTaskWithSlots(ctx, task.ID)
	failedSlotID := slots[0].ID

	// 3. 在重试前将参考文档升级为 v2
	_, _, _, err = refDocSvc.UpdateRefDoc(ctx, refDetail.ID, services.UpdateRefDocRequest{
		ExpectedVersion: 1,
		ContentMD:       ptrStr("# 演进背景 {#sec-1}\n\nREFDOC_V2_MARKER 最新规范内容。"),
	}, &owner)
	if err != nil {
		t.Fatalf("UpdateRefDoc v2 失败: %v", err)
	}

	// 4. 调用 RetrySlotTask -> 严格锁死 v1，不读 v2
	if _, err := genSvc.RetrySlotTask(ctx, task.ID, failedSlotID, owner.ID); err != nil {
		t.Fatalf("RetrySlotTask 失败: %v", err)
	}
	genSvc.WaitAll()

	mu.Lock()
	allRefCtx := strings.Join(capturedRefContexts, "\n---\n")
	refDirs := append([]string(nil), capturedRefDirs...)
	mu.Unlock()
	if !strings.Contains(allRefCtx, "@v1]") {
		t.Fatalf("单槽位重试必须锁定任务冻结的 v1 参考文档快照，实际 RefDocsContext:\n%s", allRefCtx)
	}
	if strings.Contains(allRefCtx, "@v2]") || strings.Contains(allRefCtx, "REFDOC_V2_MARKER") {
		t.Fatalf("单槽位重试严禁越界读取 v2:\n%s", allRefCtx)
	}
	if len(refDirs) == 0 || strings.TrimSpace(refDirs[0]) == "" {
		t.Fatalf("单槽位重试必须向 OpenCode 传入只读 RefDir，实际: %+v", refDirs)
	}
	if _, err := os.Stat(filepath.Join(refDirs[0], "INDEX.md")); err != nil {
		t.Fatalf("导出的只读 RefDir 应包含 INDEX.md: %v", err)
	}
	var sawV1, sawV2 bool
	_ = filepath.WalkDir(refDirs[0], func(p string, d os.DirEntry, wErr error) error {
		if wErr != nil || d.IsDir() {
			return nil
		}
		if b, rErr := os.ReadFile(p); rErr == nil {
			txt := string(b)
			if strings.Contains(txt, "REFDOC_V1_MARKER") {
				sawV1 = true
			}
			if strings.Contains(txt, "REFDOC_V2_MARKER") {
				sawV2 = true
			}
		}
		return nil
	})
	if !sawV1 || sawV2 {
		t.Fatalf("RefDir 必须仅包含冻结的 v1 正文（sawV1=%v sawV2=%v dir=%s）", sawV1, sawV2, refDirs[0])
	}
	reloadedTask, _, _ := taskStore.GetTaskWithSlots(ctx, task.ID)
	if strings.Contains(string(reloadedTask.ReferenceDocSnapshotJSON), `"version_no":2`) {
		t.Fatalf("RetrySlotTask 不得篡改任务 ReferenceDocSnapshotJSON: %s", string(reloadedTask.ReferenceDocSnapshotJSON))
	}

	genDoc, err := docStore.GetByScope(ctx, repo.ID, "", "master", "system-architecture")
	if err != nil {
		t.Fatalf("重试补齐后未创建文档: %v", err)
	}
	_, rev1Evs, _ := docStore.GetRevisionWithSections(ctx, genDoc.ID, genDoc.CurrentRevisionNo)
	foundSysRef := false
	for _, ev := range rev1Evs {
		if ev.SlotID != "overview_boundaries" {
			continue
		}
		var cits []models.RefDocCitation
		if json.Unmarshal(ev.RefCitationsJSON, &cits) == nil {
			for _, c := range cits {
				if c.DocID == refDetail.ID && c.VersionNo == 1 {
					foundSysRef = true
				}
			}
		}
	}
	if !foundSysRef {
		t.Fatalf("期望重试生成的 overview_boundaries 写入 version_no=1 的 RefCitationsJSON，实际 %+v", rev1Evs)
	}

	// 5. 归档并解绑参考文档，验证既有文档另一槽位的手工直编仍成功且保留未改槽位的引用快照
	expectedV2 := 2
	_, _, _, err = refDocSvc.UpdateRefDoc(ctx, refDetail.ID, services.UpdateRefDocRequest{
		ExpectedVersion: expectedV2,
		Status:          ptrStr(models.RefDocStatusArchived),
	}, &owner)
	if err != nil {
		t.Fatalf("归档参考文档失败: %v", err)
	}
	detailAfterArchive, err := refDocSvc.GetRefDocDetail(ctx, refDetail.ID, 0, &owner)
	if err != nil {
		t.Fatal(err)
	}
	for _, b := range detailAfterArchive.Bindings {
		if _, err := refDocSvc.DeleteBinding(ctx, refDetail.ID, b.ID, &owner); err != nil {
			t.Fatalf("删除绑定 %d 失败: %v", b.ID, err)
		}
	}

	curDocDetail, err := revSvc.GetDocumentDetail(ctx, genDoc.ID, nil, true)
	if err != nil {
		t.Fatal(err)
	}
	otherSlotID := ""
	for _, sec := range curDocDetail.Sections {
		if sec.SlotID != "overview_boundaries" {
			otherSlotID = sec.SlotID
			break
		}
	}
	if otherSlotID == "" {
		t.Fatal("文档缺少第二个槽位")
	}

	afterManual, err := revSvc.ApplySectionChange(ctx, services.ApplySectionChangeInput{
		DocID:          genDoc.ID,
		SlotID:         otherSlotID,
		BaseRevisionNo: curDocDetail.CurrentRevisionNo,
		Markdown:       "人工直编更新后的另一章节。",
		Source:         models.RevSourceManualEdit,
		OperatorID:     owner.ID,
	})
	if err != nil {
		t.Fatalf("参考文档解绑后手工直编应正常保存，实际失败: %v", err)
	}
	preservedSysCite := false
	for _, sec := range afterManual.Sections {
		if sec.SlotID == "overview_boundaries" && len(sec.RefCitations) > 0 && sec.RefCitations[0].DocID == refDetail.ID {
			preservedSysCite = true
		}
	}
	if !preservedSysCite {
		t.Fatalf("解绑后手工编辑其他槽位应保留未改章节 overview_boundaries 的 RefCitations: %+v", afterManual.Sections)
	}

	// 6. 解绑后通过 Chat (OpenCode) 局部精修另一槽位，采纳后同样不报错且保留 overview_boundaries 引用快照
	prep2, err := chatSvc.PrepareRefine(ctx, genDoc.ID, services.ChatRefineRequest{
		Mode:           models.ChatModeRevise,
		ScopeType:      models.ChatScopeSlot,
		TargetSlotID:   otherSlotID,
		BaseRevisionNo: afterManual.CurrentRevisionNo,
		Prompt:         "精修该章节",
	}, owner.ID)
	if err != nil {
		t.Fatalf("PrepareRefine 失败: %v", err)
	}
	evs := collectRetrySSE(ctx, chatSvc, prep2)
	var gotProposal bool
	for _, ev := range evs {
		if ev.name == "diff_proposal" {
			gotProposal = true
		}
	}
	if !gotProposal {
		t.Fatalf("期望生成 Chat 精修提案，实际事件: %+v", evs)
	}
	acceptedDetail, _, err := chatSvc.AcceptProposal(ctx, genDoc.ID, prep2.AssistantMsg.ID, afterManual.CurrentRevisionNo, owner.ID)
	if err != nil {
		t.Fatalf("参考文档解绑后采纳 Chat 精修失败: %v", err)
	}
	preservedAfterChat := false
	for _, sec := range acceptedDetail.Sections {
		if sec.SlotID == "overview_boundaries" && len(sec.RefCitations) > 0 && sec.RefCitations[0].DocID == refDetail.ID {
			preservedAfterChat = true
		}
	}
	if !preservedAfterChat {
		t.Fatalf("解绑后采纳 Chat 精修应保留未改槽位 overview_boundaries 的 RefCitations: %+v", acceptedDetail.Sections)
	}
}

func ptrStr(s string) *string { return &s }

type retryRecordedSSE struct {
	name string
}

func collectRetrySSE(ctx context.Context, svc *services.ChatService, prep *services.PreparedChatRefine) []retryRecordedSSE {
	var events []retryRecordedSSE
	svc.ExecuteRefineStream(ctx, prep, func(ev string, _ any) error {
		events = append(events, retryRecordedSSE{name: ev})
		return nil
	})
	return events
}
