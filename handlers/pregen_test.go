package handlers_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"code-archdoc/config"
	"code-archdoc/handlers"
	"code-archdoc/models"
	"code-archdoc/pkg/agent"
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
	chatSvc := services.NewChatService(chatStore, docStore, docTypeStore, env.docTypeSvc, govStore, revSvc, env.snapSvc, previewSvc, nil).
		WithTaskRepo(taskStore).
		WithAgentRunner(env.agentRunner)
	reaperSvc := services.NewResourceReaper(services.ReaperConfig{
		SandboxDir: t.TempDir(),
		PublishDir: t.TempDir(),
	}, snapStore, govStore, leaseMgr, sched).
		WithPreGenReaper(preGenStore, taskStore, env.agentRunner)

	r := gin.New()
	r.Use(commonAudit.Middleware(config.ModuleKey))
	appH := handlers.NewAppHandlers(
		rbacSvc,
		services.NewRepoService(masterStore, docStore, snapStore, taskStore, driftStore, rbacSvc),
		services.NewLLMConfigService(govStore),
		env.docTypeSvc,
		env.genSvc,
	).WithDocumentServices(revSvc, previewSvc, nil).
		WithChatService(chatSvc).
		WithPreGenService(preGenSvc)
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
