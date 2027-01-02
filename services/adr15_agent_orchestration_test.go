package services

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"code-archdoc/config"
	"code-archdoc/models"
	"code-archdoc/pkg/agent"
	"code-archdoc/pkg/doctype"
	"code-archdoc/pkg/llm"
	"code-archdoc/pkg/publisher"
	"code-archdoc/pkg/verifier"
	"code-common/backend/gitsync"
	commonModels "code-common/backend/models"
	"code-common/backend/testdb"

	"gorm.io/datatypes"
)

type stubGitSyncer struct {
	repoPath  string
	commitSHA string
}

func (s stubGitSyncer) Sync(_ context.Context, _ gitsync.SyncOptions) (*gitsync.SyncResult, error) {
	return &gitsync.SyncResult{
		LocalPath: s.repoPath,
		CommitSHA: s.commitSHA,
	}, nil
}

type fakeAgentRunner struct {
	mu          sync.Mutex
	health      agent.HealthStatus
	runDocFn    func(ctx context.Context, req agent.DocGenRequest, onEvent agent.EventHandler) (*agent.DocGenResult, error)
	chatTurnFn  func(ctx context.Context, req agent.ChatTurnRequest, onEvent agent.EventHandler) (*agent.ChatTurnResult, error)
	interrupted []string
	runDocCalls int
	chatCalls   int
	lastChatReq agent.ChatTurnRequest
	lastDocReq  agent.DocGenRequest
}

func (f *fakeAgentRunner) Name() string { return "opencode" }

func (f *fakeAgentRunner) HealthCheck(_ context.Context) agent.HealthStatus {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.health
}

func (f *fakeAgentRunner) RunDocument(ctx context.Context, req agent.DocGenRequest, onEvent agent.EventHandler) (*agent.DocGenResult, error) {
	f.mu.Lock()
	f.runDocCalls++
	f.lastDocReq = req
	fn := f.runDocFn
	f.mu.Unlock()
	if fn != nil {
		return fn(ctx, req, onEvent)
	}
	return &agent.DocGenResult{SessionID: "ses-default", InstanceGen: 1, Slots: map[string]agent.SlotOutput{}}, nil
}

func (f *fakeAgentRunner) ContinueSession(_ context.Context, req agent.ContinueRequest, _ agent.EventHandler) (*agent.DocGenResult, error) {
	return &agent.DocGenResult{SessionID: req.SessionID, InstanceGen: req.InstanceGen, Slots: map[string]agent.SlotOutput{}}, nil
}

func (f *fakeAgentRunner) SendChatTurn(ctx context.Context, req agent.ChatTurnRequest, onEvent agent.EventHandler) (*agent.ChatTurnResult, error) {
	f.mu.Lock()
	f.chatCalls++
	f.lastChatReq = req
	fn := f.chatTurnFn
	f.mu.Unlock()
	if fn != nil {
		return fn(ctx, req, onEvent)
	}
	return &agent.ChatTurnResult{SessionID: "ses-chat-1", InstanceGen: 1, AnswerText: "ok"}, nil
}

func (f *fakeAgentRunner) Interrupt(_ context.Context, sessionID string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.interrupted = append(f.interrupted, sessionID)
	return nil
}

func (f *fakeAgentRunner) ProbeSession(_ context.Context, _ string, _ string) error {
	return nil
}

func (f *fakeAgentRunner) DeleteSession(_ context.Context, _ string) error {
	return nil
}

func createTempGitRepoWithModules(t *testing.T) (string, string) {
	t.Helper()
	dir := t.TempDir()
	mustWrite := func(rel, content string) {
		p := filepath.Join(dir, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0750); err != nil {
			t.Fatalf("mkdir %s: %v", p, err)
		}
		if err := os.WriteFile(p, []byte(content), 0640); err != nil {
			t.Fatalf("write %s: %v", p, err)
		}
	}
	mustWrite("modules/order/main.go", "package order\n\nfunc PlaceOrder() string {\n\treturn \"ok\"\n}\n")
	mustWrite("modules/order/.env.local", "DB_PASS=super-secret-value\n")
	mustWrite("modules/billing/secret.go", "package billing\n\nfunc BillingOnly() {}\n")

	runGit := func(args ...string) string {
		cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v failed: %v (%s)", args, err, string(out))
		}
		return strings.TrimSpace(string(out))
	}
	runGit("init")
	runGit("config", "user.email", "test@archdoc.local")
	runGit("config", "user.name", "Archdoc Tester")
	runGit("add", ".")
	runGit("commit", "-m", "init repo")
	sha := runGit("rev-parse", "HEAD")
	return dir, sha
}

func TestExportReadOnlySubmoduleView_StripsGitEnvAndSiblings(t *testing.T) {
	repoDir, sha := createTempGitRepoWithModules(t)
	sandboxDir := filepath.Join(t.TempDir(), "sandbox_dir")
	if err := os.MkdirAll(sandboxDir, 0750); err != nil {
		t.Fatal(err)
	}
	snapSvc := NewSnapshotService(nil, stubGitSyncer{repoPath: repoDir, commitSHA: sha}, sandboxDir, 1024*1024)

	// 1. 整仓模式直接返回 repoDir
	wholeView, cleanupWhole, err := snapSvc.ExportReadOnlySubmoduleView(context.Background(), 10, repoDir, sha, "")
	if err != nil {
		t.Fatalf("整仓视图失败: %v", err)
	}
	defer cleanupWhole()
	if wholeView != repoDir {
		t.Fatalf("整仓模式应直接返回 repoDir，got %q", wholeView)
	}

	// 2. 子模块模式导出不含 .git 与 .env* 且严格隔离兄弟子模块
	subView, cleanupSub, err := snapSvc.ExportReadOnlySubmoduleView(context.Background(), 10, repoDir, sha, "modules/order")
	if err != nil {
		t.Fatalf("子模块只读视图导出失败: %v", err)
	}
	defer cleanupSub()

	if _, err := os.Stat(filepath.Join(subView, "main.go")); err != nil {
		t.Fatalf("期望子模块源码 main.go 存在: %v", err)
	}
	if _, err := os.Stat(filepath.Join(subView, ".git")); !os.IsNotExist(err) {
		t.Fatalf("子模块视图严禁包含 .git")
	}
	if _, err := os.Stat(filepath.Join(subView, ".env.local")); !os.IsNotExist(err) {
		t.Fatalf("子模块视图严禁包含 .env.local")
	}
	if _, err := os.Stat(filepath.Join(subView, "billing")); !os.IsNotExist(err) {
		t.Fatalf("子模块视图严禁泄露兄弟模块")
	}
	if !strings.HasPrefix(filepath.Base(subView), "v2_repo_10_") {
		t.Fatalf("子模块视图目录应使用 v2_repo_ 版本前缀，got %q", filepath.Base(subView))
	}
}

func TestExportReadOnlySubmoduleView_ConcurrentNoRaceAndCompleteFiles(t *testing.T) {
	repoDir := t.TempDir()
	expected := map[string]string{
		".clang-format":       "BasedOnStyle: Google\nColumnLimit: 120\n",
		"CMakeLists.txt":      "cmake_minimum_required(VERSION 3.16)\nproject(mmsx)\n",
		"src/core/engine.cpp": "int run() { return 0; }\n",
		"src/core/engine.hpp": "#pragma once\nint run();\n",
		"include/api.h":       "#pragma once\n",
	}
	mustWrite := func(rel, content string) {
		p := filepath.Join(repoDir, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0750); err != nil {
			t.Fatalf("mkdir %s: %v", p, err)
		}
		if err := os.WriteFile(p, []byte(content), 0640); err != nil {
			t.Fatalf("write %s: %v", p, err)
		}
	}
	for rel, content := range expected {
		mustWrite(filepath.Join("mmsx", rel), content)
	}
	mustWrite("mmsx/.env.secret", "TOKEN=abc\n")
	mustWrite("other/skip.txt", "sibling")

	runGit := func(args ...string) string {
		cmd := exec.Command("git", append([]string{"-C", repoDir}, args...)...)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v failed: %v (%s)", args, err, string(out))
		}
		return strings.TrimSpace(string(out))
	}
	runGit("init")
	runGit("config", "user.email", "test@archdoc.local")
	runGit("config", "user.name", "Archdoc Tester")
	runGit("add", ".")
	runGit("commit", "-m", "init mmsx")
	sha := runGit("rev-parse", "HEAD")

	baseDir := t.TempDir()
	sandboxDir := filepath.Join(baseDir, "sandbox_dir")
	if err := os.MkdirAll(sandboxDir, 0750); err != nil {
		t.Fatal(err)
	}
	snapSvc := NewSnapshotService(nil, stubGitSyncer{repoPath: repoDir, commitSHA: sha}, sandboxDir, 1024*1024)

	const workers = 12
	start := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(workers)
	results := make([]string, workers)
	errs := make([]error, workers)

	for i := 0; i < workers; i++ {
		idx := i
		go func() {
			defer wg.Done()
			<-start
			v, cleanup, err := snapSvc.ExportReadOnlySubmoduleView(context.Background(), 520, repoDir, sha, "mmsx")
			if cleanup != nil {
				defer cleanup()
			}
			results[idx] = v
			errs[idx] = err
		}()
	}
	close(start)
	wg.Wait()

	var first string
	for i := 0; i < workers; i++ {
		if errs[i] != nil {
			t.Fatalf("worker %d 并发导出失败: %v", i, errs[i])
		}
		if i == 0 {
			first = results[i]
		} else if results[i] != first {
			t.Fatalf("worker %d 返回视图路径不一致: %q vs %q", i, results[i], first)
		}
	}
	if !strings.HasPrefix(filepath.Base(first), "v2_repo_520_") {
		t.Fatalf("视图目录前缀应为 v2_repo_520_，got %q", filepath.Base(first))
	}

	for rel, want := range expected {
		got, err := os.ReadFile(filepath.Join(first, rel))
		if err != nil {
			t.Fatalf("期望导出文件 %s 存在: %v", rel, err)
		}
		if string(got) != want {
			t.Fatalf("文件 %s 内容不一致: got %q want %q", rel, string(got), want)
		}
	}
	if _, err := os.Stat(filepath.Join(first, ".git")); !os.IsNotExist(err) {
		t.Fatalf("导出视图不应包含 .git")
	}
	if _, err := os.Stat(filepath.Join(first, ".env.secret")); !os.IsNotExist(err) {
		t.Fatalf("导出视图不应包含 .env.secret")
	}
	if _, err := os.Stat(filepath.Join(first, "other")); !os.IsNotExist(err) {
		t.Fatalf("导出视图不应包含兄弟目录")
	}

	viewsBase := filepath.Join(baseDir, "sandbox_views")
	entries, err := os.ReadDir(viewsBase)
	if err != nil {
		t.Fatalf("读取 sandbox_views 失败: %v", err)
	}
	for _, ent := range entries {
		if strings.Contains(ent.Name(), ".tmp") {
			t.Fatalf("sandbox_views 不应残留临时目录: %s", ent.Name())
		}
	}
}

func TestExportReadOnlySubmoduleView_FallbackCleansPartialStageDir(t *testing.T) {
	repoDir, _ := createTempGitRepoWithModules(t)
	baseDir := t.TempDir()
	sandboxDir := filepath.Join(baseDir, "sandbox_dir")
	if err := os.MkdirAll(sandboxDir, 0750); err != nil {
		t.Fatal(err)
	}
	snapSvc := NewSnapshotService(nil, stubGitSyncer{repoPath: repoDir}, sandboxDir, 1024*1024)

	// 传入不存在的 commitSHA 触发 git archive 失败并降级到 copySubmoduleReadOnly
	subView, cleanup, err := snapSvc.ExportReadOnlySubmoduleView(
		context.Background(),
		521,
		repoDir,
		"deadbeefdeadbeefdeadbeefdeadbeefdeadbeef",
		"modules/order",
	)
	if err != nil {
		t.Fatalf("降级导出失败: %v", err)
	}
	defer cleanup()

	if _, err := os.Stat(filepath.Join(subView, "main.go")); err != nil {
		t.Fatalf("降级导出期望 main.go 存在: %v", err)
	}
	if _, err := os.Stat(filepath.Join(subView, ".env.local")); !os.IsNotExist(err) {
		t.Fatalf("降级导出不应包含 .env.local")
	}
	entries, err := os.ReadDir(filepath.Join(baseDir, "sandbox_views"))
	if err != nil {
		t.Fatalf("读取 sandbox_views 失败: %v", err)
	}
	for _, ent := range entries {
		if strings.Contains(ent.Name(), ".tmp") {
			t.Fatalf("降级导出后不应残留临时目录: %s", ent.Name())
		}
	}
}

func TestExportReadOnlySubmoduleView_ReuseRefreshesModTime(t *testing.T) {
	repoDir, sha := createTempGitRepoWithModules(t)
	baseDir := t.TempDir()
	sandboxDir := filepath.Join(baseDir, "sandbox_dir")
	if err := os.MkdirAll(sandboxDir, 0750); err != nil {
		t.Fatal(err)
	}
	snapSvc := NewSnapshotService(nil, stubGitSyncer{repoPath: repoDir, commitSHA: sha}, sandboxDir, 1024*1024)

	viewDir, cleanup, err := snapSvc.ExportReadOnlySubmoduleView(context.Background(), 522, repoDir, sha, "modules/order")
	if err != nil {
		t.Fatalf("首次导出失败: %v", err)
	}
	cleanup()

	oldTime := time.Now().Add(-48 * time.Hour)
	if err := os.Chtimes(viewDir, oldTime, oldTime); err != nil {
		t.Fatalf("回拨视图 mtime 失败: %v", err)
	}

	reusedDir, cleanup2, err := snapSvc.ExportReadOnlySubmoduleView(context.Background(), 522, repoDir, sha, "modules/order")
	if err != nil {
		t.Fatalf("复用导出失败: %v", err)
	}
	cleanup2()
	if reusedDir != viewDir {
		t.Fatalf("复用路径不一致: %q vs %q", reusedDir, viewDir)
	}

	st, err := os.Stat(viewDir)
	if err != nil {
		t.Fatalf("stat 视图目录失败: %v", err)
	}
	if time.Since(st.ModTime()) > time.Minute {
		t.Fatalf("复用后视图 mtime 未被刷新: %v", st.ModTime())
	}
}

func TestDecideChatSessionHandoff_ReuseAlignAndRebuild(t *testing.T) {
	baseSession := &models.ChatSession{
		ID:             1,
		DocumentID:     10,
		CreatedBy:      42,
		InstanceGen:    3,
		AgentSessionID: "ses-abc",
		BaseCommitSHA:  "aaaa1111",
		RefDocsDigest:  "digest-v1",
	}
	secs := []models.DocumentSectionSnapshot{
		{SlotID: "overview", Title: "概览", Ownership: models.OwnershipHybrid, Markdown: "人工编辑后的最新正文"},
	}

	// 1. 条件全匹配且无手工直编 -> 复用 Session，无需基线对齐
	d1 := DecideChatSessionHandoff(baseSession, 3, 42, "aaaa1111", "digest-v1", 2, 2, secs, "overview")
	if !d1.ReuseSession || d1.NeedBaselineAlignment {
		t.Fatalf("期望直接复用且无需基线对齐，got=%+v", d1)
	}

	// 2. 期间发生手工直编（rev 2 -> 3）-> 复用 Session 且自动注入最新人工正文基线对齐
	d2 := DecideChatSessionHandoff(baseSession, 3, 42, "aaaa1111", "digest-v1", 3, 2, secs, "overview")
	if !d2.ReuseSession || !d2.NeedBaselineAlignment || !strings.Contains(d2.BaselineAlignmentPrompt, "人工编辑后的最新正文") {
		t.Fatalf("期望复用并注入手工基线对齐，got=%+v", d2)
	}

	// 3. 实例重启 (instance_gen 变化) -> 无感重建
	d3 := DecideChatSessionHandoff(baseSession, 4, 42, "aaaa1111", "digest-v1", 2, 2, secs, "overview")
	if d3.ReuseSession || d3.RebuildReason != "instance_restarted" {
		t.Fatalf("实例重启期望重建，got=%+v", d3)
	}

	// 4. 提交变更 -> 无感重建
	d4 := DecideChatSessionHandoff(baseSession, 3, 42, "bbbb2222", "digest-v1", 2, 2, secs, "overview")
	if d4.ReuseSession || d4.RebuildReason != "commit_changed" {
		t.Fatalf("提交变更期望重建，got=%+v", d4)
	}

	// 5. 参考文档绑定变更 -> 无感重建
	d5 := DecideChatSessionHandoff(baseSession, 3, 42, "aaaa1111", "digest-v2", 2, 2, secs, "overview")
	if d5.ReuseSession || d5.RebuildReason != "ref_docs_changed" {
		t.Fatalf("参考文档变更期望重建，got=%+v", d5)
	}

	// 6. 操作者切换 -> 无感重建
	d6 := DecideChatSessionHandoff(baseSession, 3, 99, "aaaa1111", "digest-v1", 2, 2, secs, "overview")
	if d6.ReuseSession || d6.RebuildReason != "operator_changed" {
		t.Fatalf("操作者变更期望重建，got=%+v", d6)
	}
}

func TestTaskEventHub_Gate4FiltersSecretInSSE(t *testing.T) {
	hub := NewTaskEventHub()
	_, ch, unsub := hub.Subscribe(77)
	defer unsub()

	syntheticKey := "sk-" + "proj-" + strings.Repeat("a", 44)
	hub.Publish(TaskEventVO{
		TaskID:  77,
		Type:    "delta",
		Summary: "发现凭据 " + syntheticKey + " 切勿泄露",
	})

	select {
	case ev := <-ch:
		if strings.Contains(ev.Summary, "sk-proj-") {
			t.Fatalf("TaskEventHub 未拦截 SSE 中的明文 API Key: %s", ev.Summary)
		}
		if !strings.Contains(ev.Summary, "Gate 4") {
			t.Fatalf("期望替换为 Gate 4 拦截提示，got=%q", ev.Summary)
		}
	case <-time.After(time.Second):
		t.Fatal("等待 TaskEventHub 事件超时")
	}
}

func TestADR15_UnifiedOpenCodeDocGen_ZeroQuota_PartialPreservation_And_Chat(t *testing.T) {
	db := testdb.SetupIsolatedDB(t, config.ModuleKey)
	if err := models.SetupTestDB(t, db); err != nil {
		t.Fatalf("SetupTestDB failed: %v", err)
	}

	dept := commonModels.Department{Name: "架构部"}
	if err := db.Create(&dept).Error; err != nil {
		t.Fatal(err)
	}
	admin := commonModels.User{Username: "admin_b2", Name: "管理员", IsAdmin: true, DepartmentID: &dept.ID}
	if err := db.Create(&admin).Error; err != nil {
		t.Fatal(err)
	}
	repoDir, sha := createTempGitRepoWithModules(t)
	repo := commonModels.Repository{
		Name:         "order-mono",
		URL:          "file://" + repoDir,
		Branch:       "master",
		IsActive:     true,
		DepartmentID: &dept.ID,
	}
	if err := db.Create(&repo).Error; err != nil {
		t.Fatal(err)
	}

	masterStore := models.NewSharedMasterStore(db)
	docTypeStore := models.NewDocTypeStore(db)
	docStore := models.NewDocumentStore(db)
	snapStore := models.NewSnapshotStore(db)
	taskStore := models.NewTaskStore(db)
	driftStore := models.NewDriftStore(db)
	govStore := models.NewGovernanceStore(db)
	chatStore := models.NewChatStore(db)

	// 即使旧配置字段设置极小配额 (1 token / 1 file)，ADR-15 下也绝不触发 TOKEN_BUDGET_EXCEEDED
	if err := govStore.CreateLLMConfig(context.Background(), &models.LLMConfig{
		Name:      "default-qwen",
		BaseURL:   "http://127.0.0.1:18080/v1",
		ModelName: "qwen3-coder",
		APIKey:    "test-key",
		IsActive:  true,
		IsDefault: true,
	}); err != nil {
		t.Fatal(err)
	}

	docTypesDir := filepath.Join(t.TempDir(), "doc_types")
	registry, err := doctype.NewRegistry(docTypesDir)
	if err != nil {
		t.Fatal(err)
	}
	docTypeSvc := NewDocTypeService(registry, docTypeStore)
	if _, err := docTypeSvc.SeedAndSyncAll(context.Background()); err != nil {
		t.Fatal(err)
	}

	sandboxDir := filepath.Join(t.TempDir(), "sandbox_dir")
	snapSvc := NewSnapshotService(snapStore, stubGitSyncer{repoPath: repoDir, commitSHA: sha}, sandboxDir, 1024*1024)

	runner := &fakeAgentRunner{
		health: agent.HealthStatus{Available: true, Version: "2.6.7", InstanceGen: 1},
		runDocFn: func(ctx context.Context, req agent.DocGenRequest, onEvent agent.EventHandler) (*agent.DocGenResult, error) {
			if onEvent != nil {
				onEvent(agent.AgentEvent{Type: "step", SessionID: "ses-gen-1", PromptMsgID: "msg-1", Summary: "开始阅读子模块源码"})
				onEvent(agent.AgentEvent{Type: "tool", SessionID: "ses-gen-1", ToolName: "read", Summary: "读取 main.go"})
			}
			slots := make(map[string]agent.SlotOutput, len(req.Slots))
			for _, sl := range req.Slots {
				out := agent.SlotOutput{
					SlotID:   sl.SlotID,
					Markdown: "本章节基于 `main.go`（L1-L5）的 `PlaceOrder` 函数实现完成架构阐述，提供完整的订单下单边界与职责说明，满足最小字数与证据可追溯要求。",
					CitedAnchors: []verifier.CitedAnchorCandidate{{
						FilePath:  "main.go",
						LineStart: 1,
						LineEnd:   5,
					}},
				}
				slots[sl.SlotID] = out
				if req.OnSlotCompleted != nil {
					_ = req.OnSlotCompleted(out)
				}
			}
			return &agent.DocGenResult{
				SessionID:   "ses-gen-1",
				PromptMsgID: "msg-1",
				InstanceGen: 1,
				Slots:       slots,
				Usage: agent.UsageSummary{
					PromptTokens:     1200,
					CompletionTokens: 350,
					StepDetails: []agent.StepUsage{
						{StepKey: "msg-1:step-1", PromptTokens: 700, CompletionTokens: 150},
						{StepKey: "msg-1:step-2", PromptTokens: 500, CompletionTokens: 200},
					},
				},
			}, nil
		},
	}

	genSvc := NewGenerationOrchestrator(masterStore, docTypeStore, docTypeSvc, snapSvc, taskStore, docStore, govStore, 4).
		WithGovernance(NewActiveLeaseManager(), nil).
		WithAgentRunner(runner, 2)

	// 1. GET /api/engines 收敛为单一 opencode 且不暴露敏感配置
	engResp := genSvc.ListEngines(context.Background())
	if engResp.DefaultEngine != models.EngineOpenCode || len(engResp.Engines) != 1 || engResp.Engines[0].Name != models.EngineOpenCode || !engResp.Engines[0].Available {
		t.Fatalf("期望单一可用 opencode 引擎，got=%+v", engResp)
	}

	// 2. 提交子模块文档生成任务（零预算拒单 + 实时事件流 + 逐槽位落盘 + 去重用量观测）
	submitResp, err := genSvc.SubmitGenerateTask(context.Background(), GenerateTaskRequest{
		RepoID:       repo.ID,
		Subdirectory: "modules/order",
		RefName:      "master",
		DocTypes:     []string{"system-architecture"},
	}, admin.ID)
	if err != nil {
		t.Fatalf("SubmitGenerateTask failed: %v", err)
	}
	genSvc.WaitAll()

	detail, err := genSvc.GetTaskDetail(context.Background(), submitResp.ID)
	if err != nil {
		t.Fatal(err)
	}
	if detail.Status != models.TaskStatusReady {
		t.Fatalf("期望任务成功 ready，got status=%s code=%s msg=%s", detail.Status, detail.ErrorCode, detail.ErrorMessage)
	}
	if detail.AgentSessionID != "ses-gen-1" || detail.RunAttemptID == "" {
		t.Fatalf("期望持久化 agent_session_id 与 run_attempt_id，got=%+v", detail)
	}

	// 验证去重用量流水按 2 个 step 分别记录且不翻倍
	logs, err := govStore.ListLLMUsageLogs(context.Background(), models.MetricsFilter{})
	if err != nil {
		t.Fatal(err)
	}
	if len(logs) != 2 || logs[0].PromptTokens+logs[1].PromptTokens != 1200 {
		t.Fatalf("期望去重记录 2 条步骤流水总计 1200 prompt tokens，got=%+v", logs)
	}

	// 验证文档与四级证据落库
	doc, err := docStore.GetByScope(context.Background(), repo.ID, "modules/order", "master", "system-architecture")
	if err != nil || doc.CurrentRevisionNo != 1 {
		t.Fatalf("期望生成文档 v1，err=%v doc=%+v", err, doc)
	}

	// 3. 优雅降级：当 OpenCode 不可用时，SubmitGenerateTask 返回 ENGINE_UNAVAILABLE
	runner.mu.Lock()
	runner.health = agent.HealthStatus{Available: false, Reason: "opencode binary missing"}
	runner.mu.Unlock()
	_, err = genSvc.SubmitGenerateTask(context.Background(), GenerateTaskRequest{
		RepoID:       repo.ID,
		Subdirectory: "modules/order",
		RefName:      "master",
		DocTypes:     []string{"system-architecture"},
	}, admin.ID)
	if !errors.Is(err, ErrEngineUnavailable) {
		t.Fatalf("OpenCode 不可用时应返回 ErrEngineUnavailable，got=%v", err)
	}

	// 4. Publish Gate 4 全通道硬拦截：即使历史修订 CanApprove=true，若正文被篡改含私钥，PublishDocument 必阻断
	pubDir := filepath.Join(t.TempDir(), "publish_dir")
	pubSink, err := publisher.NewLocalFSPublishSink(pubDir)
	if err != nil {
		t.Fatal(err)
	}
	pubSvc := NewPublishService(docStore, docTypeStore, masterStore, govStore, pubSink)
	rev1, evs1, err := docStore.GetRevisionWithSections(context.Background(), doc.ID, 1)
	if err != nil {
		t.Fatal(err)
	}
	// 伪造一条包含明文私钥但误标 can_approve=true 的修订以测试发布通道终检
	fakePEM := "-----BEGIN RSA " + "PRIVATE KEY-----\nMIIEpAIBAAKCAQEA1234567890\n-----END RSA " + "PRIVATE KEY-----"
	leakedSecs := []models.DocumentSectionSnapshot{{
		SlotID:        "overview_boundaries",
		SectionOrder:  1,
		Title:         "模块定位与边界",
		Ownership:     models.OwnershipAuto,
		Markdown:      "泄露测试：\n" + fakePEM,
		ContentSHA256: "fake",
	}}
	leakedSecJSON, _ := json.Marshal(leakedSecs)
	leakedRepJSON, _ := json.Marshal(models.VerifierReport{Passed: true, CanApprove: true})
	leakedRev := &models.DocumentRevision{
		DocumentID:         doc.ID,
		SnapshotID:         rev1.SnapshotID,
		CommitSHA:          rev1.CommitSHA,
		DocTypeRevisionID:  rev1.DocTypeRevisionID,
		Source:             models.RevSourceManualEdit,
		ChangeSummary:      "inject secret for gate4 publish test",
		SectionsJSON:       datatypes.JSON(leakedSecJSON),
		FullMarkdown:       leakedSecs[0].Markdown,
		VerifierPassed:     true,
		CanApprove:         true,
		SlotCoverageRate:   1.0,
		VerifierReportJSON: datatypes.JSON(leakedRepJSON),
		CreatedBy:          admin.ID,
	}
	_ = evs1
	if err := docStore.AppendRevisionWithOptimisticLock(context.Background(), doc, 1, leakedRev, nil); err != nil {
		t.Fatal(err)
	}
	_, pubErr := pubSvc.PublishDocument(context.Background(), doc.ID, nil, &admin)
	if !errors.Is(pubErr, ErrVerifierBlocked) {
		t.Fatalf("发布通道应拦截明文私钥并返回 ErrVerifierBlocked，got=%v", pubErr)
	}

	// 5. Canvas Studio 统一收归 OpenCode：同 Session 接力与 Gate 4 提案拦截
	runner.mu.Lock()
	runner.health = agent.HealthStatus{Available: true, Version: "2.6.7", InstanceGen: 5}
	runner.chatTurnFn = func(ctx context.Context, req agent.ChatTurnRequest, onEvent agent.EventHandler) (*agent.ChatTurnResult, error) {
		if onEvent != nil {
			onEvent(agent.AgentEvent{Type: "delta", DeltaText: "已基于源码核实"})
		}
		syntheticChatKey := "sk-" + "proj-" + strings.Repeat("9", 44)
		return &agent.ChatTurnResult{
			SessionID:   "ses-chat-55",
			PromptMsgID: "msg-chat-1",
			InstanceGen: 5,
			AnswerText:  "回答内容包含明文 " + syntheticChatKey + " 应被拦截",
		}, nil
	}
	runner.mu.Unlock()

	revSvc := NewRevisionService(docStore, docTypeStore, masterStore, driftStore, snapSvc)
	chatSvc := NewChatService(chatStore, docStore, docTypeStore, docTypeSvc, govStore, revSvc, snapSvc, nil, nil).
		WithModuleContext(nil, masterStore).
		WithAgentRunner(runner)

	prep, err := chatSvc.PrepareRefine(context.Background(), doc.ID, ChatRefineRequest{
		Mode:           models.ChatModeAsk,
		ScopeType:      models.ChatScopeGlobal,
		BaseRevisionNo: doc.CurrentRevisionNo,
		Prompt:         "请总结模块入口",
	}, admin.ID)
	if err != nil {
		t.Fatalf("PrepareRefine failed: %v", err)
	}
	var gotGate4Err bool
	chatSvc.ExecuteRefineStream(context.Background(), prep, func(event string, payload any) error {
		if event == "error" {
			if m, ok := payload.(map[string]any); ok && m["code"] == "VERIFIER_BLOCKED" {
				gotGate4Err = true
			}
		}
		return nil
	})
	if !gotGate4Err {
		t.Fatalf("Canvas Studio Ask 回答含明文 API Key 必须被 Gate 4 拦截并推送 VERIFIER_BLOCKED")
	}
}

func TestADR15_RefDocFullRefine_ChunkedWithoutQuotaRefusal(t *testing.T) {
	db := testdb.SetupIsolatedDB(t, config.ModuleKey)
	if err := models.SetupTestDB(t, db); err != nil {
		t.Fatalf("SetupTestDB failed: %v", err)
	}

	admin := commonModels.User{Username: "ref_admin", Name: "管理员", IsAdmin: true, Roles: datatypes.JSON(`["super_admin"]`)}
	if err := db.Create(&admin).Error; err != nil {
		t.Fatal(err)
	}

	var llmCalls atomic.Int32
	mockLLM := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := llmCalls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		resp := map[string]any{
			"choices": []map[string]any{{
				"message": map[string]any{
					"content": `{"answer_md":"已完成分块润色","revised_markdown":"## 润色章节 ` + string(rune('A'+n-1)) + `\n已润色正文内容。"}`,
				},
			}},
			"usage": map[string]any{"prompt_tokens": 100, "completion_tokens": 50},
		}
		_ = json.NewEncoder(w).Encode(resp)
	}))
	defer mockLLM.Close()

	govStore := models.NewGovernanceStore(db)
	if err := govStore.CreateLLMConfig(context.Background(), &models.LLMConfig{
		Name:      "direct-refdoc",
		BaseURL:   mockLLM.URL + "/v1",
		ModelName: "qwen3",
		APIKey:    "dummy",
		IsActive:  true,
		IsDefault: true,
	}); err != nil {
		t.Fatal(err)
	}

	masterStore := models.NewSharedMasterStore(db)
	refDocStore := models.NewReferenceDocStore(db)
	rbacSvc := NewRBACService(masterStore)
	refDocSvc, err := NewRefDocService(refDocStore, masterStore, rbacSvc, filepath.Join(t.TempDir(), "ref_docs"), 512*1024)
	if err != nil {
		t.Fatal(err)
	}
	refDocSvc.WithRefineEngine(govStore, llm.NewClient())

	// 构造一篇大于 DefaultFullRefineMaxTokens（约 >32000 字符）的多章节大文档
	var bigMD strings.Builder
	bigMD.WriteString("# 全局架构规范\n\n")
	chunkBody := strings.Repeat("这是架构规范的详细条款说明，用于验证无仓参考文档大篇全文精修自动分块而不返回 422 配额拒绝。\n", 450)
	bigMD.WriteString("## 第一章 服务边界\n" + chunkBody + "\n")
	bigMD.WriteString("## 第二章 数据一致性\n" + chunkBody + "\n")

	created, _, err := refDocSvc.CreateRefDoc(context.Background(), CreateRefDocRequest{
		Title:     "超长架构规范",
		DocKind:   models.RefDocKindArchDesign,
		ContentMD: bigMD.String(),
		InitialBinding: RefDocBindingInput{
			ScopeLevel: "system",
		},
	}, &admin)
	if err != nil {
		t.Fatalf("CreateRefDoc failed: %v", err)
	}

	res, err := refDocSvc.RefineRefDoc(context.Background(), created.ID, RefineRefDocRequest{
		ScopeType: "full",
		Mode:      "revise",
		Prompt:    "统一润色措辞",
	}, &admin)
	if err != nil {
		t.Fatalf("大篇 full 精修不应返回 422 配额拒绝，实际错误: %v", err)
	}
	if llmCalls.Load() < 2 {
		t.Fatalf("期望自动按章节分块调用多次精简直连 LLM，实际调用=%d", llmCalls.Load())
	}
	if !strings.Contains(res.AnswerMD, "自动按") || !strings.Contains(res.ProposedFullMarkdown, "已润色正文内容") {
		t.Fatalf("期望返回分块合并后的精修提案，got answer=%q", res.AnswerMD)
	}
}

func TestADR15_IncrementalRefresh_PreservesUntouchedAndLockedSlots(t *testing.T) {
	db := testdb.SetupIsolatedDB(t, config.ModuleKey)
	if err := models.SetupTestDB(t, db); err != nil {
		t.Fatal(err)
	}
	admin := commonModels.User{Username: "inc_admin", Name: "管理员", IsAdmin: true}
	_ = db.Create(&admin).Error
	repoDir, sha := createTempGitRepoWithModules(t)
	repo := commonModels.Repository{Name: "inc-repo", URL: "file://" + repoDir, Branch: "master", IsActive: true}
	_ = db.Create(&repo).Error

	masterStore := models.NewSharedMasterStore(db)
	docTypeStore := models.NewDocTypeStore(db)
	docStore := models.NewDocumentStore(db)
	snapStore := models.NewSnapshotStore(db)
	taskStore := models.NewTaskStore(db)
	govStore := models.NewGovernanceStore(db)
	_ = govStore.CreateLLMConfig(context.Background(), &models.LLMConfig{
		Name: "m1", BaseURL: "http://127.0.0.1:18080/v1", ModelName: "qwen3", IsActive: true, IsDefault: true,
	})

	registry, _ := doctype.NewRegistry(filepath.Join(t.TempDir(), "dt"))
	docTypeSvc := NewDocTypeService(registry, docTypeStore)
	_, _ = docTypeSvc.SeedAndSyncAll(context.Background())

	snapSvc := NewSnapshotService(snapStore, stubGitSyncer{repoPath: repoDir, commitSHA: sha}, filepath.Join(t.TempDir(), "sb"), 1024*1024)

	var seenSlots []string
	runner := &fakeAgentRunner{
		health: agent.HealthStatus{Available: true, Version: "2.6.7", InstanceGen: 1},
		runDocFn: func(ctx context.Context, req agent.DocGenRequest, onEvent agent.EventHandler) (*agent.DocGenResult, error) {
			slots := map[string]agent.SlotOutput{}
			for _, sl := range req.Slots {
				seenSlots = append(seenSlots, sl.SlotID)
				slots[sl.SlotID] = agent.SlotOutput{
					SlotID:   sl.SlotID,
					Markdown: "刷新后的章节内容（仅目标槽位被更新）：" + sl.SlotID + "，完整阐述模块设计与关键边界行为。",
				}
			}
			return &agent.DocGenResult{SessionID: "ses-inc", InstanceGen: 1, Slots: slots}, nil
		},
	}

	genSvc := NewGenerationOrchestrator(masterStore, docTypeStore, docTypeSvc, snapSvc, taskStore, docStore, govStore, 4).
		WithGovernance(NewActiveLeaseManager(), nil).
		WithAgentRunner(runner, 2)

	// 预先创建 v1 文档，其中第一个槽位为 locked，第二个槽位为目标刷新，其余保持不变
	_, dtRev, _ := docTypeStore.GetBySlug(context.Background(), "system-architecture")
	var meta doctype.Meta
	_ = json.Unmarshal(dtRev.MetaJSON, &meta)
	if len(meta.Slots) < 3 {
		t.Fatalf("system-architecture 期望至少 3 个槽位")
	}
	lockedID := meta.Slots[0].SlotID
	targetID := meta.Slots[1].SlotID
	untouchedID := meta.Slots[2].SlotID

	doc, err := docStore.GetOrCreateDocument(context.Background(), &models.Document{
		RepoID: repo.ID, Subdirectory: "modules/order", RefName: "master", DocTypeSlug: "system-architecture",
		DocTypeRevisionID: dtRev.ID, Title: "t", Status: models.DocStatusDraft,
	})
	if err != nil {
		t.Fatal(err)
	}
	initSnaps := make([]models.DocumentSectionSnapshot, 0, len(meta.Slots))
	initEvs := make([]models.SectionEvidence, 0, len(meta.Slots))
	for i, sl := range meta.Slots {
		md := "初始正文-" + sl.SlotID
		sum := sha256.Sum256([]byte(md))
		own := models.OwnershipAuto
		if sl.SlotID == lockedID {
			own = models.OwnershipLocked
		}
		h := hex.EncodeToString(sum[:])
		initSnaps = append(initSnaps, models.DocumentSectionSnapshot{
			SlotID: sl.SlotID, SectionOrder: i + 1, Title: sl.Title, Ownership: own, Markdown: md, ContentSHA256: h,
		})
		initEvs = append(initEvs, models.SectionEvidence{
			DocumentID: doc.ID, SlotID: sl.SlotID, SectionOrder: i + 1, Title: sl.Title, Ownership: own, ContentSHA256: h,
		})
	}
	secJSON, _ := json.Marshal(initSnaps)
	if err := docStore.AppendRevisionWithOptimisticLock(context.Background(), doc, 0, &models.DocumentRevision{
		DocumentID: doc.ID, SnapshotID: 0, CommitSHA: sha, DocTypeRevisionID: dtRev.ID,
		Source: models.RevSourceAIGenerate, SectionsJSON: datatypes.JSON(secJSON), CreatedBy: admin.ID,
	}, initEvs); err != nil {
		t.Fatal(err)
	}

	taskVO, err := genSvc.SubmitIncrementalRefreshTask(context.Background(), IncrementalRefreshTaskInput{
		Document:           doc,
		TargetSlots:        []string{lockedID, targetID},
		DriftedLockedSlots: map[string]bool{lockedID: true},
		NeedSyncCode:       true,
	}, admin.ID)
	if err != nil {
		t.Fatalf("SubmitIncrementalRefreshTask failed: %v", err)
	}
	genSvc.WaitAll()

	gotDetail, _ := genSvc.GetTaskDetail(context.Background(), taskVO.ID)
	if gotDetail.Status != models.TaskStatusReady {
		t.Fatalf("增量刷新期望 ready，got status=%s err=%s", gotDetail.Status, gotDetail.ErrorMessage)
	}
	if len(seenSlots) != 1 || seenSlots[0] != targetID {
		t.Fatalf("仅允许向 OpenCode 发送非锁目标槽位 [%s]，实际发送=%v", targetID, seenSlots)
	}

	rev2, evs2, err := docStore.GetRevisionWithSections(context.Background(), doc.ID, 2)
	if err != nil {
		t.Fatal(err)
	}
	snaps2 := overlaySectionMetadata(unmarshalSectionSnapshots(rev2.SectionsJSON), evs2)
	byID := map[string]models.DocumentSectionSnapshot{}
	for _, sn := range snaps2 {
		byID[sn.SlotID] = sn
	}
	if byID[lockedID].Markdown != "初始正文-"+lockedID || !byID[lockedID].NeedsDriftReview {
		t.Fatalf("locked 章节必须字节级不变且标 needs_drift_review=true，got=%+v", byID[lockedID])
	}
	if byID[untouchedID].Markdown != "初始正文-"+untouchedID {
		t.Fatalf("未受影响章节必须字节级不变，got=%+v", byID[untouchedID])
	}
	if !strings.Contains(byID[targetID].Markdown, "刷新后的章节内容") {
		t.Fatalf("目标章节应已刷新，got=%+v", byID[targetID])
	}
}

func TestADR15_ChatStreamCrossChunkSecretBlockedAndSSEContract(t *testing.T) {
	db := testdb.SetupIsolatedDB(t, config.ModuleKey)
	if err := models.SetupTestDB(t, db); err != nil {
		t.Fatalf("SetupTestDB failed: %v", err)
	}
	admin := commonModels.User{Username: "chat_sse_admin", Name: "管理员", IsAdmin: true}
	if err := db.Create(&admin).Error; err != nil {
		t.Fatal(err)
	}
	repoDir, sha := createTempGitRepoWithModules(t)
	repo := commonModels.Repository{Name: "chat-sse-repo", URL: "file://" + repoDir, Branch: "master", IsActive: true}
	if err := db.Create(&repo).Error; err != nil {
		t.Fatal(err)
	}

	masterStore := models.NewSharedMasterStore(db)
	docTypeStore := models.NewDocTypeStore(db)
	docStore := models.NewDocumentStore(db)
	chatStore := models.NewChatStore(db)
	govStore := models.NewGovernanceStore(db)
	snapStore := models.NewSnapshotStore(db)
	driftStore := models.NewDriftStore(db)
	_ = govStore.CreateLLMConfig(context.Background(), &models.LLMConfig{
		Name: "m1", BaseURL: "http://127.0.0.1:18080/v1", ModelName: "qwen3", IsActive: true, IsDefault: true,
	})

	registry, err := doctype.NewRegistry(filepath.Join(t.TempDir(), "dt"))
	if err != nil {
		t.Fatal(err)
	}
	docTypeSvc := NewDocTypeService(registry, docTypeStore)
	if _, err := docTypeSvc.SeedAndSyncAll(context.Background()); err != nil {
		t.Fatal(err)
	}
	snapSvc := NewSnapshotService(snapStore, stubGitSyncer{repoPath: repoDir, commitSHA: sha}, filepath.Join(t.TempDir(), "sb"), 1024*1024)

	_, dtRev, err := docTypeStore.GetBySlug(context.Background(), "system-architecture")
	if err != nil {
		t.Fatal(err)
	}
	var meta doctype.Meta
	if err := json.Unmarshal(dtRev.MetaJSON, &meta); err != nil {
		t.Fatal(err)
	}
	slotID := meta.Slots[0].SlotID
	doc, err := docStore.GetOrCreateDocument(context.Background(), &models.Document{
		RepoID: repo.ID, Subdirectory: "modules/order", RefName: "master", DocTypeSlug: "system-architecture",
		DocTypeRevisionID: dtRev.ID, Title: "Chat SSE 契约测试", Status: models.DocStatusDraft,
	})
	if err != nil {
		t.Fatal(err)
	}
	initMD := "初始内容"
	sum := sha256.Sum256([]byte(initMD))
	secJSON, _ := json.Marshal([]models.DocumentSectionSnapshot{{
		SlotID: slotID, SectionOrder: 1, Title: meta.Slots[0].Title, Ownership: models.OwnershipAuto,
		Markdown: initMD, ContentSHA256: hex.EncodeToString(sum[:]),
	}})
	if err := docStore.AppendRevisionWithOptimisticLock(context.Background(), doc, 0, &models.DocumentRevision{
		DocumentID: doc.ID, SnapshotID: 0, CommitSHA: sha, DocTypeRevisionID: dtRev.ID,
		Source: models.RevSourceAIGenerate, SectionsJSON: datatypes.JSON(secJSON), CreatedBy: admin.ID,
	}, []models.SectionEvidence{{
		DocumentID: doc.ID, SlotID: slotID, SectionOrder: 1, Title: meta.Slots[0].Title,
		Ownership: models.OwnershipAuto, ContentSHA256: hex.EncodeToString(sum[:]),
	}}); err != nil {
		t.Fatal(err)
	}

	revSvc := NewRevisionService(docStore, docTypeStore, masterStore, driftStore, snapSvc)
	runner := &fakeAgentRunner{
		health: agent.HealthStatus{Available: true, Version: "2.6.7", InstanceGen: 1},
		chatTurnFn: func(_ context.Context, _ agent.ChatTurnRequest, onEvent agent.EventHandler) (*agent.ChatTurnResult, error) {
			onEvent(agent.AgentEvent{Type: "tool", ToolName: "read", Summary: "读取 main.go"})
			onEvent(agent.AgentEvent{Type: "delta", SessionID: "ses-sse-1", DeltaText: "说明：token=\"ghp_1234567890"})
			onEvent(agent.AgentEvent{Type: "delta", SessionID: "ses-sse-1", DeltaText: "abcdef1234567890abcdef123456\""})
			return &agent.ChatTurnResult{
				SessionID:   "ses-sse-1",
				InstanceGen: 1,
				PromptMsgID: "msg-sse-1",
				AnswerText:  "正常收尾（若流式未拦截就会泄漏）",
				Usage:       agent.UsageSummary{PromptTokens: 100, CachedPromptTokens: 20, CompletionTokens: 30},
			}, nil
		},
	}

	chatSvc := NewChatService(chatStore, docStore, docTypeStore, docTypeSvc, govStore, revSvc, snapSvc, nil, nil).
		WithModuleContext(nil, masterStore).
		WithAgentRunner(runner)

	prep, err := chatSvc.PrepareRefine(context.Background(), doc.ID, ChatRefineRequest{
		Mode: models.ChatModeAsk, ScopeType: models.ChatScopeGlobal, BaseRevisionNo: doc.CurrentRevisionNo, Prompt: "检查凭据流式阻断",
	}, admin.ID)
	if err != nil {
		t.Fatal(err)
	}

	var (
		gotToolRound bool
		gotToolName  bool
		gotErrMsg    bool
		gotBlocked   bool
		emittedText  strings.Builder
	)
	chatSvc.ExecuteRefineStream(context.Background(), prep, func(event string, payload any) error {
		m, _ := payload.(map[string]any)
		switch event {
		case "tool_call":
			if r, ok := m["round"].(int); ok && r == 1 {
				gotToolRound = true
			}
			if tn, _ := m["tool_name"].(string); tn == "read" {
				gotToolName = true
			}
		case "delta":
			if txt, _ := m["text"].(string); txt != "" {
				emittedText.WriteString(txt)
			}
		case "error":
			if m["code"] == "VERIFIER_BLOCKED" {
				gotBlocked = true
			}
			if msg, _ := m["message"].(string); msg != "" {
				gotErrMsg = true
			}
		}
		return nil
	})
	if !gotToolRound || !gotToolName {
		t.Fatalf("tool_call SSE 事件必须含 round 与 tool_name: round=%v tool_name=%v", gotToolRound, gotToolName)
	}
	if !gotBlocked || !gotErrMsg {
		t.Fatalf("跨分片明文凭据必须在流式通道拦截并返回 message: blocked=%v msg=%v", gotBlocked, gotErrMsg)
	}
	if strings.Contains(emittedText.String(), "ghp_1234567890abcdef1234567890abcdef123456") {
		t.Fatalf("流式 delta 不得泄漏完整凭据: %q", emittedText.String())
	}
}

func TestADR15_IncrementalRefreshAllSlotsEmptyFails(t *testing.T) {
	db := testdb.SetupIsolatedDB(t, config.ModuleKey)
	if err := models.SetupTestDB(t, db); err != nil {
		t.Fatalf("SetupTestDB failed: %v", err)
	}
	admin := commonModels.User{Username: "inc_fail_admin", Name: "管理员", IsAdmin: true}
	if err := db.Create(&admin).Error; err != nil {
		t.Fatal(err)
	}
	repoDir, sha := createTempGitRepoWithModules(t)
	repo := commonModels.Repository{Name: "inc-fail-repo", URL: "file://" + repoDir, Branch: "master", IsActive: true}
	if err := db.Create(&repo).Error; err != nil {
		t.Fatal(err)
	}

	masterStore := models.NewSharedMasterStore(db)
	docTypeStore := models.NewDocTypeStore(db)
	docStore := models.NewDocumentStore(db)
	snapStore := models.NewSnapshotStore(db)
	taskStore := models.NewTaskStore(db)
	govStore := models.NewGovernanceStore(db)
	_ = govStore.CreateLLMConfig(context.Background(), &models.LLMConfig{
		Name: "m1", BaseURL: "http://127.0.0.1:18080/v1", ModelName: "qwen3", IsActive: true, IsDefault: true,
	})

	registry, err := doctype.NewRegistry(filepath.Join(t.TempDir(), "dt"))
	if err != nil {
		t.Fatal(err)
	}
	docTypeSvc := NewDocTypeService(registry, docTypeStore)
	if _, err := docTypeSvc.SeedAndSyncAll(context.Background()); err != nil {
		t.Fatal(err)
	}
	snapSvc := NewSnapshotService(snapStore, stubGitSyncer{repoPath: repoDir, commitSHA: sha}, filepath.Join(t.TempDir(), "sb"), 1024*1024)

	runner := &fakeAgentRunner{
		health: agent.HealthStatus{Available: true, Version: "2.6.7", InstanceGen: 1},
		runDocFn: func(_ context.Context, _ agent.DocGenRequest, _ agent.EventHandler) (*agent.DocGenResult, error) {
			return &agent.DocGenResult{SessionID: "ses-empty", InstanceGen: 1, Slots: map[string]agent.SlotOutput{}}, nil
		},
	}

	genSvc := NewGenerationOrchestrator(masterStore, docTypeStore, docTypeSvc, snapSvc, taskStore, docStore, govStore, 4).
		WithGovernance(NewActiveLeaseManager(), nil).
		WithAgentRunner(runner, 2)

	_, dtRev, err := docTypeStore.GetBySlug(context.Background(), "system-architecture")
	if err != nil {
		t.Fatal(err)
	}
	var meta doctype.Meta
	if err := json.Unmarshal(dtRev.MetaJSON, &meta); err != nil {
		t.Fatal(err)
	}
	targetID := meta.Slots[0].SlotID
	doc, err := docStore.GetOrCreateDocument(context.Background(), &models.Document{
		RepoID: repo.ID, Subdirectory: "modules/order", RefName: "master", DocTypeSlug: "system-architecture",
		DocTypeRevisionID: dtRev.ID, Title: "增量空槽位失败测试", Status: models.DocStatusDraft,
	})
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256([]byte("init"))
	secJSON, _ := json.Marshal([]models.DocumentSectionSnapshot{{
		SlotID: targetID, SectionOrder: 1, Title: meta.Slots[0].Title, Ownership: models.OwnershipAuto,
		Markdown: "init", ContentSHA256: hex.EncodeToString(sum[:]),
	}})
	if err := docStore.AppendRevisionWithOptimisticLock(context.Background(), doc, 0, &models.DocumentRevision{
		DocumentID: doc.ID, SnapshotID: 0, CommitSHA: sha, DocTypeRevisionID: dtRev.ID,
		Source: models.RevSourceAIGenerate, SectionsJSON: datatypes.JSON(secJSON), CreatedBy: admin.ID,
	}, []models.SectionEvidence{{
		DocumentID: doc.ID, SlotID: targetID, SectionOrder: 1, Title: meta.Slots[0].Title,
		Ownership: models.OwnershipAuto, ContentSHA256: hex.EncodeToString(sum[:]),
	}}); err != nil {
		t.Fatal(err)
	}

	taskVO, err := genSvc.SubmitIncrementalRefreshTask(context.Background(), IncrementalRefreshTaskInput{
		Document:     doc,
		TargetSlots:  []string{targetID},
		NeedSyncCode: true,
	}, admin.ID)
	if err != nil {
		t.Fatal(err)
	}
	genSvc.WaitAll()

	gotDetail, err := genSvc.GetTaskDetail(context.Background(), taskVO.ID)
	if err != nil {
		t.Fatal(err)
	}
	if gotDetail.Status != models.TaskStatusFailed || gotDetail.ErrorCode != "ALL_SLOTS_FAILED" {
		t.Fatalf("增量刷新返回空槽位且无错误时必须收敛为 failed/ALL_SLOTS_FAILED，实际 status=%s code=%s", gotDetail.Status, gotDetail.ErrorCode)
	}
}

func TestADR15_DataAndContractInitialLockedSeedAndSecondRunSkipped(t *testing.T) {
	db := testdb.SetupIsolatedDB(t, config.ModuleKey)
	if err := models.SetupTestDB(t, db); err != nil {
		t.Fatal(err)
	}
	admin := commonModels.User{Username: "dac_admin", Name: "管理员", IsAdmin: true}
	if err := db.Create(&admin).Error; err != nil {
		t.Fatal(err)
	}
	repoDir, sha := createTempGitRepoWithModules(t)
	repo := commonModels.Repository{Name: "dac-repo", URL: "file://" + repoDir, Branch: "master", IsActive: true}
	if err := db.Create(&repo).Error; err != nil {
		t.Fatal(err)
	}

	masterStore := models.NewSharedMasterStore(db)
	docTypeStore := models.NewDocTypeStore(db)
	docStore := models.NewDocumentStore(db)
	snapStore := models.NewSnapshotStore(db)
	taskStore := models.NewTaskStore(db)
	govStore := models.NewGovernanceStore(db)
	_ = govStore.CreateLLMConfig(context.Background(), &models.LLMConfig{
		Name: "m1", BaseURL: "http://127.0.0.1:18080/v1", ModelName: "qwen3", IsActive: true, IsDefault: true,
	})

	registry, err := doctype.NewRegistry(filepath.Join(t.TempDir(), "dt"))
	if err != nil {
		t.Fatal(err)
	}
	docTypeSvc := NewDocTypeService(registry, docTypeStore)
	if _, err := docTypeSvc.SeedAndSyncAll(context.Background()); err != nil {
		t.Fatal(err)
	}
	snapSvc := NewSnapshotService(snapStore, stubGitSyncer{repoPath: repoDir, commitSHA: sha}, filepath.Join(t.TempDir(), "sb"), 1024*1024)

	var mu sync.Mutex
	var firstRunSeedFlag bool
	var secondRunSawLocked bool
	runNo := 0
	runner := &fakeAgentRunner{
		health: agent.HealthStatus{Available: true, Version: "2.6.7", InstanceGen: 1},
		runDocFn: func(_ context.Context, req agent.DocGenRequest, _ agent.EventHandler) (*agent.DocGenResult, error) {
			mu.Lock()
			runNo++
			cur := runNo
			mu.Unlock()
			slots := make(map[string]agent.SlotOutput, len(req.Slots))
			for _, sl := range req.Slots {
				if sl.SlotID == "contract_invariants" {
					mu.Lock()
					if cur == 1 {
						firstRunSeedFlag = sl.AllowInitialLockedSeed
					} else {
						secondRunSawLocked = true
					}
					mu.Unlock()
				}
				out := agent.SlotOutput{
					SlotID:   sl.SlotID,
					Markdown: "章节初始生成内容，确保长度满足校验阈值：" + sl.SlotID + "。",
				}
				slots[sl.SlotID] = out
				if req.OnSlotCompleted != nil {
					_ = req.OnSlotCompleted(out)
				}
			}
			return &agent.DocGenResult{SessionID: "ses-dac", InstanceGen: 1, Slots: slots}, nil
		},
	}

	genSvc := NewGenerationOrchestrator(masterStore, docTypeStore, docTypeSvc, snapSvc, taskStore, docStore, govStore, 4).
		WithGovernance(NewActiveLeaseManager(), nil).
		WithAgentRunner(runner, 2)

	// 1. 首次生成：contract_invariants 必须携带 AllowInitialLockedSeed=true 并成功落盘
	submit1, err := genSvc.SubmitGenerateTask(context.Background(), GenerateTaskRequest{
		RepoID:       repo.ID,
		Subdirectory: "modules/order",
		RefName:      "master",
		DocTypes:     []string{"data-and-contract"},
		Mode:         "generate",
	}, admin.ID)
	if err != nil {
		t.Fatalf("首次提交失败: %v", err)
	}
	genSvc.WaitAll()
	detail1, err := genSvc.GetTaskDetail(context.Background(), submit1.ID)
	if err != nil || detail1.Status != models.TaskStatusReady {
		t.Fatalf("首次生成期望 ready，got=%+v err=%v", detail1, err)
	}
	if !firstRunSeedFlag {
		t.Fatal("首次生成时必须为无既有正文的 contract_invariants 设置 AllowInitialLockedSeed=true")
	}
	var lockedSlot1 *GenSlotTaskVO
	for i := range detail1.SlotTasks {
		if detail1.SlotTasks[i].SlotID == "contract_invariants" {
			lockedSlot1 = &detail1.SlotTasks[i]
		}
	}
	if lockedSlot1 == nil || lockedSlot1.Status != models.SlotTaskCompleted {
		t.Fatalf("首次生成 contract_invariants 应 completed，实际: %+v", lockedSlot1)
	}

	// 2. 二次重新生成：contract_invariants 已有非空正文，应标记 skipped_locked 且内容字节级不变
	submit2, err := genSvc.SubmitGenerateTask(context.Background(), GenerateTaskRequest{
		RepoID:       repo.ID,
		Subdirectory: "modules/order",
		RefName:      "master",
		DocTypes:     []string{"data-and-contract"},
		Mode:         "regenerate",
	}, admin.ID)
	if err != nil {
		t.Fatalf("二次提交失败: %v", err)
	}
	genSvc.WaitAll()
	detail2, err := genSvc.GetTaskDetail(context.Background(), submit2.ID)
	if err != nil || detail2.Status != models.TaskStatusReady {
		t.Fatalf("二次生成期望 ready，got=%+v err=%v", detail2, err)
	}
	if secondRunSawLocked {
		t.Fatal("二次重生成严禁将已有正文的 contract_invariants 再次下发给 OpenCode")
	}
	var lockedSlot2 *GenSlotTaskVO
	for i := range detail2.SlotTasks {
		if detail2.SlotTasks[i].SlotID == "contract_invariants" {
			lockedSlot2 = &detail2.SlotTasks[i]
		}
	}
	if lockedSlot2 == nil || lockedSlot2.Status != models.SlotTaskSkippedLocked {
		t.Fatalf("二次重生成 contract_invariants 应为 skipped_locked，实际: %+v", lockedSlot2)
	}
}

func TestADR15_RetrySlotPublishesEventsSetsErrorAndNoDoubleAttempt(t *testing.T) {
	db := testdb.SetupIsolatedDB(t, config.ModuleKey)
	if err := models.SetupTestDB(t, db); err != nil {
		t.Fatal(err)
	}
	admin := commonModels.User{Username: "retry_ev_admin", Name: "管理员", IsAdmin: true}
	if err := db.Create(&admin).Error; err != nil {
		t.Fatal(err)
	}
	repoDir, sha := createTempGitRepoWithModules(t)
	repo := commonModels.Repository{Name: "retry-ev-repo", URL: "file://" + repoDir, Branch: "master", IsActive: true}
	if err := db.Create(&repo).Error; err != nil {
		t.Fatal(err)
	}

	masterStore := models.NewSharedMasterStore(db)
	docTypeStore := models.NewDocTypeStore(db)
	docStore := models.NewDocumentStore(db)
	snapStore := models.NewSnapshotStore(db)
	taskStore := models.NewTaskStore(db)
	govStore := models.NewGovernanceStore(db)
	_ = govStore.CreateLLMConfig(context.Background(), &models.LLMConfig{
		Name: "m1", BaseURL: "http://127.0.0.1:18080/v1", ModelName: "qwen3", IsActive: true, IsDefault: true,
	})

	registry, err := doctype.NewRegistry(filepath.Join(t.TempDir(), "dt"))
	if err != nil {
		t.Fatal(err)
	}
	docTypeSvc := NewDocTypeService(registry, docTypeStore)
	if _, err := docTypeSvc.SeedAndSyncAll(context.Background()); err != nil {
		t.Fatal(err)
	}
	snapSvc := NewSnapshotService(snapStore, stubGitSyncer{repoPath: repoDir, commitSHA: sha}, filepath.Join(t.TempDir(), "sb"), 1024*1024)

	var mu sync.Mutex
	phase := 0
	runner := &fakeAgentRunner{
		health: agent.HealthStatus{Available: true, Version: "2.6.7", InstanceGen: 1},
		runDocFn: func(_ context.Context, req agent.DocGenRequest, onEvent agent.EventHandler) (*agent.DocGenResult, error) {
			mu.Lock()
			curPhase := phase
			mu.Unlock()
			slots := make(map[string]agent.SlotOutput)
			for _, sl := range req.Slots {
				// 第 0 阶段故意漏返回 contract_invariants，第 1 阶段重试返回空，第 2 阶段重试成功
				if sl.SlotID == "contract_invariants" && curPhase < 2 {
					continue
				}
				if curPhase == 2 && onEvent != nil {
					onEvent(agent.AgentEvent{Type: "tool", ToolName: "read", Summary: "读取 proto/order.proto"})
				}
				out := agent.SlotOutput{
					SlotID:   sl.SlotID,
					Markdown: "有效章节正文内容，满足长度要求：" + sl.SlotID + "。",
				}
				slots[sl.SlotID] = out
				if req.OnSlotCompleted != nil {
					_ = req.OnSlotCompleted(out)
				}
			}
			return &agent.DocGenResult{SessionID: "ses-retry", InstanceGen: 1, Slots: slots}, nil
		},
	}

	genSvc := NewGenerationOrchestrator(masterStore, docTypeStore, docTypeSvc, snapSvc, taskStore, docStore, govStore, 4).
		WithGovernance(NewActiveLeaseManager(), nil).
		WithAgentRunner(runner, 2)

	submit, err := genSvc.SubmitGenerateTask(context.Background(), GenerateTaskRequest{
		RepoID:       repo.ID,
		Subdirectory: "modules/order",
		RefName:      "master",
		DocTypes:     []string{"data-and-contract"},
		Mode:         "generate",
	}, admin.ID)
	if err != nil {
		t.Fatal(err)
	}
	genSvc.WaitAll()

	detail, err := genSvc.GetTaskDetail(context.Background(), submit.ID)
	if err != nil {
		t.Fatal(err)
	}
	var failedSlot *GenSlotTaskVO
	for i := range detail.SlotTasks {
		if detail.SlotTasks[i].SlotID == "contract_invariants" {
			failedSlot = &detail.SlotTasks[i]
		}
	}
	if failedSlot == nil || failedSlot.Status != models.SlotTaskFailed {
		t.Fatalf("期望 contract_invariants 首次因缺失输出而失败，实际: %+v", failedSlot)
	}
	if strings.TrimSpace(failedSlot.ErrorMessage) == "" {
		t.Fatal("失败槽位必须写入可读的非空 ErrorMessage")
	}

	// 订阅事件流并验证重试失败会发布 step 与 slot_failed
	_, ch, unsub := genSvc.EventHub().Subscribe(submit.ID)
	defer unsub()

	mu.Lock()
	phase = 1
	mu.Unlock()
	if _, err := genSvc.RetrySlotTask(context.Background(), submit.ID, failedSlot.ID, admin.ID); err != nil {
		t.Fatalf("第 1 次 RetrySlotTask 失败: %v", err)
	}
	genSvc.WaitAll()

	var sawRetryStep, sawRetryFail bool
	drain := func() []TaskEventVO {
		var out []TaskEventVO
		for {
			select {
			case ev := <-ch:
				out = append(out, ev)
			default:
				return out
			}
		}
	}
	for _, ev := range drain() {
		if ev.Type == "step" && ev.SlotID == "contract_invariants" {
			sawRetryStep = true
		}
		if ev.Type == "slot_failed" && ev.SlotID == "contract_invariants" {
			sawRetryFail = true
		}
	}
	if !sawRetryStep || !sawRetryFail {
		t.Fatalf("重试失败必须发布 step 与 slot_failed 事件: step=%v fail=%v", sawRetryStep, sawRetryFail)
	}

	// 第 2 次重试成功：验证发布 slot_done 且 AttemptCount 不重复累加（初始 0 + 2 次重试 = 2）
	mu.Lock()
	phase = 2
	mu.Unlock()
	if _, err := genSvc.RetrySlotTask(context.Background(), submit.ID, failedSlot.ID, admin.ID); err != nil {
		t.Fatalf("第 2 次 RetrySlotTask 失败: %v", err)
	}
	genSvc.WaitAll()

	var sawSlotDone bool
	for _, ev := range drain() {
		if ev.Type == "slot_done" && ev.SlotID == "contract_invariants" {
			sawSlotDone = true
		}
	}
	if !sawSlotDone {
		t.Fatal("重试成功必须向 EventHub 发布 slot_done 事件")
	}

	detailAfter, err := genSvc.GetTaskDetail(context.Background(), submit.ID)
	if err != nil {
		t.Fatal(err)
	}
	var retriedSlot *GenSlotTaskVO
	for i := range detailAfter.SlotTasks {
		if detailAfter.SlotTasks[i].SlotID == "contract_invariants" {
			retriedSlot = &detailAfter.SlotTasks[i]
		}
	}
	if retriedSlot == nil || retriedSlot.Status != models.SlotTaskCompleted {
		t.Fatalf("重试后 contract_invariants 应为 completed，实际: %+v", retriedSlot)
	}
	if retriedSlot.AttemptCount != 2 {
		t.Fatalf("AttemptCount 不应重复累加，期望 2，实际 %d", retriedSlot.AttemptCount)
	}
}
