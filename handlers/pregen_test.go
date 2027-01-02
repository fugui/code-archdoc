package handlers_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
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
	"code-archdoc/models"
	"code-archdoc/pkg/agent"
	"code-archdoc/pkg/publisher"
	"code-archdoc/pkg/verifier"
	"code-archdoc/services"
	commonAudit "code-common/backend/audit"

	"github.com/gin-gonic/gin"
	"gorm.io/datatypes"
)

func setupPreGenTestEnv(t *testing.T, queueCap int) (*m2TestEnv, *models.PreGenSessionStore, *services.PreGenService, *services.ChatService, *services.ResourceReaper, *services.ActiveLeaseManager) {
	t.Helper()
	env := setupM2TestEnv(t, 2)
	configureMockLLMInDB(t, env, "http://127.0.0.1:0/v1")

	leaseMgr := services.NewActiveLeaseManager()
	var sched *services.TaskScheduler
	if queueCap > 0 {
		sched = services.NewTaskScheduler(services.SchedulerConfig{
			MaxConcurrency:      2,
			MaxUserConcurrency:  2,
			InteractiveQueueCap: queueCap,
			BatchQueueCap:       4,
		})
		sched.Start(context.Background())
		t.Cleanup(func() { sched.Stop() })
	}

	preGenStore := models.NewPreGenSessionStore(env.db)
	masterStore := models.NewSharedMasterStore(env.db)
	docTypeStore := models.NewDocTypeStore(env.db)
	docStore := models.NewDocumentStore(env.db)
	snapStore := models.NewSnapshotStore(env.db)
	taskStore := models.NewTaskStore(env.db)
	driftStore := models.NewDriftStore(env.db)
	govStore := models.NewGovernanceStore(env.db)
	chatStore := models.NewChatStore(env.db)

	env.genSvc.WithPreGenRepo(preGenStore)
	if sched != nil {
		env.genSvc.WithGovernance(leaseMgr, sched)
	} else {
		env.genSvc.WithGovernance(leaseMgr, nil)
	}

	rbacSvc := services.NewRBACService(masterStore)
	preGenSvc := services.NewPreGenService(
		preGenStore, masterStore, docTypeStore, docStore, snapStore, taskStore, govStore,
		rbacSvc, env.genSvc, nil, leaseMgr,
	)
	revSvc := services.NewRevisionService(docStore, docTypeStore, masterStore, driftStore, env.snapSvc)
	previewSvc := services.NewSourcePreviewService(docStore, masterStore, env.gitSyncer, t.TempDir())
	publishDir := t.TempDir()
	sink, err := publisher.NewLocalFSPublishSink(publishDir)
	if err != nil {
		t.Fatalf("NewLocalFSPublishSink 失败: %v", err)
	}
	publishSvc := services.NewPublishService(docStore, docTypeStore, masterStore, govStore, sink)
	chatSvc := services.NewChatService(chatStore, docStore, docTypeStore, env.docTypeSvc, govStore, revSvc, env.snapSvc, previewSvc, nil).
		WithTaskRepo(taskStore).
		WithAgentRunner(env.agentRunner)
	reaperSvc := services.NewResourceReaper(services.ReaperConfig{
		SandboxDir: t.TempDir(),
		PublishDir: publishDir,
	}, snapStore, govStore, leaseMgr, sched).
		WithPreGenReaper(preGenStore, taskStore, env.agentRunner)

	driftSvc := services.NewDriftOrchestrator(
		masterStore, docStore, docTypeStore, env.docTypeSvc, driftStore,
		rbacSvc, env.genSvc, leaseMgr, t.TempDir(), 15,
	).WithSnapshotService(env.snapSvc)

	r := gin.New()
	r.Use(commonAudit.Middleware(config.ModuleKey))
	appH := handlers.NewAppHandlers(
		rbacSvc,
		services.NewRepoService(masterStore, docStore, snapStore, taskStore, driftStore, rbacSvc),
		services.NewLLMConfigService(govStore),
		env.docTypeSvc,
		env.genSvc,
	).WithDocumentServices(revSvc, previewSvc, publishSvc).
		WithChatService(chatSvc).
		WithPreGenService(preGenSvc).
		WithGovernanceServices(driftSvc, nil, nil, reaperSvc)
	appH.RegisterRoutes(r, env.db)
	env.router = r

	return env, preGenStore, preGenSvc, chatSvc, reaperSvc, leaseMgr
}

func TestWave2PreGenFullLifecycleDualRBACPatchNoAuditAndThreeStageHandoff(t *testing.T) {
	env, preGenStore, _, _, _, leaseMgr := setupPreGenTestEnv(t, 8)

	env.agentRunner.mu.Lock()
	env.agentRunner.health = agent.HealthStatus{Available: true, InstanceGen: 7}
	var mu sync.Mutex
	chatCallIdx := 0
	var capturedDocReq agent.DocGenRequest
	var capturedStudioChatReq agent.ChatTurnRequest

	env.agentRunner.chatTurnFn = func(_ context.Context, req agent.ChatTurnRequest, onEvent agent.EventHandler) (*agent.ChatTurnResult, error) {
		mu.Lock()
		chatCallIdx++
		idx := chatCallIdx
		mu.Unlock()

		if idx == 1 {
			// 首轮预分析：先推送工具事件，故意返回坏 JSON 触发单次自愈格式修复重试
			if onEvent != nil {
				onEvent(agent.AgentEvent{Type: "tool", ToolName: "grep", Summary: "检索 src/order.cpp"})
				onEvent(agent.AgentEvent{Type: "delta", DeltaText: `{"partial_unclosed_json":`})
			}
			return &agent.ChatTurnResult{
				SessionID:   "ses-pregen-warm",
				InstanceGen: 7,
				PromptMsgID: "pm-1",
				AnswerText:  "这里故意不是合法 JSON",
				Usage:       agent.UsageSummary{PromptTokens: 100, CompletionTokens: 20},
			}, nil
		}
		if idx == 2 {
			// 格式自愈重试返回合法 PreGenAnalyzeOutput（含 2 个问题，其中 q2 将故意不作答以验证自动转 assumptions）
			return &agent.ChatTurnResult{
				SessionID:   "ses-pregen-warm",
				InstanceGen: 7,
				PromptMsgID: "pm-2",
				AnswerText: "```json\n" + `{
					"code_findings":[{"summary":"订单状态机位于 order.cpp","file_path":"src/order.cpp","line_start":1,"line_end":30}],
					"ref_doc_constraints":[],
					"impact_risks":[{"summary":"并发取消竞态","evidence":"src/order.cpp:12"}],
					"questions":[
						{"id":"q1","priority":"core_decision","title":"幂等锁方案","prompt":"选择幂等锁策略","evidence":"src/order.cpp:15","allow_multiple":false,"options":[{"id":"a","label":"分布式锁","reason":"跨实例一致","recommended":true},{"id":"b","label":"本地互斥锁","reason":"低延迟","recommended":false}]},
						{"id":"q2","priority":"boundary","title":"超时重试次数","prompt":"默认最大重试次数","allow_multiple":false,"options":[{"id":"a","label":"3 次指数退避","reason":"稳健默认","recommended":true},{"id":"b","label":"不重试","reason":"快速失败","recommended":false}]}
					]
				}` + "\n```",
				Usage: agent.UsageSummary{PromptTokens: 60, CompletionTokens: 90},
			}, nil
		}
		if idx == 3 {
			// 蓝图汇总返回合法 FrozenBlueprint
			if onEvent != nil {
				onEvent(agent.AgentEvent{Type: "tool", ToolName: "read", Summary: "核对槽位大纲"})
			}
			return &agent.ChatTurnResult{
				SessionID:   "ses-pregen-warm",
				InstanceGen: 7,
				PromptMsgID: "pm-3",
				AnswerText: `{
					"goal":"梳理订单状态机与幂等锁设计",
					"constraints":"不改动主表",
					"non_goals":"不涉及支付通道",
					"decisions":[{"question_id":"q1","question_title":"幂等锁方案","chosen":"分布式锁","evidence":"src/order.cpp:15","is_default_assumption":false}],
					"assumptions":[],
					"slot_outline":[{"slot_id":"directory_map","focus_points":["梳理订单模块目录"]}],
					"proposed_items":[]
				}`,
				Usage: agent.UsageSummary{PromptTokens: 150, CompletionTokens: 110},
			}, nil
		}
		// 第 4 次：Canvas Studio Chat 首次提问 -> 验证从 GenTask 自动回填了温会话种子！
		mu.Lock()
		capturedStudioChatReq = req
		mu.Unlock()
		return &agent.ChatTurnResult{
			SessionID:   req.SessionID,
			InstanceGen: 7,
			PromptMsgID: "pm-studio-1",
			AnswerText:  "已基于同一 OpenCode 温会话完成解答。",
			Usage:       agent.UsageSummary{PromptTokens: 40, CompletionTokens: 25},
		}, nil
	}

	env.agentRunner.runDocFn = func(_ context.Context, req agent.DocGenRequest, _ agent.EventHandler) (*agent.DocGenResult, error) {
		mu.Lock()
		capturedDocReq = req
		mu.Unlock()
		slots := map[string]agent.SlotOutput{}
		for _, sl := range req.Slots {
			out := agent.SlotOutput{
				SlotID:   sl.SlotID,
				Markdown: "基于冻结蓝图与温会话生成的完整章节内容，满足最小字数要求。",
			}
			slots[sl.SlotID] = out
			if req.OnSlotCompleted != nil {
				_ = req.OnSlotCompleted(out)
			}
		}
		return &agent.DocGenResult{
			SessionID:   req.WarmSessionID,
			InstanceGen: 7,
			PromptMsgID: "pm-gen-1",
			Slots:       slots,
		}, nil
	}
	env.agentRunner.mu.Unlock()

	doReq := func(method, path, tok string, payload any) *httptest.ResponseRecorder {
		var body *bytes.Reader
		if payload != nil {
			b, _ := json.Marshal(payload)
			body = bytes.NewReader(b)
		} else {
			body = bytes.NewReader(nil)
		}
		req := httptest.NewRequest(method, path, body)
		req.Header.Set("Authorization", "Bearer "+tok)
		if payload != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		rec := httptest.NewRecorder()
		env.router.ServeHTTP(rec, req)
		return rec
	}

	// 1. POST /api/pregen-sessions 创建草稿（普通用户越权返 403）
	recForb := doReq(http.MethodPost, "/api/pregen-sessions", env.otherTok, map[string]any{
		"repo_id":       env.repo.ID,
		"doc_type_slug": "code-walkthrough",
	})
	if recForb.Code != http.StatusForbidden {
		t.Fatalf("普通用户创建会话期望 403，实际 %d", recForb.Code)
	}

	recCreate := doReq(http.MethodPost, "/api/pregen-sessions", env.ownerTok, map[string]any{
		"repo_id":       env.repo.ID,
		"doc_type_slug": "code-walkthrough",
		"intent_kind":   "reverse_focus",
		"user_brief": map[string]any{
			"goal": "梳理订单状态机与幂等锁实现细节",
		},
	})
	if recCreate.Code != http.StatusCreated {
		t.Fatalf("创建引导共创会话期望 201，实际 %d (%s)", recCreate.Code, recCreate.Body.String())
	}
	var created services.PreGenSessionVO
	_ = json.Unmarshal(recCreate.Body.Bytes(), &created)

	// 2. GET /api/pregen-sessions/active 精确命中草稿
	recActive := doReq(http.MethodGet, fmt.Sprintf("/api/pregen-sessions/active?repo_id=%d&doc_type_slug=code-walkthrough", env.repo.ID), env.ownerTok, nil)
	if recActive.Code != http.StatusOK || !strings.Contains(recActive.Body.String(), fmt.Sprintf(`"id":%d`, created.ID)) {
		t.Fatalf("查询活跃草稿失败: %d %s", recActive.Code, recActive.Body.String())
	}

	// 3. 双态权限切分：未确认态其他非管理员用户 GET /:id 返 403
	recOtherGet := doReq(http.MethodGet, fmt.Sprintf("/api/pregen-sessions/%d", created.ID), env.otherTok, nil)
	if recOtherGet.Code != http.StatusForbidden {
		t.Fatalf("未确认态非创建者访问期望 403，实际 %d", recOtherGet.Code)
	}

	// 4. PATCH /api/pregen-sessions/:id：Gate 4 拦截明文凭据返 422；合法更新免写 commonAudit！
	recPatchSec := doReq(http.MethodPatch, fmt.Sprintf("/api/pregen-sessions/%d", created.ID), env.ownerTok, map[string]any{
		"user_brief": map[string]any{"goal": "secret key sk-live-1234567890abcdef1234567890abcdef"},
	})
	if recPatchSec.Code != http.StatusUnprocessableEntity || !strings.Contains(recPatchSec.Body.String(), "PREGEN_SECRET_BLOCKED") {
		t.Fatalf("PATCH 明文凭据期望 422 PREGEN_SECRET_BLOCKED，实际 %d (%s)", recPatchSec.Code, recPatchSec.Body.String())
	}

	var auditBefore int64
	_ = env.db.Model(&models.SysAuditLog{}).Count(&auditBefore).Error
	recPatch := doReq(http.MethodPatch, fmt.Sprintf("/api/pregen-sessions/%d", created.ID), env.ownerTok, map[string]any{
		"user_brief": map[string]any{
			"goal":        "梳理订单状态机与幂等锁实现细节（更新版）",
			"constraints": "不改动主表",
		},
	})
	if recPatch.Code != http.StatusOK {
		t.Fatalf("PATCH 暂存草稿期望 200，实际 %d (%s)", recPatch.Code, recPatch.Body.String())
	}
	time.Sleep(50 * time.Millisecond)
	var auditAfter int64
	_ = env.db.Model(&models.SysAuditLog{}).Count(&auditAfter).Error
	if auditAfter != auditBefore {
		t.Fatalf("ADR-16 要求 PATCH 防抖暂存免写 commonAudit，期望计数保持 %d，实际 %d", auditBefore, auditAfter)
	}

	// 5. POST /:id/analyze SSE：校验无原始 JSON delta 泄露、自动单次格式自愈重试、人工等待态租约计数为 0
	recAnalyze := doReq(http.MethodPost, fmt.Sprintf("/api/pregen-sessions/%d/analyze", created.ID), env.ownerTok, map[string]any{})
	if recAnalyze.Code != http.StatusOK {
		t.Fatalf("analyze SSE 期望 200，实际 %d (%s)", recAnalyze.Code, recAnalyze.Body.String())
	}
	sseBody := recAnalyze.Body.String()
	if !strings.Contains(sseBody, "event: stage") || !strings.Contains(sseBody, "event: tool_call") ||
		!strings.Contains(sseBody, "event: result") || !strings.Contains(sseBody, "event: done") {
		t.Fatalf("analyze SSE 缺少标准事件帧:\n%s", sseBody)
	}
	if strings.Contains(sseBody, "partial_unclosed_json") {
		t.Fatalf("analyze SSE 严禁向前端透传未闭合 JSON delta:\n%s", sseBody)
	}
	if leaseMgr.IsRepoActive(env.repo.ID) {
		t.Fatal("人工等待态 awaiting_answers 严禁持有 ActiveLeaseManager 租约")
	}

	// 6. POST /:id/synthesize SSE：仅答 q1，验证未答 q2 自动转 assumptions[]，人工等待态租约严格为 0
	recSynth := doReq(http.MethodPost, fmt.Sprintf("/api/pregen-sessions/%d/synthesize", created.ID), env.ownerTok, map[string]any{
		"answers": []map[string]any{
			{"question_id": "q1", "selected_option_ids": []string{"a"}},
		},
	})
	if recSynth.Code != http.StatusOK || !strings.Contains(recSynth.Body.String(), "event: result") || !strings.Contains(recSynth.Body.String(), "超时重试次数") {
		t.Fatalf("synthesize SSE 期望包含自动生成的未答假设，实际 %d:\n%s", recSynth.Code, recSynth.Body.String())
	}
	if leaseMgr.IsRepoActive(env.repo.ID) {
		t.Fatal("人工等待态 blueprint_ready 严禁持有 ActiveLeaseManager 租约")
	}

	// 7. POST /:id/confirm (202) + 二次重复调用强幂等返回同一 task_id
	recConfirm1 := doReq(http.MethodPost, fmt.Sprintf("/api/pregen-sessions/%d/confirm", created.ID), env.ownerTok, map[string]any{})
	if recConfirm1.Code != http.StatusAccepted {
		t.Fatalf("confirm 期望 202，实际 %d (%s)", recConfirm1.Code, recConfirm1.Body.String())
	}
	var confirmVO1 services.PreGenConfirmVO
	_ = json.Unmarshal(recConfirm1.Body.Bytes(), &confirmVO1)
	if confirmVO1.Task.ID == 0 || confirmVO1.Session.Status != models.PreGenStatusConfirmed {
		t.Fatalf("confirm 响应异常: %+v", confirmVO1)
	}

	recConfirm2 := doReq(http.MethodPost, fmt.Sprintf("/api/pregen-sessions/%d/confirm", created.ID), env.ownerTok, map[string]any{})
	if recConfirm2.Code != http.StatusAccepted {
		t.Fatalf("重复 confirm 幂等调用期望 202，实际 %d (%s)", recConfirm2.Code, recConfirm2.Body.String())
	}
	var confirmVO2 services.PreGenConfirmVO
	_ = json.Unmarshal(recConfirm2.Body.Bytes(), &confirmVO2)
	if confirmVO2.Task.ID != confirmVO1.Task.ID {
		t.Fatalf("重复 confirm 必须幂等返回同一任务 #%d，实际 #%d", confirmVO1.Task.ID, confirmVO2.Task.ID)
	}

	// confirmed 态禁止 cancel（409），且允许普通审阅人只读查询 GET /:id（200）
	recCancelConfirmed := doReq(http.MethodPost, fmt.Sprintf("/api/pregen-sessions/%d/cancel", created.ID), env.ownerTok, nil)
	if recCancelConfirmed.Code != http.StatusConflict {
		t.Fatalf("confirmed 会话取消期望 409，实际 %d", recCancelConfirmed.Code)
	}
	recOtherConfirmed := doReq(http.MethodGet, fmt.Sprintf("/api/pregen-sessions/%d", created.ID), env.otherTok, nil)
	if recOtherConfirmed.Code != http.StatusOK {
		t.Fatalf("confirmed 会话对审阅人只读开放期望 200，实际 %d (%s)", recOtherConfirmed.Code, recOtherConfirmed.Body.String())
	}

	env.genSvc.WaitAll()

	// 8. 验证第 1→2 段温会话交接与 GenTask.InstanceGen 持久化
	mu.Lock()
	docReq := capturedDocReq
	mu.Unlock()
	if docReq.WarmSessionID != "ses-pregen-warm" || !docReq.SkipWorkspaceBootstrap {
		t.Fatalf("第 1→2 段未触发温会话交接: warmID=%q skip=%v", docReq.WarmSessionID, docReq.SkipWorkspaceBootstrap)
	}
	var dbTask models.GenTask
	_ = env.db.First(&dbTask, confirmVO1.Task.ID).Error
	if dbTask.InstanceGen != 7 || dbTask.AgentSessionID != "ses-pregen-warm" {
		t.Fatalf("GenTask 应持久化 instance_gen=7 与 agent_session_id，实际 gen=%d sid=%q", dbTask.InstanceGen, dbTask.AgentSessionID)
	}

	// 9. 验证第 2→3 段：Canvas Studio 首次发起 Ask 自动从 GenTask 回填温会话种子！
	var doc models.Document
	if err := env.db.Where("repo_id = ? AND doc_type_slug = ?", env.repo.ID, "code-walkthrough").First(&doc).Error; err != nil {
		t.Fatalf("查询生成文档失败: %v", err)
	}
	recChat := doReq(http.MethodPost, fmt.Sprintf("/api/documents/%d/chat/refine", doc.ID), env.ownerTok, map[string]any{
		"mode":             "ask",
		"scope_type":       "global",
		"base_revision_no": doc.CurrentRevisionNo,
		"prompt":           "请解释幂等锁为什么选分布式锁",
	})
	if recChat.Code != http.StatusOK {
		t.Fatalf("Canvas Studio Ask 期望 200，实际 %d (%s)", recChat.Code, recChat.Body.String())
	}
	mu.Lock()
	studioReq := capturedStudioChatReq
	mu.Unlock()
	if studioReq.SessionID != "ses-pregen-warm" || studioReq.InstanceGen != 7 {
		t.Fatalf("第 2→3 段未从 GenTask 回填温会话种子至 ChatSession: sid=%q gen=%d", studioReq.SessionID, studioReq.InstanceGen)
	}

	// 验证 LLMUsageLog 记录了 pregen_analyze 与 pregen_synthesize 两阶段
	var analyzeLogs, synthLogs int64
	_ = env.db.Model(&models.LLMUsageLog{}).Where("stage = ?", "pregen_analyze").Count(&analyzeLogs).Error
	_ = env.db.Model(&models.LLMUsageLog{}).Where("stage = ?", "pregen_synthesize").Count(&synthLogs).Error
	if analyzeLogs < 1 || synthLogs < 1 {
		t.Fatalf("期望记录 pregen_analyze (%d) 与 pregen_synthesize (%d) 用量流水", analyzeLogs, synthLogs)
	}
	_ = preGenStore
}

func TestWave2PreGenOptimisticLockRound2PreserveAndReaperThreeCleanups(t *testing.T) {
	env, preGenStore, _, _, reaperSvc, _ := setupPreGenTestEnv(t, 4)

	// 1. 构造一个已完成 Round 1 的会话，模拟 Round 2 失败时保留 Round 1 成果并回退 awaiting_answers
	round1JSON, _ := json.Marshal([]agent.PreGenRound{{
		Round: 1,
		Questions: []agent.PreGenQuestion{{
			ID: "q1", Priority: "core_decision", Title: "Round 1 问题", Prompt: "选择方案",
			Options: []agent.PreGenOption{{ID: "a", Label: "A", Recommended: true}, {ID: "b", Label: "B"}},
		}},
		Answers: []agent.PreGenAnswer{{QuestionID: "q1", SelectedOptionIDs: []string{"a"}}},
	}})
	sess := &models.PreGenSession{
		RepoID:         env.repo.ID,
		Subdirectory:   "",
		RefName:        env.repo.Branch,
		DocTypeSlug:    "code-walkthrough",
		Mode:           models.TaskKindGenerate,
		IntentKind:     models.IntentKindReverseFocus,
		Status:         models.PreGenStatusAwaitingAnswers,
		RoundCount:     1,
		MaxRounds:      2,
		UserBriefJSON:  datatypes.JSON(`{"goal":"这是一段用于测试 Round 2 失败保护的完整目标描述"}`),
		RoundsJSON:     datatypes.JSON(round1JSON),
		CreatedBy:      env.owner.ID,
		LastActivityAt: time.Now(),
		ExpiresAt:      time.Now().Add(7 * 24 * time.Hour),
	}
	if err := preGenStore.Create(context.Background(), sess); err != nil {
		t.Fatalf("创建测试会话失败: %v", err)
	}

	var calls atomic.Int32
	env.agentRunner.mu.Lock()
	env.agentRunner.chatTurnFn = func(_ context.Context, _ agent.ChatTurnRequest, _ agent.EventHandler) (*agent.ChatTurnResult, error) {
		calls.Add(1)
		return nil, fmt.Errorf("simulated upstream timeout")
	}
	env.agentRunner.mu.Unlock()

	req := httptest.NewRequest(http.MethodPost, fmt.Sprintf("/api/pregen-sessions/%d/analyze", sess.ID), bytes.NewReader([]byte(`{}`)))
	req.Header.Set("Authorization", "Bearer "+env.ownerTok)
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	env.router.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "event: error") {
		t.Fatalf("Round 2 失败应返回 SSE error 帧，实际 %d (%s)", rec.Code, rec.Body.String())
	}

	afterR2Fail, _ := preGenStore.GetByID(context.Background(), sess.ID)
	if afterR2Fail.Status != models.PreGenStatusAwaitingAnswers || afterR2Fail.RoundCount != 1 {
		t.Fatalf("Round 2 失败必须无损回退 awaiting_answers 且保持 round_count=1，实际 status=%s round=%d", afterR2Fail.Status, afterR2Fail.RoundCount)
	}
	if !strings.Contains(string(afterR2Fail.RoundsJSON), "Round 1 问题") {
		t.Fatalf("Round 2 失败严禁清空 Round 1 成果: %s", string(afterR2Fail.RoundsJSON))
	}

	// 2. 乐观锁防并发重入：状态为 analyzing 时再次请求返回 409 PREGEN_BUSY_CONFLICT
	ok, _ := preGenStore.TransitionPreGenStatus(context.Background(), sess.ID, []string{models.PreGenStatusAwaitingAnswers}, models.PreGenStatusAnalyzing, nil)
	if !ok {
		t.Fatal("前置切入 analyzing 失败")
	}
	reqConflict := httptest.NewRequest(http.MethodPost, fmt.Sprintf("/api/pregen-sessions/%d/analyze", sess.ID), bytes.NewReader([]byte(`{}`)))
	reqConflict.Header.Set("Authorization", "Bearer "+env.ownerTok)
	reqConflict.Header.Set("Content-Type", "application/json")
	recConflict := httptest.NewRecorder()
	env.router.ServeHTTP(recConflict, reqConflict)
	if recConflict.Code != http.StatusConflict || !strings.Contains(recConflict.Body.String(), "PREGEN_BUSY_CONFLICT") {
		t.Fatalf("并发重入期望 409 PREGEN_BUSY_CONFLICT，实际 %d (%s)", recConflict.Code, recConflict.Body.String())
	}

	// 3. ResourceReaper 三项保底清理验证（严禁过期 confirmed！）
	now := time.Now()
	old8Days := now.Add(-8 * 24 * time.Hour)
	old3Hours := now.Add(-3 * time.Hour)
	old10Min := now.Add(-10 * time.Minute)

	// 3a. 崩溃僵尸轮次 (analyzing, round=1, 10m ago) -> 回退 awaiting_answers
	stuckR1 := &models.PreGenSession{
		RepoID: env.repo.ID, DocTypeSlug: "code-walkthrough", Status: models.PreGenStatusAnalyzing,
		RoundCount: 1, MaxRounds: 2, CreatedBy: env.owner.ID, LastActivityAt: old10Min, ExpiresAt: now.Add(time.Hour),
	}
	_ = preGenStore.Create(context.Background(), stuckR1)

	// 3b. 空闲 3h 的草稿会话带 agent_session_id -> 调用 DeleteSession 并清空列
	idleSess := &models.PreGenSession{
		RepoID: env.repo.ID, DocTypeSlug: "code-walkthrough", Status: models.PreGenStatusAwaitingAnswers,
		AgentSessionID: "ses-idle-reap", CreatedBy: env.owner.ID, LastActivityAt: old3Hours, ExpiresAt: now.Add(time.Hour),
	}
	_ = preGenStore.Create(context.Background(), idleSess)

	// 3c. 超过 7 天的未确认草稿 -> 标记 expired
	expiredDraft := &models.PreGenSession{
		RepoID: env.repo.ID, DocTypeSlug: "code-walkthrough", Status: models.PreGenStatusBlueprintReady,
		CreatedBy: env.owner.ID, LastActivityAt: old8Days, ExpiresAt: old8Days,
	}
	_ = preGenStore.Create(context.Background(), expiredDraft)

	// 3d. 超过 7 天的 confirmed 永久血缘档案（含旧 agent_session_id）-> 仅清空内存会话 ID，严禁标为 expired！
	confirmedOld := &models.PreGenSession{
		RepoID: env.repo.ID, DocTypeSlug: "code-walkthrough", Status: models.PreGenStatusConfirmed,
		AgentSessionID: "ses-confirmed-old", CreatedBy: env.owner.ID, LastActivityAt: old8Days, ExpiresAt: old8Days,
	}
	_ = preGenStore.Create(context.Background(), confirmedOld)

	stats := reaperSvc.ReapPreGenSessions(context.Background(), now)
	if stats.RecoveredStuck < 1 || stats.DeletedIdleSessions < 2 || stats.ExpiredDraftSessions < 1 {
		t.Fatalf("ReapPreGenSessions 清理统计不符合预期: %+v", stats)
	}

	gotStuck, _ := preGenStore.GetByID(context.Background(), stuckR1.ID)
	if gotStuck.Status != models.PreGenStatusAwaitingAnswers {
		t.Fatalf("round=1 僵尸轮次应回退 awaiting_answers，实际 %s", gotStuck.Status)
	}
	gotIdle, _ := preGenStore.GetByID(context.Background(), idleSess.ID)
	if gotIdle.AgentSessionID != "" {
		t.Fatalf("空闲 3h 会话应清空 agent_session_id，实际 %q", gotIdle.AgentSessionID)
	}
	gotExp, _ := preGenStore.GetByID(context.Background(), expiredDraft.ID)
	if gotExp.Status != models.PreGenStatusExpired {
		t.Fatalf("超 7 天未确认草稿应标为 expired，实际 %s", gotExp.Status)
	}
	gotConf, _ := preGenStore.GetByID(context.Background(), confirmedOld.ID)
	if gotConf.Status != models.PreGenStatusConfirmed {
		t.Fatalf("ADR-16 红线：confirmed 历史立项档案严禁被标为 expired，实际 %s", gotConf.Status)
	}
	if gotConf.AgentSessionID != "" {
		t.Fatalf("confirmed 终态超 2h 应回收内存 agent_session_id，实际 %q", gotConf.AgentSessionID)
	}
}

func copyDirRecursiveForTest(t *testing.T, src, dst string) {
	t.Helper()
	if err := filepath.Walk(src, func(p string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, p)
		if err != nil {
			return err
		}
		target := filepath.Join(dst, rel)
		if info.IsDir() {
			return os.MkdirAll(target, 0o755)
		}
		data, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		return os.WriteFile(target, data, 0o644)
	}); err != nil {
		t.Fatalf("复制测试夹具目录失败: %v", err)
	}
}

func TestWave3FeatureDesignLineageManualEditPublishAndAutoPromote(t *testing.T) {
	env, _, _, _, _, _ := setupPreGenTestEnv(t, 8)
	// 使用独立临时代码夹具目录，以便测试末尾写入真实新文件验证“编码落地自动转正”
	fixtureCopy := t.TempDir()
	copyDirRecursiveForTest(t, env.gitSyncer.fixtureDir, fixtureCopy)
	env.gitSyncer.fixtureDir = fixtureCopy

	doJSON := func(r *gin.Engine, method, path, tok string, payload any) *httptest.ResponseRecorder {
		var body *bytes.Reader
		if payload != nil {
			b, _ := json.Marshal(payload)
			body = bytes.NewReader(b)
		} else {
			body = bytes.NewReader(nil)
		}
		req := httptest.NewRequest(method, path, body)
		req.Header.Set("Authorization", "Bearer "+tok)
		if payload != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)
		return rec
	}

	// 1. 验证 GET /api/doc-types 全栈穿透 feature-design 的 3 个新增元数据字段
	wDT := doJSON(env.router, http.MethodGet, "/api/doc-types?active=true", env.ownerTok, nil)
	if wDT.Code != http.StatusOK {
		t.Fatalf("GET /api/doc-types 失败: %d %s", wDT.Code, wDT.Body.String())
	}
	var dtResp struct {
		Items []services.DocTypeSummaryVO `json:"items"`
	}
	_ = json.Unmarshal(wDT.Body.Bytes(), &dtResp)
	var fdMeta *services.DocTypeSummaryVO
	for i := range dtResp.Items {
		if dtResp.Items[i].Slug == "feature-design" {
			fdMeta = &dtResp.Items[i]
			break
		}
	}
	if fdMeta == nil {
		t.Fatalf("GET /api/doc-types 未找到内置模板 feature-design")
	}
	if fdMeta.DefaultIntentKind != models.IntentKindFeatureDesign ||
		fdMeta.DefaultInteractionMode != "guided" ||
		!fdMeta.ExcludeFromBaselineCoverage ||
		fdMeta.Category != "方案设计" ||
		fdMeta.ShortName != "特性设计" {
		t.Fatalf("feature-design 元数据穿透不正确: %+v", fdMeta)
	}

	// 2. 创建 feature-design 前置会话 -> 预分析 -> 汇总含 proposed_items 蓝图 -> 确认生成
	env.agentRunner.mu.Lock()
	env.agentRunner.health = agent.HealthStatus{Available: true, InstanceGen: 11}
	chatIdx := 0
	env.agentRunner.chatTurnFn = func(_ context.Context, req agent.ChatTurnRequest, _ agent.EventHandler) (*agent.ChatTurnResult, error) {
		chatIdx++
		if chatIdx == 1 {
			return &agent.ChatTurnResult{
				SessionID:   "ses-fd-w3",
				InstanceGen: 11,
				AnswerText: `{
					"code_findings":[{"summary":"订单服务主入口","file_path":"src/order/order_service.cpp","line_start":1,"line_end":20}],
					"ref_doc_constraints":[],
					"impact_risks":[{"summary":"急停联动需兼顾既有 CreateOrder"}],
					"questions":[{"id":"q1","priority":"core_decision","title":"急停状态持久化","prompt":"急停状态是否落库","allow_multiple":false,"options":[{"id":"a","label":"内存态+事件审计","reason":"低延迟","recommended":true},{"id":"b","label":"数据库同步落库","reason":"强一致","recommended":false}]}]
				}`,
			}, nil
		}
		return &agent.ChatTurnResult{
			SessionID:   "ses-fd-w3",
			InstanceGen: 11,
			AnswerText: `{
				"goal":"新增急停协调器 EstopCoordinator",
				"constraints":"保持 OrderService 向后兼容",
				"non_goals":"不改数据库表结构",
				"decisions":[{"question_id":"q1","question_title":"急停状态持久化","chosen":"内存态+事件审计","is_default_assumption":false}],
				"assumptions":[],
				"slot_outline":[{"slot_id":"design_and_contracts","focus_points":["定义 EstopCoordinator 接口与状态机"]}],
				"proposed_items":[
					{"file_path":"include/order/estop_coordinator.h","symbol_kind":"class","fq_symbol":"order::EstopCoordinator","note":"新增急停协调器头文件"}
				]
			}`,
		}, nil
	}
	env.agentRunner.runDocFn = func(_ context.Context, req agent.DocGenRequest, _ agent.EventHandler) (*agent.DocGenResult, error) {
		slots := make(map[string]agent.SlotOutput, len(req.Slots))
		for _, sl := range req.Slots {
			md := fmt.Sprintf("本章节说明 %s，基于现有 `src/order/order_service.cpp` 设计。", sl.Title)
			var cands []verifier.CitedAnchorCandidate
			cands = append(cands, verifier.CitedAnchorCandidate{
				Scope:    "module",
				FilePath: "src/order/order_service.cpp",
			})
			if sl.SlotID == "design_and_contracts" {
				md = "现有入口位于 `src/order/order_service.cpp`，拟新增契约文件 `include/order/estop_coordinator.h` 定义 `order::EstopCoordinator`。\n\n```mermaid\nflowchart TD\n  A[OrderService] --> B[EstopCoordinator]\n  B --> C[BroadcastStop]\n```\n"
				cands = append(cands, verifier.CitedAnchorCandidate{
					Scope:      "proposed",
					FilePath:   "include/order/estop_coordinator.h",
					SymbolKind: "class",
					FQSymbol:   "order::EstopCoordinator",
				})
			}
			out := agent.SlotOutput{
				SlotID:       sl.SlotID,
				Markdown:     md,
				CitedAnchors: cands,
			}
			slots[sl.SlotID] = out
			if req.OnSlotCompleted != nil {
				_ = req.OnSlotCompleted(out)
			}
		}
		return &agent.DocGenResult{
			SessionID:   "ses-fd-w3",
			InstanceGen: 11,
			Slots:       slots,
		}, nil
	}
	env.agentRunner.mu.Unlock()

	wCreate := doJSON(env.router, http.MethodPost, "/api/pregen-sessions", env.ownerTok, map[string]any{
		"repo_id":       env.repo.ID,
		"subdirectory":  "",
		"ref_name":      "master",
		"doc_type_slug": "feature-design",
		"intent_kind":   "feature_design",
		"user_brief":    map[string]any{"goal": "为订单服务新增多轴急停联动保护与协调器接口"},
	})
	if wCreate.Code != http.StatusCreated {
		t.Fatalf("创建 feature-design 会话失败: %d %s", wCreate.Code, wCreate.Body.String())
	}
	var sessVO services.PreGenSessionVO
	_ = json.Unmarshal(wCreate.Body.Bytes(), &sessVO)

	wAna := doJSON(env.router, http.MethodPost, fmt.Sprintf("/api/pregen-sessions/%d/analyze", sessVO.ID), env.ownerTok, map[string]any{})
	if wAna.Code != http.StatusOK || !strings.Contains(wAna.Body.String(), "event: result") {
		t.Fatalf("analyze 失败: %d %s", wAna.Code, wAna.Body.String())
	}
	wSyn := doJSON(env.router, http.MethodPost, fmt.Sprintf("/api/pregen-sessions/%d/synthesize", sessVO.ID), env.ownerTok, map[string]any{
		"answers": []map[string]any{{"question_id": "q1", "selected_option_ids": []string{"a"}}},
	})
	if wSyn.Code != http.StatusOK || !strings.Contains(wSyn.Body.String(), "event: result") {
		t.Fatalf("synthesize 失败: %d %s", wSyn.Code, wSyn.Body.String())
	}
	wConf := doJSON(env.router, http.MethodPost, fmt.Sprintf("/api/pregen-sessions/%d/confirm", sessVO.ID), env.ownerTok, map[string]any{})
	if wConf.Code != http.StatusAccepted {
		t.Fatalf("confirm 失败: %d %s", wConf.Code, wConf.Body.String())
	}
	var confResp services.PreGenConfirmVO
	_ = json.Unmarshal(wConf.Body.Bytes(), &confResp)
	waitTaskDone(t, env.db, confResp.Task.ID)

	// 查询生成的 feature-design 文档并校验 v1 血缘、proposed_design 证据与 can_approve
	var docRow models.Document
	if err := env.db.Where("repo_id = ? AND doc_type_slug = ?", env.repo.ID, "feature-design").First(&docRow).Error; err != nil {
		t.Fatalf("未找到生成的 feature-design 文档: %v", err)
	}
	wDoc := doJSON(env.router, http.MethodGet, fmt.Sprintf("/api/documents/%d", docRow.ID), env.ownerTok, nil)
	if wDoc.Code != http.StatusOK {
		t.Fatalf("GET /api/documents/%d 失败: %d %s", docRow.ID, wDoc.Code, wDoc.Body.String())
	}
	var docVO services.DocumentDetailVO
	_ = json.Unmarshal(wDoc.Body.Bytes(), &docVO)
	if !docVO.ViewingRevision.CanApprove || !docVO.ViewingRevision.VerifierPassed {
		t.Fatalf("feature-design 首次生成应通过 Verifier 且可审批，实际 report=%+v", docVO.ViewingRevision.VerifierReport)
	}
	if docVO.ViewingRevision.PreGenSessionID == nil || *docVO.ViewingRevision.PreGenSessionID != sessVO.ID {
		t.Fatalf("v1 修订缺少 PreGenSessionID 血缘: got=%v want=%d", docVO.ViewingRevision.PreGenSessionID, sessVO.ID)
	}
	if docVO.ViewingRevision.IntentKind != models.IntentKindFeatureDesign {
		t.Fatalf("v1 修订 IntentKind 应为 feature_design，实际 %q", docVO.ViewingRevision.IntentKind)
	}
	if len(docVO.ViewingRevision.ProposedItems) != 1 || docVO.ViewingRevision.ProposedItems[0].FilePath != "include/order/estop_coordinator.h" {
		t.Fatalf("v1 修订 ProposedItems 持久化不正确: %+v", docVO.ViewingRevision.ProposedItems)
	}
	foundProposedAnchor := false
	for _, sec := range docVO.Sections {
		if sec.SlotID != "design_and_contracts" {
			continue
		}
		for _, ev := range sec.Evidences {
			if ev.FilePath == "include/order/estop_coordinator.h" && ev.EvidenceLevel == verifier.EvidenceLevelProposedDesign {
				foundProposedAnchor = true
			}
		}
	}
	if !foundProposedAnchor {
		t.Fatalf("v1 design_and_contracts 应包含 evidence_level=proposed_design 锚点")
	}

	// 3. 二次手工直编（刻意不带 [拟新增] 前缀）-> 验证 RevisionService 自动继承血缘且不误报 file_not_found
	wEdit := doJSON(env.router, http.MethodPut, fmt.Sprintf("/api/documents/%d/sections/design_and_contracts", docRow.ID), env.ownerTok, map[string]any{
		"base_revision_no": docVO.ViewingRevision.RevisionNo,
		"markdown":         "手工审校补充：复用 `src/order/order_service.cpp`，并在 `include/order/estop_coordinator.h` 中扩展急停广播接口。\n\n```mermaid\nflowchart TD\n  A[OrderService] --> B[EstopCoordinator]\n  B --> C[BroadcastStop]\n```\n",
		"change_summary":   "手工补充急停细节",
	})
	if wEdit.Code != http.StatusOK {
		t.Fatalf("PUT 手工直编失败: %d %s", wEdit.Code, wEdit.Body.String())
	}
	var editedVO services.DocumentDetailVO
	_ = json.Unmarshal(wEdit.Body.Bytes(), &editedVO)
	if !editedVO.ViewingRevision.CanApprove {
		t.Fatalf("手工直编后应因血缘继承保持 can_approve=true，实际 report=%+v", editedVO.ViewingRevision.VerifierReport)
	}
	if editedVO.ViewingRevision.PreGenSessionID == nil || *editedVO.ViewingRevision.PreGenSessionID != sessVO.ID {
		t.Fatalf("手工直编后丢失 PreGenSessionID 血缘: %v", editedVO.ViewingRevision.PreGenSessionID)
	}
	if editedVO.ViewingRevision.IntentKind != models.IntentKindFeatureDesign || len(editedVO.ViewingRevision.ProposedItems) != 1 {
		t.Fatalf("手工直编后丢失 IntentKind/ProposedItems: intent=%s items=%+v", editedVO.ViewingRevision.IntentKind, editedVO.ViewingRevision.ProposedItems)
	}

	// 4. 定稿发布与导出 Markdown：验证 doc_kind=proposal 且拟新增文件不改写为 404 深链
	wPub := doJSON(env.router, http.MethodPost, fmt.Sprintf("/api/documents/%d/publish", docRow.ID), env.ownerTok, map[string]any{})
	if wPub.Code != http.StatusOK {
		t.Fatalf("POST /publish 失败: %d %s", wPub.Code, wPub.Body.String())
	}
	wExp := doJSON(env.router, http.MethodGet, fmt.Sprintf("/api/documents/%d/export?format=markdown", docRow.ID), env.ownerTok, nil)
	if wExp.Code != http.StatusOK {
		t.Fatalf("GET /export 失败: %d %s", wExp.Code, wExp.Body.String())
	}
	exportedMD := wExp.Body.String()
	if !strings.Contains(exportedMD, `doc_kind: "proposal"`) && !strings.Contains(exportedMD, "doc_kind: proposal") {
		t.Fatalf("feature-design 发布 Frontmatter 应映射 doc_kind=proposal，实际:\n%s", exportedMD[:min(len(exportedMD), 600)])
	}
	if !strings.Contains(exportedMD, "file=src/order/order_service.cpp") && !strings.Contains(exportedMD, "file=src%2Forder%2Forder_service.cpp") {
		t.Fatalf("真实源码文件 src/order/order_service.cpp 应改写为源码深链，实际:\n%s", exportedMD)
	}
	if strings.Contains(exportedMD, "file=include/order/estop_coordinator.h") || strings.Contains(exportedMD, "file=include%2Forder%2Festop_coordinator.h") {
		t.Fatalf("拟新增文件 include/order/estop_coordinator.h 严禁改写为 404 源码深链，实际:\n%s", exportedMD)
	}

	// 5. 编码落地后增量刷新：真实文件已创建 -> 自动从 proposed_design 转正为 text_match / file_exists
	newHeader := filepath.Join(fixtureCopy, "include", "order", "estop_coordinator.h")
	if err := os.WriteFile(newHeader, []byte("namespace order {\nclass EstopCoordinator {\npublic:\n  void BroadcastStop();\n};\n}\n"), 0o644); err != nil {
		t.Fatalf("写入新代码文件失败: %v", err)
	}
	env.gitSyncer.commitSHA = "c2c3c4c5c6c7c8c9c0c1c2c3c4c5c6c7c8c9c0c1"

	wInc := doJSON(env.router, http.MethodPost, fmt.Sprintf("/api/documents/%d/incremental-refresh", docRow.ID), env.ownerTok, map[string]any{
		"slot_ids": []string{"design_and_contracts"},
	})
	if wInc.Code != http.StatusAccepted {
		t.Fatalf("触发增量刷新失败: %d %s", wInc.Code, wInc.Body.String())
	}
	var incTask services.GenTaskDetailVO
	_ = json.Unmarshal(wInc.Body.Bytes(), &incTask)
	waitTaskDone(t, env.db, incTask.ID)

	wDocAfter := doJSON(env.router, http.MethodGet, fmt.Sprintf("/api/documents/%d", docRow.ID), env.ownerTok, nil)
	if wDocAfter.Code != http.StatusOK {
		t.Fatalf("刷新后 GET /api/documents/%d 失败: %d %s", docRow.ID, wDocAfter.Code, wDocAfter.Body.String())
	}
	var afterVO services.DocumentDetailVO
	_ = json.Unmarshal(wDocAfter.Body.Bytes(), &afterVO)
	if afterVO.ViewingRevision.PreGenSessionID == nil || *afterVO.ViewingRevision.PreGenSessionID != sessVO.ID {
		t.Fatalf("增量刷新后应继续保留 PreGenSessionID 血缘: got=%v", afterVO.ViewingRevision.PreGenSessionID)
	}
	promoted := false
	for _, sec := range afterVO.Sections {
		if sec.SlotID != "design_and_contracts" {
			continue
		}
		for _, ev := range sec.Evidences {
			if ev.FilePath == "include/order/estop_coordinator.h" {
				if ev.EvidenceLevel == verifier.EvidenceLevelProposedDesign {
					t.Fatalf("真实文件已创建后，锚点应自动转正而非仍停留在 proposed_design: %+v", ev)
				}
				if ev.EvidenceLevel == verifier.EvidenceLevelExactContract ||
					ev.EvidenceLevel == verifier.EvidenceLevelTextMatch ||
					ev.EvidenceLevel == verifier.EvidenceLevelFileExists {
					promoted = true
				}
			}
		}
	}
	if !promoted {
		t.Fatalf("未找到已自动转正的 include/order/estop_coordinator.h 真实代码锚点")
	}
}

func TestPreGenBlueprintReadyFollowUpMultiRoundPatchAndReverseFocusStrip(t *testing.T) {
	env, _, _, _, _, _ := setupPreGenTestEnv(t, 8)

	env.agentRunner.mu.Lock()
	env.agentRunner.health = agent.HealthStatus{Available: true, InstanceGen: 19}
	callNum := 0
	env.agentRunner.chatTurnFn = func(_ context.Context, req agent.ChatTurnRequest, _ agent.EventHandler) (*agent.ChatTurnResult, error) {
		callNum++
		switch callNum {
		case 1:
			// Round 1 预分析
			return &agent.ChatTurnResult{
				SessionID:   "ses-r1",
				InstanceGen: 19,
				PromptMsgID: "pm-1",
				AnswerText: `{
					"code_findings":[{"summary":"入口","file_path":"src/order.cpp","line_start":1,"line_end":5}],
					"ref_doc_constraints":[],
					"impact_risks":[],
					"questions":[{"id":"q1","priority":"core_decision","title":"问题一","prompt":"选方案","allow_multiple":false,"options":[{"id":"a","label":"方案A","recommended":true},{"id":"b","label":"方案B","recommended":false}]}]
				}`,
			}, nil
		case 2:
			// 汇总进入 blueprint_ready
			return &agent.ChatTurnResult{
				SessionID:   "ses-r1",
				InstanceGen: 19,
				PromptMsgID: "pm-2",
				AnswerText: `{
					"goal":"深入剖析订单核心流程",
					"decisions":[{"question_id":"q1","question_title":"问题一","chosen":"方案A","is_default_assumption":false}],
					"assumptions":[],
					"slot_outline":[{"slot_id":"directory_map","focus_points":["目录结构"]}],
					"proposed_items":[]
				}`,
			}, nil
		default:
			// 从 blueprint_ready 返回 Step 2 发起 Round 2 追问
			return &agent.ChatTurnResult{
				SessionID:   "ses-r1",
				InstanceGen: 19,
				PromptMsgID: "pm-3",
				AnswerText: `{
					"code_findings":[],
					"ref_doc_constraints":[],
					"impact_risks":[],
					"questions":[{"id":"q2","priority":"boundary","title":"问题二","prompt":"追问边界","allow_multiple":false,"options":[{"id":"x","label":"选项X","recommended":true},{"id":"y","label":"选项Y","recommended":false}]}]
				}`,
			}, nil
		}
	}
	env.agentRunner.mu.Unlock()

	// 1. 创建 reverse_focus 会话 -> Round 1 预分析 -> 汇总进入 blueprint_ready
	doJSON := func(method, path, tok string, payload any) *httptest.ResponseRecorder {
		var body *bytes.Reader
		if payload != nil {
			b, _ := json.Marshal(payload)
			body = bytes.NewReader(b)
		} else {
			body = bytes.NewReader(nil)
		}
		req := httptest.NewRequest(method, path, body)
		req.Header.Set("Authorization", "Bearer "+tok)
		if payload != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		rec := httptest.NewRecorder()
		env.router.ServeHTTP(rec, req)
		return rec
	}

	wCreate := doJSON(http.MethodPost, "/api/pregen-sessions", env.ownerTok, map[string]any{
		"repo_id":       env.repo.ID,
		"doc_type_slug": "code-walkthrough",
		"intent_kind":   "reverse_focus",
		"user_brief":    map[string]any{"goal": "深入剖析订单模块状态机与并发边界"},
	})
	if wCreate.Code != http.StatusCreated {
		t.Fatalf("创建会话失败: %d %s", wCreate.Code, wCreate.Body.String())
	}
	var sess services.PreGenSessionVO
	_ = json.Unmarshal(wCreate.Body.Bytes(), &sess)

	wA1 := doJSON(http.MethodPost, fmt.Sprintf("/api/pregen-sessions/%d/analyze", sess.ID), env.ownerTok, map[string]any{})
	if wA1.Code != http.StatusOK {
		t.Fatalf("Round 1 失败: %d %s", wA1.Code, wA1.Body.String())
	}
	wS1 := doJSON(http.MethodPost, fmt.Sprintf("/api/pregen-sessions/%d/synthesize", sess.ID), env.ownerTok, map[string]any{
		"answers": []map[string]any{{"question_id": "q1", "selected_option_ids": []string{"a"}}},
	})
	if wS1.Code != http.StatusOK {
		t.Fatalf("Synthesize 失败: %d %s", wS1.Code, wS1.Body.String())
	}

	// 2. 验证处于 blueprint_ready 且 round_count=1 < max_rounds=2 时允许直接发起 Round 2 追问
	wA2 := doJSON(http.MethodPost, fmt.Sprintf("/api/pregen-sessions/%d/analyze", sess.ID), env.ownerTok, map[string]any{
		"follow_up_hint": "请补充超时重试边界",
	})
	if wA2.Code != http.StatusOK || !strings.Contains(wA2.Body.String(), `"round_count":2`) {
		t.Fatalf("blueprint_ready 返回 Step 2 发起 Round 2 追问应成功，实际 %d %s", wA2.Code, wA2.Body.String())
	}

	// 3. 验证多轮 PATCH draft_answers 按 question_id 精准归并至各自轮次（不串轮覆盖），且反向清空 [] 生效
	wPatchMulti := doJSON(http.MethodPatch, fmt.Sprintf("/api/pregen-sessions/%d", sess.ID), env.ownerTok, map[string]any{
		"draft_answers": []map[string]any{
			{"question_id": "q1", "selected_option_ids": []string{"b"}, "custom_text": "改选 B"},
			{"question_id": "q2", "selected_option_ids": []string{"y"}},
		},
		"frozen_blueprint": map[string]any{
			"goal":           "深入剖析订单核心流程",
			"decisions":      []any{},
			"assumptions":    []any{},
			"slot_outline":   []any{},
			"proposed_items": []map[string]any{{"file_path": "src/should_be_stripped.go"}},
		},
	})
	if wPatchMulti.Code != http.StatusOK {
		t.Fatalf("多轮 PATCH 失败: %d %s", wPatchMulti.Code, wPatchMulti.Body.String())
	}
	var patched services.PreGenSessionVO
	_ = json.Unmarshal(wPatchMulti.Body.Bytes(), &patched)
	if len(patched.Rounds) != 2 {
		t.Fatalf("期望 2 轮问答，实际 %d", len(patched.Rounds))
	}
	if len(patched.Rounds[0].Answers) != 1 || patched.Rounds[0].Answers[0].QuestionID != "q1" || patched.Rounds[0].Answers[0].SelectedOptionIDs[0] != "b" {
		t.Fatalf("Round 1 回答未精准归并更新: %+v", patched.Rounds[0].Answers)
	}
	if len(patched.Rounds[1].Answers) != 1 || patched.Rounds[1].Answers[0].QuestionID != "q2" || patched.Rounds[1].Answers[0].SelectedOptionIDs[0] != "y" {
		t.Fatalf("Round 2 回答未精准归并更新: %+v", patched.Rounds[1].Answers)
	}
	if patched.FrozenBlueprint != nil && len(patched.FrozenBlueprint.ProposedItems) != 0 {
		t.Fatalf("reverse_focus 会话 PATCH 必须剥离 proposed_items，实际: %+v", patched.FrozenBlueprint.ProposedItems)
	}

	// 清空 draft_answers: [] 应落库生效
	wPatchClear := doJSON(http.MethodPatch, fmt.Sprintf("/api/pregen-sessions/%d", sess.ID), env.ownerTok, map[string]any{
		"draft_answers": []any{},
	})
	if wPatchClear.Code != http.StatusOK {
		t.Fatalf("清空 draft_answers PATCH 失败: %d %s", wPatchClear.Code, wPatchClear.Body.String())
	}
	var cleared services.PreGenSessionVO
	_ = json.Unmarshal(wPatchClear.Body.Bytes(), &cleared)
	if len(cleared.Rounds[0].Answers) != 0 || len(cleared.Rounds[1].Answers) != 0 {
		t.Fatalf("传空 draft_answers: [] 后各轮作答均应清空，实际 r1=%+v r2=%+v", cleared.Rounds[0].Answers, cleared.Rounds[1].Answers)
	}
}
