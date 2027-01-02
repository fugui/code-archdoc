package handlers_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"code-archdoc/config"
	"code-archdoc/handlers"
	"code-archdoc/internal/testutil"
	"code-archdoc/models"
	"code-archdoc/pkg/agent"
	"code-archdoc/pkg/doctype"
	"code-archdoc/pkg/verifier"
	"code-archdoc/services"
	commonAudit "code-common/backend/audit"
	"code-common/backend/gitsync"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

type countingGitSyncer struct {
	fixtureDir string
	commitSHA  string
	calls      atomic.Int32
	delay      time.Duration
}

func (g *countingGitSyncer) Sync(ctx context.Context, opts gitsync.SyncOptions) (*gitsync.SyncResult, error) {
	g.calls.Add(1)
	if g.delay > 0 {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(g.delay):
		}
	}
	return &gitsync.SyncResult{
		LocalPath:      g.fixtureDir,
		ResolvedBranch: opts.Branch,
		CommitSHA:      g.commitSHA,
	}, nil
}

type m2TestEnv struct {
	db          *gorm.DB
	router      *gin.Engine
	docTypeSvc  *services.DocTypeService
	snapSvc     *services.SnapshotService
	genSvc      *services.GenerationOrchestrator
	gitSyncer   *countingGitSyncer
	agentRunner *stubHandlerAgentRunner
	owner       models.User
	ownerTok    string
	otherUser   models.User
	otherTok    string
	repo        models.Repository
	docTypesDir string
}

func setupM2TestEnv(t *testing.T, maxLLMConcurrency int) *m2TestEnv {
	t.Helper()
	gin.SetMode(gin.TestMode)

	db := testutil.SetupArchdocDB(t)

	config.AppConfig.Auth.JWTSecret = "m2-unit-test-jwt-secret-key-9876543210"
	config.AppConfig.Auth.StandaloneMode = true

	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	fixtureDir := filepath.Clean(filepath.Join(wd, "..", "testdata", "golden", "fixtures", "cpp_order_service"))

	tmpData := t.TempDir()
	docTypesDir := filepath.Join(tmpData, "doc_types")
	sandboxDir := filepath.Join(tmpData, "sandbox_dir")

	reg, err := doctype.NewRegistry(docTypesDir)
	if err != nil {
		t.Fatal(err)
	}

	gitSyncer := &countingGitSyncer{
		fixtureDir: fixtureDir,
		commitSHA:  "b1b2b3b4b5b6b7b8b9b0b1b2b3b4b5b6b7b8b9b0",
	}

	masterStore := models.NewSharedMasterStore(db)
	docTypeStore := models.NewDocTypeStore(db)
	docStore := models.NewDocumentStore(db)
	snapStore := models.NewSnapshotStore(db)
	taskStore := models.NewTaskStore(db)
	driftStore := models.NewDriftStore(db)
	govStore := models.NewGovernanceStore(db)

	rbacSvc := services.NewRBACService(masterStore)
	repoSvc := services.NewRepoService(masterStore, docStore, snapStore, taskStore, driftStore, rbacSvc)
	llmSvc := services.NewLLMConfigService(govStore).WithDocTypeRepo(docTypeStore)
	docTypeSvc := services.NewDocTypeService(reg, docTypeStore)

	if _, err := docTypeSvc.SeedAndSyncAll(context.Background()); err != nil {
		t.Fatalf("SeedAndSyncAll 失败: %v", err)
	}

	agentRunner := newDefaultStubAgentRunner()
	snapSvc := services.NewSnapshotService(snapStore, gitSyncer, sandboxDir, 1048576)
	genSvc := services.NewGenerationOrchestrator(
		masterStore, docTypeStore, docTypeSvc, snapSvc, taskStore, docStore, govStore, maxLLMConcurrency,
	).WithAgentRunner(agentRunner, maxLLMConcurrency)

	_ = commonAudit.Close(context.Background())
	commonAudit.Init(db, commonAudit.InitOptions{
		QueueCap:    256,
		BatchSize:   1,
		FlushPeriod: 20 * time.Millisecond,
	})
	t.Cleanup(func() {
		genSvc.WaitAll()
		_ = commonAudit.Close(context.Background())
	})

	appHandlers := handlers.NewAppHandlers(rbacSvc, repoSvc, llmSvc, docTypeSvc, genSvc)
	r := gin.New()
	r.Use(commonAudit.Middleware(config.ModuleKey))
	appHandlers.RegisterRoutes(r, db)

	dept := models.Department{Name: "订单研发部"}
	if err := db.Create(&dept).Error; err != nil {
		t.Fatal(err)
	}
	owner := createTestUser(t, db, "order_owner", "订单负责人", []string{"user"}, &dept.ID)
	other := createTestUser(t, db, "other_dev", "旁观研发", []string{"user"}, &dept.ID)
	repo := models.Repository{
		DepartmentID: &dept.ID,
		Name:         "cpp_order_service",
		URL:          "git@git.internal:core/cpp_order_service.git",
		OwnerID:      owner.ID,
		Branch:       "master",
		IsActive:     true,
	}
	if err := db.Create(&repo).Error; err != nil {
		t.Fatal(err)
	}

	return &m2TestEnv{
		db:          db,
		router:      r,
		docTypeSvc:  docTypeSvc,
		snapSvc:     snapSvc,
		genSvc:      genSvc,
		gitSyncer:   gitSyncer,
		agentRunner: agentRunner,
		owner:       owner,
		ownerTok:    issueTestToken(t, owner),
		otherUser:   other,
		otherTok:    issueTestToken(t, other),
		repo:        repo,
		docTypesDir: docTypesDir,
	}
}

func configureMockLLMInDB(t *testing.T, env *m2TestEnv, baseURL string) {
	t.Helper()
	cfg := models.LLMConfig{
		Name:           "M2-Default-Model",
		BaseURL:        baseURL,
		ModelName:      "mock-deepseek-v3",
		APIKey:         "sk-mock-llm-token-9999",
		APIKeyMasked:   "sk-****9999",
		TimeoutSeconds: 30,
		MaxRetries:     0,
		IsActive:       true,
		IsDefault:      true,
	}
	if err := env.db.Create(&cfg).Error; err != nil {
		t.Fatal(err)
	}
}

func TestDocTypeSeedSyncAndReadOnlyAPI(t *testing.T) {
	env := setupM2TestEnv(t, 4)

	// 1. 再次 SeedAndSyncAll 幂等（0 条新修订）
	res2, err := env.docTypeSvc.SeedAndSyncAll(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if res2.SyncedCount != 6 || res2.NewRevisions != 0 {
		t.Fatalf("二次启动同步应严格幂等: %+v", res2)
	}

	// 2. GET /api/doc-types 返回 6 类内置 DocType 与完整槽位和修订元信息（ADR-16 新增 feature-design）
	req := httptest.NewRequest(http.MethodGet, "/api/doc-types?active_only=true", nil)
	req.Header.Set("Authorization", "Bearer "+env.ownerTok)
	rec := httptest.NewRecorder()
	env.router.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/doc-types 失败: %d %s", rec.Code, rec.Body.String())
	}
	var listResp struct {
		Items []services.DocTypeSummaryVO `json:"items"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &listResp); err != nil {
		t.Fatal(err)
	}
	if len(listResp.Items) != 6 {
		t.Fatalf("期望返回 6 类内置 DocType，实际 %d", len(listResp.Items))
	}
	totalSlots := 0
	foundFeatureDesign := false
	for _, item := range listResp.Items {
		if item.LatestRevisionNo != 1 || item.LatestRevisionID == nil || item.LatestAggregateHash == "" {
			t.Fatalf("DocType %s 修订元信息缺失: %+v", item.Slug, item)
		}
		if item.Slug == "feature-design" {
			foundFeatureDesign = true
			if item.DefaultIntentKind != "feature_design" || item.DefaultInteractionMode != "guided" || !item.ExcludeFromBaselineCoverage {
				t.Fatalf("feature-design 元数据穿透不正确: %+v", item)
			}
		}
		totalSlots += item.SlotCount
	}
	if !foundFeatureDesign {
		t.Fatal("GET /api/doc-types 应包含第 6 个内置模板 feature-design")
	}
	if totalSlots != 24 {
		t.Fatalf("期望总槽位数 19，实际 %d", totalSlots)
	}

	// 3. 修改其中一个目录文件后再次 SyncAll，仅变动类型生成 revision_no=2
	promptFile := filepath.Join(env.docTypesDir, "system-architecture", "generation_prompt.md")
	orig, err := os.ReadFile(promptFile)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(promptFile, append(orig, []byte("\n// updated prompt\n")...), 0640); err != nil {
		t.Fatal(err)
	}
	res3, err := env.docTypeSvc.SyncAll(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if res3.NewRevisions != 1 {
		t.Fatalf("期望仅 1 个 DocType 生成新修订，实际 %+v", res3)
	}

	// 验证 GET /api/doc-types/system-architecture/revisions 返回 2 条修订 (2, 1)
	reqRev := httptest.NewRequest(http.MethodGet, "/api/doc-types/system-architecture/revisions", nil)
	reqRev.Header.Set("Authorization", "Bearer "+env.ownerTok)
	recRev := httptest.NewRecorder()
	env.router.ServeHTTP(recRev, reqRev)
	if recRev.Code != http.StatusOK {
		t.Fatalf("GET revisions 失败: %d %s", recRev.Code, recRev.Body.String())
	}
	var revResp struct {
		Items []services.DocTypeRevisionSummaryVO `json:"items"`
	}
	if err := json.Unmarshal(recRev.Body.Bytes(), &revResp); err != nil {
		t.Fatal(err)
	}
	if len(revResp.Items) != 2 || revResp.Items[0].RevisionNo != 2 || revResp.Items[1].RevisionNo != 1 {
		t.Fatalf("期望修订列表按倒序 [2, 1]，实际 %+v", revResp.Items)
	}

	// 验证 GET /api/doc-types/UpperCase 返回 400 INVALID_SLUG
	reqBad := httptest.NewRequest(http.MethodGet, "/api/doc-types/UpperCase", nil)
	reqBad.Header.Set("Authorization", "Bearer "+env.ownerTok)
	recBad := httptest.NewRecorder()
	env.router.ServeHTTP(recBad, reqBad)
	if recBad.Code != http.StatusBadRequest {
		t.Fatalf("非法 slug 期望返回 400，实际 %d", recBad.Code)
	}
}

func TestBudgetCircuitBreakerZeroLLMCallEndToEnd(t *testing.T) {
	env := setupM2TestEnv(t, 4)
	configureMockLLMInDB(t, env, "http://127.0.0.1:0/v1")

	body, _ := json.Marshal(map[string]any{
		"repo_id":   env.repo.ID,
		"doc_types": []string{"system-architecture"},
	})
	req := httptest.NewRequest(http.MethodPost, "/api/tasks/generate", bytes.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+env.ownerTok)
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	env.router.ServeHTTP(rec, req)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("期望 POST /api/tasks/generate 返回 202，实际 %d (%s)", rec.Code, rec.Body.String())
	}
	var created services.GenTaskDetailVO
	if err := json.Unmarshal(rec.Body.Bytes(), &created); err != nil {
		t.Fatal(err)
	}

	env.genSvc.WaitAll()

	reqGet := httptest.NewRequest(http.MethodGet, fmt.Sprintf("/api/tasks/%d", created.ID), nil)
	reqGet.Header.Set("Authorization", "Bearer "+env.ownerTok)
	recGet := httptest.NewRecorder()
	env.router.ServeHTTP(recGet, reqGet)
	if recGet.Code != http.StatusOK {
		t.Fatalf("GET /api/tasks/:id 失败: %d", recGet.Code)
	}
	var detail services.GenTaskDetailVO
	if err := json.Unmarshal(recGet.Body.Bytes(), &detail); err != nil {
		t.Fatal(err)
	}
	// ADR-15：已废除业务 Token/文件配额硬熔断，任务正常执行至 ready
	if detail.Status != models.TaskStatusReady {
		t.Fatalf("ADR-15 废除业务配额拒单后任务应正常 ready，实际: status=%s code=%s msg=%s",
			detail.Status, detail.ErrorCode, detail.ErrorMessage)
	}
}

func TestSingleflightMultiDocTypeReuseSnapshotAndGlossary(t *testing.T) {
	env := setupM2TestEnv(t, 4)
	env.gitSyncer.delay = 40 * time.Millisecond

	var docCalls atomic.Int32
	env.agentRunner.runDocFn = func(_ context.Context, req agent.DocGenRequest, _ agent.EventHandler) (*agent.DocGenResult, error) {
		docCalls.Add(1)
		slots := make(map[string]agent.SlotOutput, len(req.Slots))
		for _, sl := range req.Slots {
			out := agent.SlotOutput{
				SlotID:   sl.SlotID,
				Markdown: "核心实现位于 `src/order/order_service.cpp` 中的 `order::OrderService::Pay`，用于完成订单支付状态流转与共享内存上报。",
				CitedAnchors: []verifier.CitedAnchorCandidate{{
					FilePath: "src/order/order_service.cpp",
					FQSymbol: "order::OrderService::Pay",
				}},
			}
			slots[sl.SlotID] = out
			if req.OnSlotCompleted != nil {
				_ = req.OnSlotCompleted(out)
			}
		}
		return &agent.DocGenResult{
			SessionID:   "ses-sf",
			InstanceGen: 1,
			Slots:       slots,
			Usage:       agent.UsageSummary{PromptTokens: 400, CachedPromptTokens: 250, CompletionTokens: 120},
		}, nil
	}

	configureMockLLMInDB(t, env, "http://127.0.0.1:0/v1")

	// 并发提交两笔请求（system-architecture 与 data-and-contract），验证 Singleflight 严格只做 1 次 Git 同步与 RepoSnapshot 构建（SC-02）
	var wg sync.WaitGroup
	taskIDs := make([]uint, 2)
	docTypeArgs := [][]string{{"system-architecture"}, {"data-and-contract"}}

	for i := 0; i < 2; i++ {
		idx := i
		wg.Add(1)
		go func() {
			defer wg.Done()
			body, _ := json.Marshal(map[string]any{
				"repo_id":   env.repo.ID,
				"doc_types": docTypeArgs[idx],
			})
			req := httptest.NewRequest(http.MethodPost, "/api/tasks/generate", bytes.NewReader(body))
			req.Header.Set("Authorization", "Bearer "+env.ownerTok)
			req.Header.Set("Content-Type", "application/json")
			rec := httptest.NewRecorder()
			env.router.ServeHTTP(rec, req)
			if rec.Code != http.StatusAccepted {
				t.Errorf("任务 %d 提交失败: %d %s", idx, rec.Code, rec.Body.String())
				return
			}
			var vo services.GenTaskDetailVO
			_ = json.Unmarshal(rec.Body.Bytes(), &vo)
			taskIDs[idx] = vo.ID
		}()
	}
	wg.Wait()
	env.genSvc.WaitAll()

	if env.gitSyncer.calls.Load() != 1 {
		t.Fatalf("SC-02 违规：同快照并发触发 Git 同步应仅执行 1 次，实际 %d 次", env.gitSyncer.calls.Load())
	}
	var snapCount int64
	if err := env.db.Model(&models.RepoSnapshot{}).Count(&snapCount).Error; err != nil || snapCount != 1 {
		t.Fatalf("SC-02 违规：同提交并发触发仅应落库 1 条 RepoSnapshot，实际 %d (err=%v)", snapCount, err)
	}

	// 验证两笔任务均进入 ready 且落库了 DocumentRevision 与 LLMUsageLog
	for _, tid := range taskIDs {
		detail, err := env.genSvc.GetTaskDetail(context.Background(), tid)
		if err != nil {
			t.Fatal(err)
		}
		if detail.Status != models.TaskStatusReady {
			t.Fatalf("任务 #%d 期望 status=ready，实际 %s (%s)", tid, detail.Status, detail.ErrorMessage)
		}
	}

	var usageCount int64
	if err := env.db.Model(&models.LLMUsageLog{}).Count(&usageCount).Error; err != nil {
		t.Fatal(err)
	}
	if usageCount < int64(docCalls.Load()) {
		t.Fatalf("期望 archdoc_llm_usage_logs 记录全部调用埋点，实际 %d", usageCount)
	}
}

func TestTaskCancelStopsSubsequentLLMCalls(t *testing.T) {
	env := setupM2TestEnv(t, 1)

	runStarted := make(chan struct{}, 1)
	var docCalls atomic.Int32
	env.agentRunner.runDocFn = func(ctx context.Context, req agent.DocGenRequest, _ agent.EventHandler) (*agent.DocGenResult, error) {
		docCalls.Add(1)
		select {
		case runStarted <- struct{}{}:
		default:
		}
		select {
		case <-ctx.Done():
			return nil, agent.ErrInterrupted
		case <-time.After(2 * time.Second):
			return &agent.DocGenResult{SessionID: "ses-cancel", InstanceGen: 1, Slots: map[string]agent.SlotOutput{}}, nil
		}
	}

	configureMockLLMInDB(t, env, "http://127.0.0.1:0/v1")

	body, _ := json.Marshal(map[string]any{
		"repo_id":   env.repo.ID,
		"doc_types": []string{"system-architecture"},
	})
	req := httptest.NewRequest(http.MethodPost, "/api/tasks/generate", bytes.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+env.ownerTok)
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	env.router.ServeHTTP(rec, req)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("提交任务失败: %d %s", rec.Code, rec.Body.String())
	}
	var created services.GenTaskDetailVO
	_ = json.Unmarshal(rec.Body.Bytes(), &created)

	select {
	case <-runStarted:
	case <-time.After(5 * time.Second):
		t.Fatal("等待 Agent 执行启动超时")
	}

	reqCancel := httptest.NewRequest(http.MethodPost, fmt.Sprintf("/api/tasks/%d/cancel", created.ID), nil)
	reqCancel.Header.Set("Authorization", "Bearer "+env.ownerTok)
	recCancel := httptest.NewRecorder()
	env.router.ServeHTTP(recCancel, reqCancel)
	if recCancel.Code != http.StatusOK {
		t.Fatalf("POST /api/tasks/:id/cancel 期望返回 200，实际 %d (%s)", recCancel.Code, recCancel.Body.String())
	}

	env.genSvc.WaitAll()

	detail, err := env.genSvc.GetTaskDetail(context.Background(), created.ID)
	if err != nil {
		t.Fatal(err)
	}
	if detail.Status != models.TaskStatusCanceled {
		t.Fatalf("取消后任务状态应为 canceled，实际 %s", detail.Status)
	}
	if docCalls.Load() != 1 {
		t.Fatalf("取消后不应再发出后续调用：期望 docCalls=1，实际 %d", docCalls.Load())
	}

	reqCancelAgain := httptest.NewRequest(http.MethodPost, fmt.Sprintf("/api/tasks/%d/cancel", created.ID), nil)
	reqCancelAgain.Header.Set("Authorization", "Bearer "+env.ownerTok)
	recCancelAgain := httptest.NewRecorder()
	env.router.ServeHTTP(recCancelAgain, reqCancelAgain)
	if recCancelAgain.Code != http.StatusConflict {
		t.Fatalf("重复取消终态任务期望返回 409，实际 %d", recCancelAgain.Code)
	}
}

func TestSingleSlotRetryPreservesOtherSlotsByteForByte(t *testing.T) {
	env := setupM2TestEnv(t, 1)

	var failSecondSlot atomic.Bool
	failSecondSlot.Store(true)

	env.agentRunner.runDocFn = func(_ context.Context, req agent.DocGenRequest, _ agent.EventHandler) (*agent.DocGenResult, error) {
		slots := make(map[string]agent.SlotOutput, len(req.Slots))
		for _, sl := range req.Slots {
			if sl.SlotID == "call_chain_guide" {
				if failSecondSlot.Load() {
					// 模拟该槽位未产出（在编排层自动标为 failed）
					continue
				}
				out := agent.SlotOutput{
					SlotID:   sl.SlotID,
					Markdown: "【重试补齐】核心调用链路经 `src/main.cpp` 进入 `order::OrderService::Pay` 完成支付状态流转与共享内存写入。",
					CitedAnchors: []verifier.CitedAnchorCandidate{{
						FilePath: "src/order/order_service.cpp",
						FQSymbol: "order::OrderService::Pay",
					}},
				}
				slots[sl.SlotID] = out
				if req.OnSlotCompleted != nil {
					_ = req.OnSlotCompleted(out)
				}
				continue
			}
			var md string
			if sl.SlotID == "directory_map" {
				md = "第 1 槽位固定内容：仓库包含 `CMakeLists.txt`、`proto/order.proto`、`src/order/order_service.cpp` 与 `src/main.cpp`。"
			} else {
				md = "第 3 槽位固定内容：新增接口需先修改 `proto/order.proto`，再更新 `include/order/order_service.h` 与 `src/order/order_service.cpp`。"
			}
			out := agent.SlotOutput{
				SlotID:   sl.SlotID,
				Markdown: md,
				CitedAnchors: []verifier.CitedAnchorCandidate{{
					FilePath: "src/order/order_service.cpp",
					FQSymbol: "order::OrderService::Pay",
				}},
			}
			slots[sl.SlotID] = out
			if req.OnSlotCompleted != nil {
				_ = req.OnSlotCompleted(out)
			}
		}
		return &agent.DocGenResult{
			SessionID:   "ses-retry",
			InstanceGen: 1,
			Slots:       slots,
			Usage:       agent.UsageSummary{PromptTokens: 180, CompletionTokens: 60},
		}, nil
	}

	configureMockLLMInDB(t, env, "http://127.0.0.1:0/v1")

	// 1. 生成 3 槽位的 code-walkthrough，其中第 2 槽位失败、第 1/3 槽位成功
	body, _ := json.Marshal(map[string]any{
		"repo_id":   env.repo.ID,
		"doc_types": []string{"code-walkthrough"},
	})
	req := httptest.NewRequest(http.MethodPost, "/api/tasks/generate", bytes.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+env.ownerTok)
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	env.router.ServeHTTP(rec, req)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("提交生成任务失败: %d %s", rec.Code, rec.Body.String())
	}
	var created services.GenTaskDetailVO
	_ = json.Unmarshal(rec.Body.Bytes(), &created)
	env.genSvc.WaitAll()

	detail1, err := env.genSvc.GetTaskDetail(context.Background(), created.ID)
	if err != nil {
		t.Fatal(err)
	}
	var failedSlotID uint
	var completedSlotID uint
	var docID uint
	for _, st := range detail1.SlotTasks {
		if st.DocumentID != nil {
			docID = *st.DocumentID
		}
		if st.SlotID == "call_chain_guide" {
			if st.Status != models.SlotTaskFailed {
				t.Fatalf("期望第 2 槽位为 failed，实际 %s", st.Status)
			}
			failedSlotID = st.ID
		} else {
			if st.Status != models.SlotTaskCompleted {
				t.Fatalf("期望槽位 %s 为 completed，实际 %s", st.SlotID, st.Status)
			}
			completedSlotID = st.ID
		}
	}
	if failedSlotID == 0 || docID == 0 {
		t.Fatalf("未找到失败槽位或生成文档: slots=%+v", detail1.SlotTasks)
	}

	// 读取 rev 1 的第 1/3 槽位内容与 SHA256 基线
	docStore := models.NewDocumentStore(env.db)
	rev1, _, err := docStore.GetRevisionWithSections(context.Background(), docID, 1)
	if err != nil {
		t.Fatal(err)
	}
	var rev1Sections []models.DocumentSectionSnapshot
	_ = json.Unmarshal(rev1.SectionsJSON, &rev1Sections)
	rev1BySlot := make(map[string]models.DocumentSectionSnapshot)
	for _, s := range rev1Sections {
		rev1BySlot[s.SlotID] = s
	}

	// 尝试对已成功槽位发起重试应返回 409 CONFLICT
	reqBadRetry := httptest.NewRequest(http.MethodPost, fmt.Sprintf("/api/tasks/%d/slots/%d/retry", created.ID, completedSlotID), nil)
	reqBadRetry.Header.Set("Authorization", "Bearer "+env.ownerTok)
	recBadRetry := httptest.NewRecorder()
	env.router.ServeHTTP(recBadRetry, reqBadRetry)
	if recBadRetry.Code != http.StatusConflict {
		t.Fatalf("对已完成槽位重试期望返回 409，实际 %d", recBadRetry.Code)
	}

	// 2. 解除 Mock 故障，对第 2 槽位发起独立重试
	failSecondSlot.Store(false)
	reqRetry := httptest.NewRequest(http.MethodPost, fmt.Sprintf("/api/tasks/%d/slots/%d/retry", created.ID, failedSlotID), nil)
	reqRetry.Header.Set("Authorization", "Bearer "+env.ownerTok)
	recRetry := httptest.NewRecorder()
	env.router.ServeHTTP(recRetry, reqRetry)
	if recRetry.Code != http.StatusAccepted {
		t.Fatalf("单槽位重试期望返回 202，实际 %d (%s)", recRetry.Code, recRetry.Body.String())
	}
	env.genSvc.WaitAll()

	// 3. 读取 rev 2，断言第 2 槽位已补齐且第 1/3 槽位内容与 content_sha256 严格字节级不变！
	rev2, _, err := docStore.GetRevisionWithSections(context.Background(), docID, 2)
	if err != nil {
		t.Fatalf("重试后未生成新修订 rev 2: %v", err)
	}
	var rev2Sections []models.DocumentSectionSnapshot
	_ = json.Unmarshal(rev2.SectionsJSON, &rev2Sections)
	rev2BySlot := make(map[string]models.DocumentSectionSnapshot)
	for _, s := range rev2Sections {
		rev2BySlot[s.SlotID] = s
	}

	if !strings.Contains(rev2BySlot["call_chain_guide"].Markdown, "重试补齐") {
		t.Fatalf("第 2 槽位重试内容未落库: %+v", rev2BySlot["call_chain_guide"])
	}
	for _, preservedSlot := range []string{"directory_map", "modification_recipes"} {
		before := rev1BySlot[preservedSlot]
		after := rev2BySlot[preservedSlot]
		if before.Markdown != after.Markdown || before.ContentSHA256 != after.ContentSHA256 {
			t.Fatalf("单槽位重试破坏了其他槽位 %s 的字节级不变性！beforeSHA=%s afterSHA=%s",
				preservedSlot, before.ContentSHA256, after.ContentSHA256)
		}
	}
	if rev2.SlotCoverageRate != 1.0 || !rev2.VerifierPassed {
		t.Fatalf("重试补齐后 Verifier 期望全绿 (coverage=1.0)，实际 coverage=%v passed=%v report=%s",
			rev2.SlotCoverageRate, rev2.VerifierPassed, string(rev2.VerifierReportJSON))
	}
}

func TestGenerateTaskRBACAndParamValidation(t *testing.T) {
	env := setupM2TestEnv(t, 2)

	// 1. 非负责人发起生成返回 403 FORBIDDEN (SC-12)
	body1, _ := json.Marshal(map[string]any{
		"repo_id":   env.repo.ID,
		"doc_types": []string{"system-architecture"},
	})
	req1 := httptest.NewRequest(http.MethodPost, "/api/tasks/generate", bytes.NewReader(body1))
	req1.Header.Set("Authorization", "Bearer "+env.otherTok)
	req1.Header.Set("Content-Type", "application/json")
	rec1 := httptest.NewRecorder()
	env.router.ServeHTTP(rec1, req1)
	if rec1.Code != http.StatusForbidden {
		t.Fatalf("非负责人发起生成期望 403，实际 %d", rec1.Code)
	}

	// 2. 子目录传入 ../../etc 返回 400 INVALID_SUBDIR (SC-06)
	body2, _ := json.Marshal(map[string]any{
		"repo_id":      env.repo.ID,
		"subdirectory": "../../etc",
		"doc_types":    []string{"system-architecture"},
	})
	req2 := httptest.NewRequest(http.MethodPost, "/api/tasks/generate", bytes.NewReader(body2))
	req2.Header.Set("Authorization", "Bearer "+env.ownerTok)
	req2.Header.Set("Content-Type", "application/json")
	rec2 := httptest.NewRecorder()
	env.router.ServeHTTP(rec2, req2)
	if rec2.Code != http.StatusBadRequest || !strings.Contains(rec2.Body.String(), handlers.ErrCodeInvalidSubdir) {
		t.Fatalf("非法子目录期望 400 INVALID_SUBDIR，实际 %d (%s)", rec2.Code, rec2.Body.String())
	}

	// 3. 勾选不存在或已停用的 DocType 返回 400 DOC_TYPE_INACTIVE
	body3, _ := json.Marshal(map[string]any{
		"repo_id":   env.repo.ID,
		"doc_types": []string{"non-existent-doctype"},
	})
	req3 := httptest.NewRequest(http.MethodPost, "/api/tasks/generate", bytes.NewReader(body3))
	req3.Header.Set("Authorization", "Bearer "+env.ownerTok)
	req3.Header.Set("Content-Type", "application/json")
	rec3 := httptest.NewRecorder()
	env.router.ServeHTTP(rec3, req3)
	if rec3.Code != http.StatusBadRequest || !strings.Contains(rec3.Body.String(), handlers.ErrCodeDocTypeInactive) {
		t.Fatalf("不存在的 DocType 期望 400 DOC_TYPE_INACTIVE，实际 %d (%s)", rec3.Code, rec3.Body.String())
	}
}

func TestListTasksFilterSummaryAndEnrichment(t *testing.T) {
	env := setupM2TestEnv(t, 2)

	// 1. 构造父批量任务、子任务、成功/失败/运行中任务，覆盖多用户与不同任务类型
	parentTask := models.GenTask{
		RepoID:       env.repo.ID,
		Subdirectory: "",
		RefName:      "master",
		TaskKind:     models.TaskKindBatch,
		Priority:     models.TaskPriorityBatch,
		DocTypesJSON: []byte(`["system-architecture"]`),
		Status:       models.TaskStatusGenerating,
		TriggeredBy:  env.owner.ID,
	}
	if err := env.db.Create(&parentTask).Error; err != nil {
		t.Fatal(err)
	}

	childTask := models.GenTask{
		ParentTaskID: &parentTask.ID,
		RepoID:       env.repo.ID,
		Subdirectory: "services/order",
		RefName:      "master",
		TaskKind:     models.TaskKindGenerate,
		Priority:     models.TaskPriorityBatch,
		DocTypesJSON: []byte(`["system-architecture"]`),
		Status:       models.TaskStatusReady,
		TriggeredBy:  env.owner.ID,
	}
	failedTask := models.GenTask{
		RepoID:       env.repo.ID,
		Subdirectory: "",
		RefName:      "master",
		TaskKind:     models.TaskKindRegenerate,
		Priority:     models.TaskPriorityInteractive,
		DocTypesJSON: []byte(`["code-walkthrough"]`),
		Status:       models.TaskStatusFailed,
		ErrorCode:    "LLM_TIMEOUT",
		ErrorMessage: "上游推理超时",
		TriggeredBy:  env.otherUser.ID,
	}
	for _, item := range []*models.GenTask{&childTask, &failedTask} {
		if err := env.db.Create(item).Error; err != nil {
			t.Fatal(err)
		}
	}

	doList := func(tok, query string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, "/api/tasks"+query, nil)
		req.Header.Set("Authorization", "Bearer "+tok)
		rec := httptest.NewRecorder()
		env.router.ServeHTTP(rec, req)
		return rec
	}

	// 2. owner 查询 top_level_only=true&status=active：仅返回父批量任务且富化 repo_name/triggered_by_name/can_write/batch_summary/summary
	recActive := doList(env.ownerTok, "?top_level_only=true&status=active")
	if recActive.Code != http.StatusOK {
		t.Fatalf("GET /api/tasks?top_level_only=true&status=active 期望 200，实际 %d (%s)", recActive.Code, recActive.Body.String())
	}
	var activeResp services.TaskListResponse
	if err := json.Unmarshal(recActive.Body.Bytes(), &activeResp); err != nil {
		t.Fatal(err)
	}
	if activeResp.Total != 1 || len(activeResp.Items) != 1 {
		t.Fatalf("期望 active 顶层任务 1 条，实际 total=%d items=%d", activeResp.Total, len(activeResp.Items))
	}
	if activeResp.Summary == nil || activeResp.Summary.Total != 2 || activeResp.Summary.Active != 1 || activeResp.Summary.Failed != 1 {
		t.Fatalf("Summary 统计不准确: %+v", activeResp.Summary)
	}
	item := activeResp.Items[0]
	if item.ID != parentTask.ID || item.RepoName != env.repo.Name || item.TriggeredByName != env.owner.Name || !item.CanWrite {
		t.Fatalf("任务富化字段不符合预期: %+v", item)
	}
	if item.BatchSummary == nil || item.BatchSummary.TotalChildren != 1 || item.BatchSummary.CompletedChildren != 1 {
		t.Fatalf("批量子任务摘要未聚合: %+v", item.BatchSummary)
	}

	// 3. 非负责人 otherUser 查询 mine=true：仅返回由自己触发的 failedTask，且 can_write 为 false
	recMine := doList(env.otherTok, "?mine=true")
	if recMine.Code != http.StatusOK {
		t.Fatalf("GET /api/tasks?mine=true 期望 200，实际 %d (%s)", recMine.Code, recMine.Body.String())
	}
	var mineResp services.TaskListResponse
	if err := json.Unmarshal(recMine.Body.Bytes(), &mineResp); err != nil {
		t.Fatal(err)
	}
	if mineResp.Total != 1 || len(mineResp.Items) != 1 || mineResp.Items[0].ID != failedTask.ID {
		t.Fatalf("mine=true 过滤结果不符合预期: %+v", mineResp)
	}
	if mineResp.Items[0].CanWrite {
		t.Fatalf("非负责人查看整仓任务 can_write 应为 false")
	}
	if mineResp.Items[0].TriggeredByName != env.otherUser.Name {
		t.Fatalf("期望 triggered_by_name=%s，实际 %s", env.otherUser.Name, mineResp.Items[0].TriggeredByName)
	}

	// 4. task_kind 过滤
	recKind := doList(env.ownerTok, "?task_kind=regenerate")
	if recKind.Code != http.StatusOK {
		t.Fatalf("GET /api/tasks?task_kind=regenerate 期望 200，实际 %d", recKind.Code)
	}
	var kindResp services.TaskListResponse
	if err := json.Unmarshal(recKind.Body.Bytes(), &kindResp); err != nil {
		t.Fatal(err)
	}
	if kindResp.Total != 1 || kindResp.Items[0].ID != failedTask.ID {
		t.Fatalf("task_kind=regenerate 过滤结果不符合预期: %+v", kindResp)
	}

	// 5. 非法 status / task_kind 白名单拦截返回 400 INVALID_PARAM
	for _, badQuery := range []string{"?status=bogus", "?task_kind=unknown_kind"} {
		recBad := doList(env.ownerTok, badQuery)
		if recBad.Code != http.StatusBadRequest || !strings.Contains(recBad.Body.String(), handlers.ErrCodeInvalidParam) {
			t.Fatalf("非法查询 %s 期望 400 INVALID_PARAM，实际 %d (%s)", badQuery, recBad.Code, recBad.Body.String())
		}
	}
}

func TestModelRoutingPreferredModelAndStrictNoFallback(t *testing.T) {
	env := setupM2TestEnv(t, 4)

	var preferredCalls atomic.Int32
	env.agentRunner.runDocFn = func(_ context.Context, req agent.DocGenRequest, _ agent.EventHandler) (*agent.DocGenResult, error) {
		if req.Model.ModelID == "glm-4-plus" {
			preferredCalls.Add(1)
		}
		slots := make(map[string]agent.SlotOutput, len(req.Slots))
		for _, sl := range req.Slots {
			out := agent.SlotOutput{
				SlotID:   sl.SlotID,
				Markdown: "指定模型生成内容 `src/order/order_service.cpp`。",
			}
			slots[sl.SlotID] = out
			if req.OnSlotCompleted != nil {
				_ = req.OnSlotCompleted(out)
			}
		}
		return &agent.DocGenResult{SessionID: "ses-routing", InstanceGen: 1, Slots: slots}, nil
	}

	if err := env.db.Create(&models.LLMConfig{
		Name: "DeepSeek-V3", BaseURL: "http://127.0.0.1:0/v1", ModelName: "deepseek-v3",
		TimeoutSeconds: 30, MaxRetries: 0,
		IsActive: true, IsDefault: true,
	}).Error; err != nil {
		t.Fatal(err)
	}
	if err := env.db.Create(&models.LLMConfig{
		Name: "GLM-4", BaseURL: "http://127.0.0.1:0/v1", ModelName: "glm-4-plus",
		TimeoutSeconds: 30, MaxRetries: 0,
		IsActive: true, IsDefault: false,
	}).Error; err != nil {
		t.Fatal(err)
	}

	// 将 agents-context 显式绑定到 GLM-4
	dtDetail, err := env.docTypeSvc.GetDetail(context.Background(), "agents-context")
	if err != nil {
		t.Fatal(err)
	}
	meta := dtDetail.Meta
	meta.PreferredModel = "GLM-4"
	if _, _, _, err := env.docTypeSvc.Update(context.Background(), "agents-context", services.UpdateDocTypeRequest{
		Meta:               meta,
		TemplateMD:         dtDetail.TemplateMD,
		GenerationPromptMD: dtDetail.GenerationPromptMD,
		RefinePromptMD:     dtDetail.RefinePromptMD,
	}, env.owner.ID); err != nil {
		t.Fatal(err)
	}

	// 1. 触发 agents-context 生成：所有槽位走指定的 GLM-4 (glm-4-plus)
	body1, _ := json.Marshal(map[string]any{
		"repo_id":   env.repo.ID,
		"doc_types": []string{"agents-context"},
	})
	req1 := httptest.NewRequest(http.MethodPost, "/api/tasks/generate", bytes.NewReader(body1))
	req1.Header.Set("Authorization", "Bearer "+env.ownerTok)
	req1.Header.Set("Content-Type", "application/json")
	rec1 := httptest.NewRecorder()
	env.router.ServeHTTP(rec1, req1)
	if rec1.Code != http.StatusAccepted {
		t.Fatalf("提交指定模型生成任务失败: %d %s", rec1.Code, rec1.Body.String())
	}
	var task1 services.GenTaskDetailVO
	_ = json.Unmarshal(rec1.Body.Bytes(), &task1)
	env.genSvc.WaitAll()

	if preferredCalls.Load() == 0 {
		t.Fatalf("期望调用指定模型 GLM-4，实际 preferred=%d", preferredCalls.Load())
	}

	// 验证槽位子任务记录了 glm-4-plus 模型标识
	reqGet1 := httptest.NewRequest(http.MethodGet, fmt.Sprintf("/api/tasks/%d", task1.ID), nil)
	reqGet1.Header.Set("Authorization", "Bearer "+env.ownerTok)
	recGet1 := httptest.NewRecorder()
	env.router.ServeHTTP(recGet1, reqGet1)
	var detail1 services.GenTaskDetailVO
	_ = json.Unmarshal(recGet1.Body.Bytes(), &detail1)
	if detail1.Status != models.TaskStatusReady || len(detail1.SlotTasks) == 0 || !strings.Contains(detail1.SlotTasks[0].ModelName, "glm-4-plus") {
		t.Fatalf("期望任务成功且槽位 model_name 包含 glm-4-plus，实际 status=%s slots=%+v", detail1.Status, detail1.SlotTasks)
	}

	// 2. 停用默认模型 DeepSeek-V3（GLM-4 仍启用）：触发跟随默认模型的 ops-and-config，必须明确失败且绝不回退到 GLM-4！
	if err := env.db.Model(&models.LLMConfig{}).Where("name = ?", "DeepSeek-V3").Update("is_active", false).Error; err != nil {
		t.Fatal(err)
	}
	prevPreferredCalls := preferredCalls.Load()
	body2, _ := json.Marshal(map[string]any{
		"repo_id":   env.repo.ID,
		"doc_types": []string{"ops-and-config"},
	})
	req2 := httptest.NewRequest(http.MethodPost, "/api/tasks/generate", bytes.NewReader(body2))
	req2.Header.Set("Authorization", "Bearer "+env.ownerTok)
	req2.Header.Set("Content-Type", "application/json")
	rec2 := httptest.NewRecorder()
	env.router.ServeHTTP(rec2, req2)
	if rec2.Code != http.StatusAccepted {
		t.Fatalf("提交任务返回非 202: %d %s", rec2.Code, rec2.Body.String())
	}
	var task2 services.GenTaskDetailVO
	_ = json.Unmarshal(rec2.Body.Bytes(), &task2)
	env.genSvc.WaitAll()

	reqGet2 := httptest.NewRequest(http.MethodGet, fmt.Sprintf("/api/tasks/%d", task2.ID), nil)
	reqGet2.Header.Set("Authorization", "Bearer "+env.ownerTok)
	recGet2 := httptest.NewRecorder()
	env.router.ServeHTTP(recGet2, reqGet2)
	var detail2 services.GenTaskDetailVO
	_ = json.Unmarshal(recGet2.Body.Bytes(), &detail2)
	if detail2.Status != models.TaskStatusFailed || detail2.ErrorCode != "LLM_CONFIG_INVALID" {
		t.Fatalf("默认模型停用后应明确失败 LLM_CONFIG_INVALID，实际 status=%s code=%s", detail2.Status, detail2.ErrorCode)
	}
	if preferredCalls.Load() != prevPreferredCalls {
		t.Fatalf("严禁默认模型停用后静默回退到 GLM-4！新增调用=%d", preferredCalls.Load()-prevPreferredCalls)
	}
}

// T-ADR08-04：单文档无竞态拆单、队列满原子保护、兄弟非内联锚点保留与全败任务单槽位恢复
func TestSplitTasksQueueFullAndAllFailedSlotRetryRecovery(t *testing.T) {
	env := setupM2TestEnv(t, 4)
	env.gitSyncer.delay = 40 * time.Millisecond

	var failAllSlots atomic.Bool
	env.agentRunner.runDocFn = func(_ context.Context, req agent.DocGenRequest, _ agent.EventHandler) (*agent.DocGenResult, error) {
		if failAllSlots.Load() {
			return &agent.DocGenResult{SessionID: "ses-fail", InstanceGen: 1, Slots: map[string]agent.SlotOutput{}}, nil
		}
		slots := make(map[string]agent.SlotOutput, len(req.Slots))
		for _, sl := range req.Slots {
			// 仅通过 cited_anchors 传非内联证据，测试兄弟槽位证据保留
			out := agent.SlotOutput{
				SlotID:   sl.SlotID,
				Markdown: "基于源码静态分析生成章节正文（不含内联路径文本）。",
				CitedAnchors: []verifier.CitedAnchorCandidate{{
					FilePath: "src/order/order_service.cpp",
					FQSymbol: "order::OrderService::Pay",
				}},
			}
			slots[sl.SlotID] = out
			if req.OnSlotCompleted != nil {
				_ = req.OnSlotCompleted(out)
			}
		}
		return &agent.DocGenResult{
			SessionID:   "ses-split",
			InstanceGen: 1,
			Slots:       slots,
			Usage:       agent.UsageSummary{PromptTokens: 120, CompletionTokens: 40},
		}, nil
	}
	configureMockLLMInDB(t, env, "http://127.0.0.1:0/v1")

	// 1. 一次传入 3 个 doc_types -> 拆为 3 个单文档任务，共享 1 次 gitSync 与 1 次 RepoSnapshot
	splitBody, _ := json.Marshal(map[string]any{
		"repo_id":   env.repo.ID,
		"doc_types": []string{"system-architecture", "data-and-contract", "ops-and-config"},
	})
	reqSplit := httptest.NewRequest(http.MethodPost, "/api/tasks/generate", bytes.NewReader(splitBody))
	reqSplit.Header.Set("Authorization", "Bearer "+env.ownerTok)
	reqSplit.Header.Set("Content-Type", "application/json")
	recSplit := httptest.NewRecorder()
	env.router.ServeHTTP(recSplit, reqSplit)
	if recSplit.Code != http.StatusAccepted {
		t.Fatalf("3 DocType 拆单期望 202，实际 %d (%s)", recSplit.Code, recSplit.Body.String())
	}
	var splitResp services.GenerateTaskSubmitResponse
	if err := json.Unmarshal(recSplit.Body.Bytes(), &splitResp); err != nil {
		t.Fatal(err)
	}
	if splitResp.CreatedCount != 3 || len(splitResp.Tasks) != 3 || splitResp.ID != splitResp.Tasks[0].ID {
		t.Fatalf("拆单响应结构异常: created=%d tasks=%d id=%d", splitResp.CreatedCount, len(splitResp.Tasks), splitResp.ID)
	}
	for _, tk := range splitResp.Tasks {
		if len(tk.DocTypes) != 1 {
			t.Fatalf("拆单任务 #%d 必须仅包含 1 个 doc_type，实际 %v", tk.ID, tk.DocTypes)
		}
	}
	env.genSvc.WaitAll()

	if env.gitSyncer.calls.Load() != 1 {
		t.Fatalf("SC-02 共享缓存失效: gitSync=%d", env.gitSyncer.calls.Load())
	}
	for _, tk := range splitResp.Tasks {
		detail, err := env.genSvc.GetTaskDetail(context.Background(), tk.ID)
		if err != nil || detail.Status != models.TaskStatusReady {
			t.Fatalf("拆单任务 #%d 未就绪: detail=%+v err=%v", tk.ID, detail, err)
		}
	}

	// 2. 队列满原子保护：InteractiveQueueCap=2 时提交 3 个 doc_types -> 429 QUEUE_FULL 且 DB 零新增
	sched := services.NewTaskScheduler(services.SchedulerConfig{
		MaxConcurrency:      1,
		MaxUserConcurrency:  1,
		InteractiveQueueCap: 2,
		BatchQueueCap:       2,
	})
	sched.Start(context.Background())
	defer sched.Stop()
	env.genSvc.WithGovernance(services.NewActiveLeaseManager(), sched)

	var beforeCount int64
	_ = env.db.Model(&models.GenTask{}).Count(&beforeCount).Error
	reqFull := httptest.NewRequest(http.MethodPost, "/api/tasks/generate", bytes.NewReader(splitBody))
	reqFull.Header.Set("Authorization", "Bearer "+env.ownerTok)
	reqFull.Header.Set("Content-Type", "application/json")
	recFull := httptest.NewRecorder()
	env.router.ServeHTTP(recFull, reqFull)
	if recFull.Code != http.StatusTooManyRequests || !strings.Contains(recFull.Body.String(), handlers.ErrCodeQueueFull) {
		t.Fatalf("队列剩余 < N 时期望 429 QUEUE_FULL，实际 %d (%s)", recFull.Code, recFull.Body.String())
	}
	var afterCount int64
	_ = env.db.Model(&models.GenTask{}).Count(&afterCount).Error
	if afterCount != beforeCount {
		t.Fatalf("队列满拒绝时数据库必须零写入，before=%d after=%d", beforeCount, afterCount)
	}

	// 恢复充足调度器，测试全败任务恢复 + 兄弟非内联 cited_anchors 保留
	schedBig := services.NewTaskScheduler(services.SchedulerConfig{
		MaxConcurrency:      4,
		MaxUserConcurrency:  4,
		InteractiveQueueCap: 32,
		BatchQueueCap:       32,
	})
	schedBig.Start(context.Background())
	defer schedBig.Stop()
	env.genSvc.WithGovernance(services.NewActiveLeaseManager(), schedBig)

	// 3. 模拟全部槽位失败（ALL_SLOTS_FAILED，尚未创建 Document）
	failAllSlots.Store(true)
	cwBody, _ := json.Marshal(map[string]any{
		"repo_id":  env.repo.ID,
		"doc_type": "code-walkthrough",
		"mode":     "regenerate",
	})
	reqFail := httptest.NewRequest(http.MethodPost, "/api/tasks/generate", bytes.NewReader(cwBody))
	reqFail.Header.Set("Authorization", "Bearer "+env.ownerTok)
	reqFail.Header.Set("Content-Type", "application/json")
	recFail := httptest.NewRecorder()
	env.router.ServeHTTP(recFail, reqFail)
	if recFail.Code != http.StatusAccepted {
		t.Fatalf("提交全败测试任务失败: %d %s", recFail.Code, recFail.Body.String())
	}
	var failSubmit services.GenerateTaskSubmitResponse
	_ = json.Unmarshal(recFail.Body.Bytes(), &failSubmit)
	env.genSvc.WaitAll()

	failDetail, err := env.genSvc.GetTaskDetail(context.Background(), failSubmit.ID)
	if err != nil || failDetail.Status != models.TaskStatusFailed || failDetail.ErrorCode != "ALL_SLOTS_FAILED" {
		t.Fatalf("期望 ALL_SLOTS_FAILED，实际 detail=%+v err=%v", failDetail, err)
	}
	if len(failDetail.SlotTasks) < 2 {
		t.Fatalf("期望至少 2 个槽位，实际 %d", len(failDetail.SlotTasks))
	}

	// 解除故障，先重试第 1 个失败槽位 -> 自动建档并把 failed 主任务收敛为 ready
	failAllSlots.Store(false)
	slot1 := failDetail.SlotTasks[0]
	reqRetry1 := httptest.NewRequest(http.MethodPost, fmt.Sprintf("/api/tasks/%d/slots/%d/retry", failSubmit.ID, slot1.ID), nil)
	reqRetry1.Header.Set("Authorization", "Bearer "+env.ownerTok)
	recRetry1 := httptest.NewRecorder()
	env.router.ServeHTTP(recRetry1, reqRetry1)
	if recRetry1.Code != http.StatusAccepted {
		t.Fatalf("全败任务单槽位重试期望 202，实际 %d (%s)", recRetry1.Code, recRetry1.Body.String())
	}
	env.genSvc.WaitAll()

	recoveredDetail, err := env.genSvc.GetTaskDetail(context.Background(), failSubmit.ID)
	if err != nil || recoveredDetail.Status != models.TaskStatusReady || recoveredDetail.ProgressPercent != 100 {
		t.Fatalf("全败任务单槽位重试成功后主任务应收敛为 ready(100%%)，实际 detail=%+v err=%v", recoveredDetail, err)
	}
	var recoveredDocID uint
	for _, st := range recoveredDetail.SlotTasks {
		if st.ID == slot1.ID && st.DocumentID != nil {
			recoveredDocID = *st.DocumentID
		}
	}
	if recoveredDocID == 0 {
		t.Fatalf("全败任务重试建档后应回填 slotTask.DocumentID，实际 slots=%+v", recoveredDetail.SlotTasks)
	}

	// 再重试第 2 个槽位，验证第 1 个槽位在上一修订中的非内联 cited_anchors 仍被完整保留（rev 2）
	slot2 := recoveredDetail.SlotTasks[1]
	reqRetry2 := httptest.NewRequest(http.MethodPost, fmt.Sprintf("/api/tasks/%d/slots/%d/retry", failSubmit.ID, slot2.ID), nil)
	reqRetry2.Header.Set("Authorization", "Bearer "+env.ownerTok)
	recRetry2 := httptest.NewRecorder()
	env.router.ServeHTTP(recRetry2, reqRetry2)
	if recRetry2.Code != http.StatusAccepted {
		t.Fatalf("第 2 槽位重试期望 202，实际 %d (%s)", recRetry2.Code, recRetry2.Body.String())
	}
	env.genSvc.WaitAll()

	docStore := models.NewDocumentStore(env.db)
	_, rev2Evs, err := docStore.GetRevisionWithSections(context.Background(), recoveredDocID, 2)
	if err != nil {
		t.Fatalf("读取 rev 2 证据失败: %v", err)
	}
	foundSiblingAnchor := false
	for _, ev := range rev2Evs {
		if ev.SlotID == slot1.SlotID && strings.Contains(string(ev.EvidencesJSON), "order::OrderService::Pay") {
			foundSiblingAnchor = true
		}
	}
	if !foundSiblingAnchor {
		t.Fatalf("第 2 槽位重试后应无损保留兄弟槽位 %s 的非内联 cited_anchors，实际 evs=%+v", slot1.SlotID, rev2Evs)
	}
}

func TestRetryTaskLifecycleRBACAndKinds(t *testing.T) {
	env := setupM2TestEnv(t, 2)
	env.agentRunner.runDocFn = func(_ context.Context, req agent.DocGenRequest, _ agent.EventHandler) (*agent.DocGenResult, error) {
		slots := make(map[string]agent.SlotOutput, len(req.Slots))
		for _, sl := range req.Slots {
			out := agent.SlotOutput{
				SlotID:   sl.SlotID,
				Markdown: "重试后成功生成的内容 `src/order/order_service.cpp` `order::OrderService::Pay`。",
				CitedAnchors: []verifier.CitedAnchorCandidate{{
					FilePath: "src/order/order_service.cpp",
					FQSymbol: "order::OrderService::Pay",
				}},
			}
			slots[sl.SlotID] = out
			if req.OnSlotCompleted != nil {
				_ = req.OnSlotCompleted(out)
			}
		}
		return &agent.DocGenResult{
			SessionID:   "ses-retry-lifecycle",
			InstanceGen: 1,
			Slots:       slots,
			Usage:       agent.UsageSummary{PromptTokens: 100, CompletionTokens: 40},
		}, nil
	}
	configureMockLLMInDB(t, env, "http://127.0.0.1:0/v1")

	doRetry := func(tok string, taskPath string, payload any) *httptest.ResponseRecorder {
		var bodyReader *bytes.Reader
		if payload != nil {
			b, _ := json.Marshal(payload)
			bodyReader = bytes.NewReader(b)
		} else {
			bodyReader = bytes.NewReader(nil)
		}
		req := httptest.NewRequest(http.MethodPost, fmt.Sprintf("/api/tasks/%s/retry", taskPath), bodyReader)
		req.Header.Set("Authorization", "Bearer "+tok)
		if payload != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		rec := httptest.NewRecorder()
		env.router.ServeHTTP(rec, req)
		return rec
	}

	// 1. 失败单任务重试 -> 202，沿用原范围/文档类型/引擎并执行至 ready
	failedTask := models.GenTask{
		RepoID:       env.repo.ID,
		Subdirectory: "",
		RefName:      "master",
		TaskKind:     models.TaskKindGenerate,
		Engine:       models.EngineNative,
		Priority:     models.TaskPriorityInteractive,
		DocTypesJSON: []byte(`["code-walkthrough"]`),
		Status:       models.TaskStatusFailed,
		ErrorCode:    "LLM_TIMEOUT",
		ErrorMessage: "上游推理超时",
		TriggeredBy:  env.owner.ID,
	}
	if err := env.db.Create(&failedTask).Error; err != nil {
		t.Fatal(err)
	}

	// 非法参数、越权、不存在任务校验
	if recBadID := doRetry(env.ownerTok, "abc", nil); recBadID.Code != http.StatusBadRequest || !strings.Contains(recBadID.Body.String(), handlers.ErrCodeInvalidParam) {
		t.Fatalf("非法 task_id 期望 400 INVALID_PARAM，实际 %d (%s)", recBadID.Code, recBadID.Body.String())
	}
	if recBadMode := doRetry(env.ownerTok, fmt.Sprintf("%d", failedTask.ID), map[string]any{"mode": "invalid"}); recBadMode.Code != http.StatusBadRequest || !strings.Contains(recBadMode.Body.String(), handlers.ErrCodeInvalidParam) {
		t.Fatalf("非法 mode 期望 400 INVALID_PARAM，实际 %d (%s)", recBadMode.Code, recBadMode.Body.String())
	}
	if rec404 := doRetry(env.ownerTok, "999999", nil); rec404.Code != http.StatusNotFound {
		t.Fatalf("不存在任务期望 404，实际 %d", rec404.Code)
	}
	if rec403 := doRetry(env.otherTok, fmt.Sprintf("%d", failedTask.ID), nil); rec403.Code != http.StatusForbidden {
		t.Fatalf("非写权限用户越权重试期望 403，实际 %d (%s)", rec403.Code, rec403.Body.String())
	}

	recRetryFail := doRetry(env.ownerTok, fmt.Sprintf("%d", failedTask.ID), map[string]any{})
	if recRetryFail.Code != http.StatusAccepted {
		t.Fatalf("失败单任务重试期望 202，实际 %d (%s)", recRetryFail.Code, recRetryFail.Body.String())
	}
	var retriedResp services.GenerateTaskSubmitResponse
	if err := json.Unmarshal(recRetryFail.Body.Bytes(), &retriedResp); err != nil {
		t.Fatal(err)
	}
	if retriedResp.ID == failedTask.ID || retriedResp.TaskKind != models.TaskKindGenerate || len(retriedResp.DocTypes) != 1 || retriedResp.DocTypes[0] != "code-walkthrough" {
		t.Fatalf("重试新任务字段不符合预期: %+v", retriedResp)
	}
	env.genSvc.WaitAll()

	retriedDetail, err := env.genSvc.GetTaskDetail(context.Background(), retriedResp.ID)
	if err != nil || retriedDetail.Status != models.TaskStatusReady {
		t.Fatalf("重试任务 #%d 期望执行至 ready，实际 detail=%+v err=%v", retriedResp.ID, retriedDetail, err)
	}

	// 2. 已完成任务重新生成 -> 202，task_kind 为 regenerate
	recRegen := doRetry(env.ownerTok, fmt.Sprintf("%d", retriedDetail.ID), nil)
	if recRegen.Code != http.StatusAccepted {
		t.Fatalf("已完成任务重新生成期望 202，实际 %d (%s)", recRegen.Code, recRegen.Body.String())
	}
	var regenResp services.GenerateTaskSubmitResponse
	if err := json.Unmarshal(recRegen.Body.Bytes(), &regenResp); err != nil {
		t.Fatal(err)
	}
	if regenResp.TaskKind != models.TaskKindRegenerate {
		t.Fatalf("已完成任务重新生成期望 task_kind=regenerate，实际 %s", regenResp.TaskKind)
	}
	env.genSvc.WaitAll()

	// 3. 已取消任务重试 -> 202；运行中/排队中任务重试 -> 409 CONFLICT
	canceledTask := models.GenTask{
		RepoID:       env.repo.ID,
		Subdirectory: "",
		RefName:      "master",
		TaskKind:     models.TaskKindGenerate,
		Engine:       models.EngineNative,
		Priority:     models.TaskPriorityInteractive,
		DocTypesJSON: []byte(`["system-architecture"]`),
		Status:       models.TaskStatusCanceled,
		TriggeredBy:  env.owner.ID,
	}
	runningTask := models.GenTask{
		RepoID:       env.repo.ID,
		Subdirectory: "",
		RefName:      "master",
		TaskKind:     models.TaskKindGenerate,
		Engine:       models.EngineNative,
		Priority:     models.TaskPriorityInteractive,
		DocTypesJSON: []byte(`["system-architecture"]`),
		Status:       models.TaskStatusGenerating,
		TriggeredBy:  env.owner.ID,
	}
	for _, tk := range []*models.GenTask{&canceledTask, &runningTask} {
		if err := env.db.Create(tk).Error; err != nil {
			t.Fatal(err)
		}
	}
	if recRunning := doRetry(env.ownerTok, fmt.Sprintf("%d", runningTask.ID), nil); recRunning.Code != http.StatusConflict {
		t.Fatalf("运行中任务重试期望 409 CONFLICT，实际 %d (%s)", recRunning.Code, recRunning.Body.String())
	}
	recCanceled := doRetry(env.ownerTok, fmt.Sprintf("%d", canceledTask.ID), nil)
	if recCanceled.Code != http.StatusAccepted {
		t.Fatalf("已取消任务重试期望 202，实际 %d (%s)", recCanceled.Code, recCanceled.Body.String())
	}
	env.genSvc.WaitAll()

	// 4. 批量任务部分失败：默认仅重试失败子目录；传 only_failed=false + mode=regenerate 全量重跑原批量范围
	batchParent := models.GenTask{
		RepoID:       env.repo.ID,
		Subdirectory: "",
		RefName:      "master",
		TaskKind:     models.TaskKindBatch,
		Engine:       models.EngineNative,
		Priority:     models.TaskPriorityBatch,
		DocTypesJSON: []byte(`["code-walkthrough"]`),
		Status:       models.TaskStatusReady,
		TriggeredBy:  env.owner.ID,
	}
	if err := env.db.Create(&batchParent).Error; err != nil {
		t.Fatal(err)
	}
	readyChild := models.GenTask{
		ParentTaskID: &batchParent.ID,
		RepoID:       env.repo.ID,
		Subdirectory: "include",
		RefName:      "master",
		TaskKind:     models.TaskKindGenerate,
		Engine:       models.EngineNative,
		Priority:     models.TaskPriorityBatch,
		DocTypesJSON: []byte(`["code-walkthrough"]`),
		Status:       models.TaskStatusReady,
		TriggeredBy:  env.owner.ID,
	}
	failedChild := models.GenTask{
		ParentTaskID: &batchParent.ID,
		RepoID:       env.repo.ID,
		Subdirectory: "src",
		RefName:      "master",
		TaskKind:     models.TaskKindGenerate,
		Engine:       models.EngineNative,
		Priority:     models.TaskPriorityBatch,
		DocTypesJSON: []byte(`["code-walkthrough"]`),
		Status:       models.TaskStatusFailed,
		ErrorCode:    "ALL_SLOTS_FAILED",
		TriggeredBy:  env.owner.ID,
	}
	for _, ch := range []*models.GenTask{&readyChild, &failedChild} {
		if err := env.db.Create(ch).Error; err != nil {
			t.Fatal(err)
		}
	}

	recBatchOnlyFailed := doRetry(env.ownerTok, fmt.Sprintf("%d", batchParent.ID), map[string]any{})
	if recBatchOnlyFailed.Code != http.StatusAccepted {
		t.Fatalf("批量部分失败默认重试期望 202，实际 %d (%s)", recBatchOnlyFailed.Code, recBatchOnlyFailed.Body.String())
	}
	var batchOnlyFailedResp services.GenerateTaskSubmitResponse
	_ = json.Unmarshal(recBatchOnlyFailed.Body.Bytes(), &batchOnlyFailedResp)
	env.genSvc.WaitAll()

	batchOnlyFailedDetail, err := env.genSvc.GetTaskDetail(context.Background(), batchOnlyFailedResp.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(batchOnlyFailedDetail.ChildTasks) != 1 || batchOnlyFailedDetail.ChildTasks[0].Subdirectory != "src" {
		t.Fatalf("批量仅重试失败子任务期望仅包含 src，实际 children=%+v", batchOnlyFailedDetail.ChildTasks)
	}

	recBatchFull := doRetry(env.ownerTok, fmt.Sprintf("%d", batchParent.ID), map[string]any{
		"only_failed": false,
		"mode":        "regenerate",
	})
	if recBatchFull.Code != http.StatusAccepted {
		t.Fatalf("批量全量重跑期望 202，实际 %d (%s)", recBatchFull.Code, recBatchFull.Body.String())
	}
	var batchFullResp services.GenerateTaskSubmitResponse
	_ = json.Unmarshal(recBatchFull.Body.Bytes(), &batchFullResp)
	env.genSvc.WaitAll()

	batchFullDetail, err := env.genSvc.GetTaskDetail(context.Background(), batchFullResp.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(batchFullDetail.ChildTasks) != 2 {
		t.Fatalf("批量全量重跑期望 2 个子任务，实际 %d", len(batchFullDetail.ChildTasks))
	}
	for _, ch := range batchFullDetail.ChildTasks {
		if ch.TaskKind != models.TaskKindRegenerate {
			t.Fatalf("批量全量重跑子任务期望 task_kind=regenerate，实际 %s", ch.TaskKind)
		}
	}

	// 5. 失败的增量刷新任务重试 -> 202，保持 incremental_refresh 并自动剔除当前已锁定槽位
	docStore := models.NewDocumentStore(env.db)
	doc, err := docStore.GetByScope(context.Background(), env.repo.ID, "", "master", "code-walkthrough")
	if err != nil || doc == nil {
		t.Fatalf("查询前置生成文档失败: doc=%+v err=%v", doc, err)
	}
	rev, _, err := docStore.GetRevisionWithSections(context.Background(), doc.ID, doc.CurrentRevisionNo)
	if err != nil {
		t.Fatal(err)
	}
	if err := docStore.UpdateSectionOwnership(context.Background(), doc.ID, rev.ID, "directory_map", models.OwnershipLocked, false); err != nil {
		t.Fatal(err)
	}
	incFailed := models.GenTask{
		RepoID:           env.repo.ID,
		Subdirectory:     "",
		RefName:          "master",
		TaskKind:         models.TaskKindIncrementalRefresh,
		Engine:           models.EngineNative,
		Priority:         models.TaskPriorityInteractive,
		DocTypesJSON:     []byte(`["code-walkthrough"]`),
		TargetDocumentID: &doc.ID,
		TargetSlotsJSON:  []byte(`["directory_map","call_chain_guide"]`),
		Status:           models.TaskStatusFailed,
		ErrorCode:        "ALL_SLOTS_FAILED",
		TriggeredBy:      env.owner.ID,
	}
	if err := env.db.Create(&incFailed).Error; err != nil {
		t.Fatal(err)
	}
	recInc := doRetry(env.ownerTok, fmt.Sprintf("%d", incFailed.ID), nil)
	if recInc.Code != http.StatusAccepted {
		t.Fatalf("增量刷新失败任务重试期望 202，实际 %d (%s)", recInc.Code, recInc.Body.String())
	}
	var incResp services.GenerateTaskSubmitResponse
	_ = json.Unmarshal(recInc.Body.Bytes(), &incResp)
	if incResp.TaskKind != models.TaskKindIncrementalRefresh || incResp.TargetDocumentID == nil || *incResp.TargetDocumentID != doc.ID {
		t.Fatalf("增量刷新重试应保留 task_kind 与 target_document_id: %+v", incResp)
	}
	if len(incResp.TargetSlots) != 1 || incResp.TargetSlots[0] != "call_chain_guide" {
		t.Fatalf("增量刷新重试应剔除已锁定槽位 directory_map，实际 target_slots=%v", incResp.TargetSlots)
	}
	env.genSvc.WaitAll()
}

// TestTaskEventsSSEStreamAndRBAC 验证 ADR-15 新增的 GET /api/tasks/:task_id/events SSE 实时进度流与权限门禁。
func TestTaskEventsSSEStreamAndRBAC(t *testing.T) {
	env := setupM2TestEnv(t, 2)
	configureMockLLMInDB(t, env, "http://127.0.0.1:0/v1")

	body, _ := json.Marshal(map[string]any{
		"repo_id":   env.repo.ID,
		"doc_types": []string{"code-walkthrough"},
	})
	req := httptest.NewRequest(http.MethodPost, "/api/tasks/generate", bytes.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+env.ownerTok)
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	env.router.ServeHTTP(rec, req)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("提交任务失败: %d %s", rec.Code, rec.Body.String())
	}
	var created services.GenTaskDetailVO
	_ = json.Unmarshal(rec.Body.Bytes(), &created)
	env.genSvc.WaitAll()

	// 1. 不存在任务返回 404
	req404 := httptest.NewRequest(http.MethodGet, "/api/tasks/999999/events", nil)
	req404.Header.Set("Authorization", "Bearer "+env.ownerTok)
	rec404 := httptest.NewRecorder()
	env.router.ServeHTTP(rec404, req404)
	if rec404.Code != http.StatusNotFound {
		t.Fatalf("不存在任务订阅 SSE 期望 404，实际 %d", rec404.Code)
	}

	// 2. 合法认证用户订阅终态任务立即回放 snapshot + done 并结束流
	reqSSE := httptest.NewRequest(http.MethodGet, fmt.Sprintf("/api/tasks/%d/events", created.ID), nil)
	reqSSE.Header.Set("Authorization", "Bearer "+env.ownerTok)
	recSSE := httptest.NewRecorder()
	env.router.ServeHTTP(recSSE, reqSSE)
	if recSSE.Code != http.StatusOK {
		t.Fatalf("任务事件 SSE 期望 200，实际 %d (%s)", recSSE.Code, recSSE.Body.String())
	}
	if !strings.Contains(recSSE.Header().Get("Content-Type"), "text/event-stream") {
		t.Fatalf("期望 Content-Type 为 text/event-stream，实际 %q", recSSE.Header().Get("Content-Type"))
	}
	sseBody := recSSE.Body.String()
	if !strings.Contains(sseBody, "event: snapshot") || !strings.Contains(sseBody, "event: succeeded") {
		t.Fatalf("终态任务事件流应包含 snapshot 与 succeeded，实际:\n%s", sseBody)
	}
}

// TestTaskEventsSSEStaysOpenDuringSlotRetry 验证主任务为 ready 但存在活跃重试槽位时 SSE 不提前关闭，结束后推送最新 snapshot 再关闭流。
func TestTaskEventsSSEStaysOpenDuringSlotRetry(t *testing.T) {
	env := setupM2TestEnv(t, 2)
	configureMockLLMInDB(t, env, "http://127.0.0.1:0/v1")

	retryStarted := make(chan struct{})
	releaseRetry := make(chan struct{})
	var mu sync.Mutex
	isRetry := false
	env.agentRunner.mu.Lock()
	env.agentRunner.runDocFn = func(_ context.Context, req agent.DocGenRequest, onEvent agent.EventHandler) (*agent.DocGenResult, error) {
		mu.Lock()
		curRetry := isRetry
		mu.Unlock()
		if curRetry {
			close(retryStarted)
			<-releaseRetry
			if onEvent != nil {
				onEvent(agent.AgentEvent{Type: "tool", ToolName: "read", Summary: "重试读取源码"})
			}
			slots := map[string]agent.SlotOutput{}
			for _, sl := range req.Slots {
				slots[sl.SlotID] = agent.SlotOutput{
					SlotID:   sl.SlotID,
					Markdown: "重试生成后的完整章节正文内容，满足最小字符校验要求。",
				}
			}
			return &agent.DocGenResult{SessionID: "ses-sse-retry", InstanceGen: 1, Slots: slots}, nil
		}
		slots := map[string]agent.SlotOutput{}
		for i, sl := range req.Slots {
			// 故意漏掉最后一个槽位，制造 ready 任务下存在 failed 槽位
			if i == len(req.Slots)-1 {
				continue
			}
			out := agent.SlotOutput{
				SlotID:   sl.SlotID,
				Markdown: "初次生成章节正文内容，满足最小字符校验要求。",
			}
			slots[sl.SlotID] = out
			if req.OnSlotCompleted != nil {
				_ = req.OnSlotCompleted(out)
			}
		}
		return &agent.DocGenResult{SessionID: "ses-sse-init", InstanceGen: 1, Slots: slots}, nil
	}
	env.agentRunner.mu.Unlock()

	body, _ := json.Marshal(map[string]any{
		"repo_id":   env.repo.ID,
		"doc_types": []string{"code-walkthrough"},
	})
	req := httptest.NewRequest(http.MethodPost, "/api/tasks/generate", bytes.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+env.ownerTok)
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	env.router.ServeHTTP(rec, req)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("提交任务失败: %d %s", rec.Code, rec.Body.String())
	}
	var created services.GenTaskDetailVO
	_ = json.Unmarshal(rec.Body.Bytes(), &created)
	env.genSvc.WaitAll()

	detail, err := env.genSvc.GetTaskDetail(context.Background(), created.ID)
	if err != nil {
		t.Fatal(err)
	}
	if detail.Status != models.TaskStatusReady {
		t.Fatalf("期望主任务为 ready，实际 %s", detail.Status)
	}
	var failedSlotID uint
	for _, sl := range detail.SlotTasks {
		if sl.Status == models.SlotTaskFailed {
			failedSlotID = sl.ID
			break
		}
	}
	if failedSlotID == 0 {
		t.Fatalf("未找到失败槽位: %+v", detail.SlotTasks)
	}

	mu.Lock()
	isRetry = true
	mu.Unlock()

	reqRetry := httptest.NewRequest(http.MethodPost, fmt.Sprintf("/api/tasks/%d/slots/%d/retry", created.ID, failedSlotID), nil)
	reqRetry.Header.Set("Authorization", "Bearer "+env.ownerTok)
	recRetry := httptest.NewRecorder()
	env.router.ServeHTTP(recRetry, reqRetry)
	if recRetry.Code != http.StatusAccepted {
		t.Fatalf("触发单槽位重试失败: %d %s", recRetry.Code, recRetry.Body.String())
	}

	select {
	case <-retryStarted:
	case <-time.After(5 * time.Second):
		t.Fatal("等待重试执行开始超时")
	}

	srv := httptest.NewServer(env.router)
	defer srv.Close()

	sseCtx, sseCancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer sseCancel()
	sseReq, err := http.NewRequestWithContext(sseCtx, http.MethodGet, fmt.Sprintf("%s/api/tasks/%d/events", srv.URL, created.ID), nil)
	if err != nil {
		t.Fatal(err)
	}
	sseReq.Header.Set("Authorization", "Bearer "+env.ownerTok)

	sseDone := make(chan string, 1)
	sseErr := make(chan error, 1)
	go func() {
		resp, err := http.DefaultClient.Do(sseReq)
		if err != nil {
			sseErr <- err
			return
		}
		defer func() { _ = resp.Body.Close() }()
		raw, rErr := io.ReadAll(resp.Body)
		if rErr != nil {
			sseErr <- rErr
			return
		}
		sseDone <- string(raw)
	}()

	// 确认 SSE 在重试未结束前不会提前关闭
	select {
	case early := <-sseDone:
		t.Fatalf("存在活跃重试槽位时 SSE 不应提前结束，实际内容:\n%s", early)
	case err := <-sseErr:
		t.Fatalf("SSE 请求异常: %v", err)
	case <-time.After(150 * time.Millisecond):
	}

	close(releaseRetry)
	env.genSvc.WaitAll()

	select {
	case err := <-sseErr:
		t.Fatalf("SSE 读取失败: %v", err)
	case streamOut := <-sseDone:
		if strings.Count(streamOut, "event: snapshot") < 2 {
			t.Fatalf("期望重试完成后再次推送最新 snapshot 再关闭流，实际:\n%s", streamOut)
		}
		if !strings.Contains(streamOut, "event: slot_done") {
			t.Fatalf("期望包含 retry slot_done 事件，实际:\n%s", streamOut)
		}
		if !strings.Contains(streamOut, "event: tool") {
			t.Fatalf("期望包含重试期间的 tool 事件，实际:\n%s", streamOut)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("等待重试完成后 SSE 流正常关闭超时")
	}
}

// TestWave1UserBriefValidationGate4AndRetryInheritance 验证 ADR-16 Wave 1：
// 1. 多选 DocType 传入 feature_design 返 400 INVALID_TASK_PARAM；
// 2. focus_hints 路径穿越返 400 INVALID_PREGEN_PARAM；
// 3. user_brief 含明文凭据返 422 PREGEN_SECRET_BLOCKED（直出与批量全拦截）；
// 4. 合法 user_brief 经 128-bit Nonce 栅栏透传至写作契约头，且 RetryTask 与 RetrySlotTask 100% 继承。
func TestWave1UserBriefValidationGate4AndRetryInheritance(t *testing.T) {
	env := setupM2TestEnv(t, 2)
	configureMockLLMInDB(t, env, "http://127.0.0.1:0/v1")

	var mu sync.Mutex
	var capturedReqs []agent.DocGenRequest
	failLastSlot := true

	env.agentRunner.mu.Lock()
	env.agentRunner.runDocFn = func(_ context.Context, req agent.DocGenRequest, _ agent.EventHandler) (*agent.DocGenResult, error) {
		mu.Lock()
		capturedReqs = append(capturedReqs, req)
		shouldFailLast := failLastSlot && len(req.Slots) > 1
		mu.Unlock()

		slots := map[string]agent.SlotOutput{}
		for i, sl := range req.Slots {
			if shouldFailLast && i == len(req.Slots)-1 {
				continue
			}
			out := agent.SlotOutput{
				SlotID:   sl.SlotID,
				Markdown: "基于聚焦意图生成的完整架构说明内容，覆盖核心链路与边界条件。",
			}
			slots[sl.SlotID] = out
			if req.OnSlotCompleted != nil {
				_ = req.OnSlotCompleted(out)
			}
		}
		return &agent.DocGenResult{SessionID: "ses-w1-brief", InstanceGen: 1, Slots: slots}, nil
	}
	env.agentRunner.mu.Unlock()

	postJSON := func(path string, payload map[string]any) *httptest.ResponseRecorder {
		b, _ := json.Marshal(payload)
		req := httptest.NewRequest(http.MethodPost, path, bytes.NewReader(b))
		req.Header.Set("Authorization", "Bearer "+env.ownerTok)
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		env.router.ServeHTTP(rec, req)
		return rec
	}

	// 1. 多选 DocType + feature_design 返 400 INVALID_TASK_PARAM
	recMulti := postJSON("/api/tasks/generate", map[string]any{
		"repo_id":     env.repo.ID,
		"doc_types":   []string{"code-walkthrough", "system-architecture"},
		"intent_kind": "feature_design",
	})
	if recMulti.Code != http.StatusBadRequest || !strings.Contains(recMulti.Body.String(), "INVALID_TASK_PARAM") {
		t.Fatalf("多选模板传 feature_design 期望 400 INVALID_TASK_PARAM，实际 %d (%s)", recMulti.Code, recMulti.Body.String())
	}

	// 2. focus_hints 路径穿越返 400 INVALID_PREGEN_PARAM
	recBadPath := postJSON("/api/tasks/generate", map[string]any{
		"repo_id":   env.repo.ID,
		"doc_types": []string{"code-walkthrough"},
		"user_brief": map[string]any{
			"goal":        "聚焦分析订单状态机",
			"focus_hints": []string{"../etc/passwd"},
		},
	})
	if recBadPath.Code != http.StatusBadRequest || !strings.Contains(recBadPath.Body.String(), "INVALID_PREGEN_PARAM") {
		t.Fatalf("非法 focus_hints 期望 400 INVALID_PREGEN_PARAM，实际 %d (%s)", recBadPath.Code, recBadPath.Body.String())
	}

	// 3. user_brief 含明文凭据返 422 PREGEN_SECRET_BLOCKED（直出与批量双拦截）
	secretGoal := "连接生产库密码 sk-live-1234567890abcdef1234567890abcdef"
	recSec := postJSON("/api/tasks/generate", map[string]any{
		"repo_id":   env.repo.ID,
		"doc_types": []string{"code-walkthrough"},
		"user_brief": map[string]any{
			"goal": secretGoal,
		},
	})
	if recSec.Code != http.StatusUnprocessableEntity || !strings.Contains(recSec.Body.String(), "PREGEN_SECRET_BLOCKED") {
		t.Fatalf("含明文凭据 user_brief 期望 422 PREGEN_SECRET_BLOCKED，实际 %d (%s)", recSec.Code, recSec.Body.String())
	}
	if strings.Contains(recSec.Body.String(), "sk-live-1234567890abcdef") {
		t.Fatalf("422 响应严禁泄露明文凭据: %s", recSec.Body.String())
	}

	recBatchSec := postJSON("/api/tasks/generate-batch", map[string]any{
		"repo_id":            env.repo.ID,
		"include_repo_scope": true,
		"doc_types":          []string{"code-walkthrough"},
		"user_brief": map[string]any{
			"goal": secretGoal,
		},
	})
	if recBatchSec.Code != http.StatusUnprocessableEntity || !strings.Contains(recBatchSec.Body.String(), "PREGEN_SECRET_BLOCKED") {
		t.Fatalf("批量接口含明文凭据 user_brief 期望 422 PREGEN_SECRET_BLOCKED，实际 %d (%s)", recBatchSec.Code, recBatchSec.Body.String())
	}

	// 4. 合法 user_brief 落库、透传至 Nonce 栅栏上下文，且单槽位重试与任务重试均 100% 继承
	goalText := "聚焦分析订单超时取消与幂等锁实现细节"
	recOK := postJSON("/api/tasks/generate", map[string]any{
		"repo_id":     env.repo.ID,
		"doc_types":   []string{"code-walkthrough"},
		"intent_kind": "feature_design",
		"user_brief": map[string]any{
			"goal":        goalText,
			"constraints": "不改动现有数据库主表结构",
			"non_goals":   "不涉及支付通道内部实现",
			"focus_hints": []string{"src/order.cpp"},
		},
	})
	if recOK.Code != http.StatusAccepted {
		t.Fatalf("合法 user_brief 提交期望 202，实际 %d (%s)", recOK.Code, recOK.Body.String())
	}
	var created services.GenerateTaskSubmitResponse
	if err := json.Unmarshal(recOK.Body.Bytes(), &created); err != nil {
		t.Fatalf("解析响应失败: %v", err)
	}
	if created.IntentKind != "feature_design" || !strings.Contains(string(created.GenerationBrief), goalText) {
		t.Fatalf("响应应回显 intent_kind 与 generation_brief: %+v", created)
	}
	env.genSvc.WaitAll()

	// 校验初次执行收到的 DocGenRequest 含 Nonce 栅栏与目标文案
	mu.Lock()
	if len(capturedReqs) != 1 {
		mu.Unlock()
		t.Fatalf("期望 1 次初始 RunDocument，实际 %d", len(capturedReqs))
	}
	initReq := capturedReqs[0]
	mu.Unlock()
	if initReq.IntentKind != "feature_design" || !strings.Contains(initReq.GenerationBriefContext, goalText) || !strings.Contains(initReq.GenerationBriefContext, "<untrusted_user_input nonce=") {
		t.Fatalf("初始 RunDocument 未透传 Nonce 栅栏 user_brief: intent=%q ctx=%q", initReq.IntentKind, initReq.GenerationBriefContext)
	}

	// 4a. 单槽位重试继承 user_brief 与 intent_kind
	detailReq := httptest.NewRequest(http.MethodGet, fmt.Sprintf("/api/tasks/%d", created.ID), nil)
	detailReq.Header.Set("Authorization", "Bearer "+env.ownerTok)
	detailRec := httptest.NewRecorder()
	env.router.ServeHTTP(detailRec, detailReq)
	var detail services.GenTaskDetailVO
	_ = json.Unmarshal(detailRec.Body.Bytes(), &detail)
	var failedSlotID uint
	for _, sl := range detail.SlotTasks {
		if sl.Status == models.SlotTaskFailed {
			failedSlotID = sl.ID
			break
		}
	}
	if failedSlotID == 0 {
		t.Fatalf("期望存在 1 个失败槽位供重试验证，实际 slots=%+v", detail.SlotTasks)
	}
	mu.Lock()
	failLastSlot = false
	mu.Unlock()
	recSlotRetry := postJSON(fmt.Sprintf("/api/tasks/%d/slots/%d/retry", created.ID, failedSlotID), map[string]any{})
	if recSlotRetry.Code != http.StatusAccepted {
		t.Fatalf("单槽位重试期望 202，实际 %d (%s)", recSlotRetry.Code, recSlotRetry.Body.String())
	}
	env.genSvc.WaitAll()

	// 4b. 整任务重试继承 user_brief 与 intent_kind
	recTaskRetry := postJSON(fmt.Sprintf("/api/tasks/%d/retry", created.ID), map[string]any{})
	if recTaskRetry.Code != http.StatusAccepted {
		t.Fatalf("整任务重试期望 202，实际 %d (%s)", recTaskRetry.Code, recTaskRetry.Body.String())
	}
	env.genSvc.WaitAll()

	mu.Lock()
	defer mu.Unlock()
	if len(capturedReqs) != 3 {
		t.Fatalf("期望累计 3 次 RunDocument（初始 + 单槽位重试 + 整任务重试），实际 %d", len(capturedReqs))
	}
	for idx, r := range capturedReqs {
		if r.IntentKind != "feature_design" || !strings.Contains(r.GenerationBriefContext, goalText) {
			t.Fatalf("第 %d 次 RunDocument 丢失意图继承: intent=%q ctx=%q", idx+1, r.IntentKind, r.GenerationBriefContext)
		}
	}
}
