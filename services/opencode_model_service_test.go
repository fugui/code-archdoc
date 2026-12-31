package services

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"code-archdoc/models"
	"code-archdoc/pkg/agent"
	"code-archdoc/pkg/refdoc"
	commonModels "code-common/backend/models"

	"gorm.io/datatypes"
)

type stubCatalogRunner struct {
	fakeAgentRunner
	catalog   *agent.ModelCatalog
	reloadCnt int
}

func (r *stubCatalogRunner) ListAvailableModels(_ context.Context) (*agent.ModelCatalog, error) {
	return r.catalog, nil
}

func (r *stubCatalogRunner) ReloadRuntime(_ context.Context) error {
	r.reloadCnt++
	return nil
}

func TestOpenCodeModelService_PriorityPersistenceAndCatalog(t *testing.T) {
	ctx := context.Background()
	settingsPath := filepath.Join(t.TempDir(), "opencode_model_settings.json")
	runner := &stubCatalogRunner{
		catalog: &agent.ModelCatalog{
			Available:    true,
			DefaultModel: "zhipuai-coding-plan/glm-5.3-flash",
			Models: []agent.AvailableModel{
				{ID: "zhipuai-coding-plan/glm-5.3-flash", ProviderID: "zhipuai-coding-plan", ModelID: "glm-5.3-flash", Name: "GLM-5.3-Flash", IsDefault: true},
				{ID: "vllm//model", ProviderID: "vllm", ModelID: "/model", Name: "Local vLLM"},
			},
		},
	}

	svc := NewOpenCodeModelService(runner, settingsPath, nil)

	// 1. 初始零配置：四级回退最终返回空 OpenCodeModel，交由宿主机 opencode.json 默认决定
	ref, err := svc.ResolveAgentModelRef(ctx, "", "")
	if err != nil {
		t.Fatalf("零配置 ResolveAgentModelRef 不应报错: %v", err)
	}
	if ref.OpenCodeModel != "" || ref.ModelID != "" {
		t.Fatalf("零配置应返回空 ModelRef 走系统默认，got=%+v", ref)
	}

	// 2. 非法格式拒绝
	if _, _, err := svc.SetDefaultModel("no-slash-model"); err == nil {
		t.Fatal("缺少 '/' 的非法模型名应被拒绝")
	}
	if _, _, err := svc.SetDefaultModel("bad /model"); err == nil {
		t.Fatal("包含空白的模型名应被拒绝")
	}

	// 3. 合法设置（含 vllm//model 前导斜杠）并验证持久化重启加载
	prev, next, err := svc.SetDefaultModel("vllm//model")
	if err != nil || prev != "" || next != "vllm//model" {
		t.Fatalf("SetDefaultModel 失败: prev=%q next=%q err=%v", prev, next, err)
	}
	svcReloaded := NewOpenCodeModelService(runner, settingsPath, nil)
	if svcReloaded.GetDefaultModel() != "vllm//model" {
		t.Fatalf("持久化重新加载后默认模型不匹配: got=%q", svcReloaded.GetDefaultModel())
	}

	// 4. 验证优先级：taskOverride > docTypePreferred > configuredDefault > system default
	rDef, err := svcReloaded.ResolveAgentModelRef(ctx, "", "")
	if err != nil || rDef.OpenCodeModel != "vllm//model" {
		t.Fatalf("应命中平台默认 vllm//model，got=%+v err=%v", rDef, err)
	}
	rDT, err := svcReloaded.ResolveAgentModelRef(ctx, "", "zhipuai-coding-plan/glm-5.3")
	if err != nil || rDT.OpenCodeModel != "zhipuai-coding-plan/glm-5.3" {
		t.Fatalf("应命中 DocType 指定模型，got=%+v err=%v", rDT, err)
	}
	rTask, err := svcReloaded.ResolveAgentModelRef(ctx, "openai/gpt-5", "zhipuai-coding-plan/glm-5.3")
	if err != nil || rTask.OpenCodeModel != "openai/gpt-5" {
		t.Fatalf("应命中任务当次覆盖模型，got=%+v err=%v", rTask, err)
	}

	// 5. Catalog 合并信息正确 & ReloadRuntime 可调用
	cat, err := svcReloaded.GetModelCatalog(ctx)
	if err != nil || !cat.Available || cat.SystemDefault != "zhipuai-coding-plan/glm-5.3-flash" || cat.EffectiveDefault != "vllm//model" {
		t.Fatalf("GetModelCatalog 返回异常: %+v err=%v", cat, err)
	}
	if _, err := svcReloaded.ReloadRuntime(ctx); err != nil || runner.reloadCnt != 1 {
		t.Fatalf("ReloadRuntime 失败: cnt=%d err=%v", runner.reloadCnt, err)
	}
}

func TestRefDocService_RefineRefDocViaOpenCodeRunner(t *testing.T) {
	ctx := context.Background()
	refDocsDir := filepath.Join(t.TempDir(), "ref_docs")
	docContent := "# 架构概述\n\n原始参考文档内容。\n"
	docDir := filepath.Join(refDocsDir, "1")
	if err := os.MkdirAll(docDir, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(docDir, "v1.md"), []byte(docContent), 0o640); err != nil {
		t.Fatal(err)
	}

	doc := &models.ReferenceDoc{
		ID:              1,
		Title:           "订单架构参考",
		DocKind:         models.RefDocKindArchDesign,
		OwnerScopeKey:   "system",
		OwnerScopeLevel: models.RefDocScopeSystem,
		CurrentVersion:  1,
		Status:          models.RefDocStatusActive,
		TOCJSON:         []byte(`[{"section_id":"sec-1","title":"架构概述","level":1,"start_line":1,"end_line":3}]`),
	}
	refRepo := &stubRefDocRepo{
		docs: []models.ReferenceDoc{*doc},
	}
	master := &stubChatMasterRepo{}
	refSvc, err := NewRefDocService(refRepo, master, NewRBACService(master), refDocsDir, 524288)
	if err != nil {
		t.Fatal(err)
	}

	var gotModel agent.ModelRef
	var gotPrompt string
	runner := &fakeAgentRunner{
		health: agent.HealthStatus{Available: true, InstanceGen: 1},
		chatTurnFn: func(_ context.Context, req agent.ChatTurnRequest, _ agent.EventHandler) (*agent.ChatTurnResult, error) {
			gotModel = req.Model
			gotPrompt = req.Prompt
			out, _ := json.Marshal(map[string]any{
				"answer_md":        "已润色参考文档表述。",
				"revised_markdown": "# 架构概述\n\n润色后的参考文档内容。\n",
			})
			return &agent.ChatTurnResult{
				SessionID:   "ses-refdoc",
				InstanceGen: 1,
				AnswerText:  string(out),
				Usage:       agent.UsageSummary{PromptTokens: 40, CompletionTokens: 20},
			}, nil
		},
	}
	ocModelSvc := NewOpenCodeModelService(runner, filepath.Join(t.TempDir(), "settings.json"), nil)
	_, _, _ = ocModelSvc.SetDefaultModel("zhipuai-coding-plan/glm-5.3-flash")
	refSvc.WithOpenCodeRefine(runner, ocModelSvc)

	admin := &commonModels.User{
		IsAdmin: true,
		Roles:   datatypes.JSON(`["super_admin","archdoc_admin"]`),
	}
	admin.ID = 1
	resp, err := refSvc.RefineRefDoc(ctx, 1, RefineRefDocRequest{
		ScopeType: refdoc.RefineScopeFull,
		Mode:      refdoc.RefineModeRevise,
		Prompt:    "润色语言",
	}, admin)
	if err != nil {
		t.Fatalf("OpenCode 驱动的 RefineRefDoc 失败: %v", err)
	}
	if gotModel.OpenCodeModel != "zhipuai-coding-plan/glm-5.3-flash" {
		t.Fatalf("期望使用平台默认模型，实际 %+v", gotModel)
	}
	if !strings.Contains(gotPrompt, "原始参考文档内容") {
		t.Fatalf("期望 Prompt 包含原文，实际:\n%s", gotPrompt)
	}
	if !strings.Contains(resp.ProposedFullMarkdown, "润色后的参考文档内容") || resp.UnifiedDiff == "" {
		t.Fatalf("期望返回有效修订与 unified diff，got=%+v", resp)
	}
}
