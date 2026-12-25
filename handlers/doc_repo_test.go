package handlers_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"code-archdoc/config"
	"code-archdoc/handlers"
	"code-archdoc/internal/testutil"
	"code-archdoc/models"
	"code-archdoc/pkg/gitprovider"
	"code-archdoc/pkg/security"
	"code-archdoc/services"
	commonAudit "code-common/backend/audit"
	commonAuth "code-common/backend/auth"
	"code-common/backend/gitsync"
	commonModels "code-common/backend/models"

	"github.com/gin-gonic/gin"
	"gorm.io/datatypes"
)

type httpFakeGitSyncer struct {
	commitSHA string
	files     map[string]string
}

func (f *httpFakeGitSyncer) Sync(_ context.Context, opts gitsync.SyncOptions) (*gitsync.SyncResult, error) {
	if err := os.MkdirAll(opts.LocalPath, 0o755); err != nil {
		return nil, err
	}
	for rel, content := range f.files {
		full := filepath.Join(opts.LocalPath, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			return nil, err
		}
		if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
			return nil, err
		}
	}
	return &gitsync.SyncResult{
		LocalPath:      opts.LocalPath,
		ResolvedBranch: opts.Branch,
		CommitSHA:      f.commitSHA,
	}, nil
}

type httpFakeProvider struct {
	lastToken string
}

func (p *httpFakeProvider) EnsureBranch(_ context.Context, _, _, _ string) error { return nil }
func (p *httpFakeProvider) CommitFiles(_ context.Context, _ string, _ gitprovider.CommitRequest) (*gitprovider.CommitResult, error) {
	return &gitprovider.CommitResult{ID: "abcdef1234567890", ShortID: "abcdef12"}, nil
}
func (p *httpFakeProvider) ListOpenMergeRequests(_ context.Context, _, _, _ string) ([]gitprovider.MergeRequest, error) {
	return []gitprovider.MergeRequest{}, nil
}
func (p *httpFakeProvider) CreateOrUpdateMergeRequest(_ context.Context, _ string, req gitprovider.UpsertMRRequest) (*gitprovider.MergeRequest, bool, error) {
	return &gitprovider.MergeRequest{
		ID:           "77",
		IID:          77,
		Title:        req.Title,
		SourceBranch: req.SourceBranch,
		TargetBranch: req.TargetBranch,
		WebURL:       "https://codearts.internal/mrs/77",
	}, true, nil
}
func (p *httpFakeProvider) PostMergeRequestNote(_ context.Context, _ string, _ int64, body string) (*gitprovider.MRNote, error) {
	return &gitprovider.MRNote{ID: 1, Body: body}, nil
}
func (p *httpFakeProvider) ListMergeRequestChangedFiles(_ context.Context, _ string, _ int64) ([]string, error) {
	return nil, nil
}

func TestDocRepoAndGitAuthHTTPEndpoints(t *testing.T) {
	gin.SetMode(gin.TestMode)
	db := testutil.SetupArchdocDB(t)

	config.AppConfig.Auth.JWTSecret = "docrepo-http-test-jwt-secret-0123456789"
	config.AppConfig.Auth.StandaloneMode = true
	config.AppConfig.CodeArts = config.CodeArtsSection{
		BaseURL:        "",
		Token:          "",
		TimeoutSeconds: 15,
	}

	masterStore := models.NewSharedMasterStore(db)
	docStore := models.NewDocumentStore(db)
	snapStore := models.NewSnapshotStore(db)
	taskStore := models.NewTaskStore(db)
	driftStore := models.NewDriftStore(db)
	govStore := models.NewGovernanceStore(db)
	refDocStore := models.NewReferenceDocStore(db)
	docRepoStore := models.NewDocRepoStore(db)

	rbacSvc := services.NewRBACService(masterStore)
	refDocSvc, err := services.NewRefDocService(refDocStore, masterStore, rbacSvc, filepath.Join(t.TempDir(), "ref_docs"), 524288)
	if err != nil {
		t.Fatal(err)
	}
	fakeSync := &httpFakeGitSyncer{
		commitSHA: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
		files: map[string]string{
			"docs/overview.md": "# 产品 A 文档\n\n从 Git 仓拉取的测试内容。\n",
		},
	}
	fakeProv := &httpFakeProvider{}
	encKey := security.DeriveAES256Key("http-test-enc-key")
	docRepoSvc := services.NewDocRepoService(docRepoStore, refDocStore, refDocSvc, masterStore, rbacSvc, filepath.Join(t.TempDir(), "sandboxes")).
		WithGitSyncer(fakeSync).
		WithEncryptionKeyGetter(func() []byte { return encKey }).
		WithProviderFactory(func(cfg gitprovider.CodeArtsConfig) (gitprovider.Provider, error) {
			fakeProv.lastToken = cfg.Token
			return fakeProv, nil
		})
	repoSvc := services.NewRepoService(masterStore, docStore, snapStore, taskStore, driftStore, rbacSvc).
		WithRefDocRepo(refDocStore).
		WithDocRepoBindingRepo(docRepoStore)

	_ = commonAudit.Close(context.Background())
	commonAudit.Init(db, commonAudit.InitOptions{QueueCap: 64, BatchSize: 1, FlushPeriod: 20 * time.Millisecond})
	t.Cleanup(func() { _ = commonAudit.Close(context.Background()) })

	appHandlers := handlers.NewAppHandlers(rbacSvc, repoSvc, services.NewLLMConfigService(govStore), nil, nil).
		WithRefDocService(refDocSvc).
		WithDocRepoService(docRepoSvc)
	r := gin.New()
	r.Use(commonAudit.Middleware(config.ModuleKey))
	appHandlers.RegisterRoutes(r, db)

	admin := &commonModels.User{Username: "adm_dr", Email: "adm_dr@test.local", Name: "管理员", Roles: datatypes.JSON(`["archdoc_admin"]`), IsActive: true}
	dev := &commonModels.User{Username: "dev_dr", Email: "dev_dr@test.local", Name: "普通用户", Roles: datatypes.JSON(`["user"]`), IsActive: true}
	if err := db.Create(admin).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(dev).Error; err != nil {
		t.Fatal(err)
	}
	admTok, err := commonAuth.GenerateToken(admin.ID, admin.Username, admin.Email, admin.Name, false, []string{config.AdminRole}, config.AppConfig.Auth.JWTSecret, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	devTok, err := commonAuth.GenerateToken(dev.ID, dev.Username, dev.Email, dev.Name, false, []string{"user"}, config.AppConfig.Auth.JWTSecret, time.Hour)
	if err != nil {
		t.Fatal(err)
	}

	repo := &commonModels.Repository{
		Name:      "arch-prod-http",
		ProjectID: "proj-http-1",
		URL:       "git@internal:arch/arch-prod-http.git",
		OwnerID:   admin.ID,
		Branch:    "main",
		IsActive:  true,
	}
	if err := db.Create(repo).Error; err != nil {
		t.Fatal(err)
	}
	prod := &models.ArchitectureElement{Identifier: "PROD_HTTP", NameCn: "产品H", NameEn: "Prod H", Type: models.RefDocScopeProduct, OwnerID: &admin.ID}
	if err := db.Create(prod).Error; err != nil {
		t.Fatal(err)
	}

	// 1. 未配置文档仓时同步应返 422 DOC_REPO_NOT_CONFIGURED
	w := doRefDocJSONReq(r, http.MethodPost, "/api/doc-repos/sync", admTok, map[string]any{
		"scope_level":     "product",
		"arch_element_id": prod.ID,
	})
	if w.Code != http.StatusUnprocessableEntity || !strings.Contains(w.Body.String(), handlers.ErrCodeDocRepoNotConfigured) {
		t.Fatalf("期望 422 DOC_REPO_NOT_CONFIGURED，实际 %d %s", w.Code, w.Body.String())
	}

	// 2. 普通用户越权绑定返 403
	w = doRefDocJSONReq(r, http.MethodPut, "/api/doc-repos/binding", devTok, map[string]any{
		"scope_level":     "product",
		"arch_element_id": prod.ID,
		"repo_id":         repo.ID,
	})
	if w.Code != http.StatusForbidden {
		t.Fatalf("期望 403 Forbidden，实际 %d %s", w.Code, w.Body.String())
	}

	// 3. 路径穿越返 400
	w = doRefDocJSONReq(r, http.MethodPut, "/api/doc-repos/binding", admTok, map[string]any{
		"scope_level":     "product",
		"arch_element_id": prod.ID,
		"repo_id":         repo.ID,
		"doc_root_path":   "../../etc",
	})
	if w.Code != http.StatusBadRequest {
		t.Fatalf("期望 400 BadRequest，实际 %d %s", w.Code, w.Body.String())
	}

	// 4. 管理员正常绑定 -> 查询列表 / 生效 / 候选
	w = doRefDocJSONReq(r, http.MethodPut, "/api/doc-repos/binding", admTok, map[string]any{
		"scope_level":     "product",
		"arch_element_id": prod.ID,
		"repo_id":         repo.ID,
		"doc_root_path":   "docs",
		"repo_role":       "docs_only",
	})
	if w.Code != http.StatusOK {
		t.Fatalf("绑定失败: %d %s", w.Code, w.Body.String())
	}
	for _, path := range []string{
		"/api/doc-repos",
		fmt.Sprintf("/api/doc-repos/effective?scope_level=product&arch_element_id=%d", prod.ID),
		"/api/doc-repos/candidates?search=arch-prod",
	} {
		gw := doRefDocJSONReq(r, http.MethodGet, path, admTok, nil)
		if gw.Code != http.StatusOK {
			t.Fatalf("GET %s 失败: %d %s", path, gw.Code, gw.Body.String())
		}
	}

	// 5. 同步文档仓成功 -> 生成 1 篇 git_synced 参考文档
	w = doRefDocJSONReq(r, http.MethodPost, "/api/doc-repos/sync", admTok, map[string]any{
		"scope_level":     "product",
		"arch_element_id": prod.ID,
	})
	if w.Code != http.StatusOK {
		t.Fatalf("同步失败: %d %s", w.Code, w.Body.String())
	}
	var syncResp services.DocRepoSyncResultVO
	if err := json.Unmarshal(w.Body.Bytes(), &syncResp); err != nil || syncResp.CreatedCount != 1 {
		t.Fatalf("同步响应异常: %s err=%v", w.Body.String(), err)
	}

	// 获取同步出的文档 ID
	listW := doRefDocJSONReq(r, http.MethodGet, "/api/ref-docs?status=all", admTok, nil)
	var listResp services.ReferenceDocListResponse
	if err := json.Unmarshal(listW.Body.Bytes(), &listResp); err != nil || len(listResp.Items) == 0 {
		t.Fatalf("查询参考文档异常: %s", listW.Body.String())
	}
	docID := listResp.Items[0].ID

	// 6. 未配写凭据时提 MR 返 422 GIT_AUTH_NOT_CONFIGURED
	w = doRefDocJSONReq(r, http.MethodPost, fmt.Sprintf("/api/ref-docs/%d/submit-mr", docID), admTok, map[string]any{})
	if w.Code != http.StatusUnprocessableEntity || !strings.Contains(w.Body.String(), handlers.ErrCodeGitAuthNotConfigured) {
		t.Fatalf("期望 422 GIT_AUTH_NOT_CONFIGURED，实际 %d %s", w.Code, w.Body.String())
	}

	// 7. 配置仓库独立加密授权（校验脱敏 + 测试接口 + 总览）
	secretTok := "glpat-HTTP-SECRET-8888"
	w = doRefDocJSONReq(r, http.MethodPut, fmt.Sprintf("/api/git-auth/repos/%d", repo.ID), admTok, map[string]any{
		"base_url_override": "https://codearts.internal/api/v4",
		"token":             secretTok,
		"auth_note":         "HTTP测试Token",
	})
	if w.Code != http.StatusOK || strings.Contains(w.Body.String(), "HTTP-SECRET") {
		t.Fatalf("保存仓库授权异常或泄露明文: %d %s", w.Code, w.Body.String())
	}
	ovW := doRefDocJSONReq(r, http.MethodGet, "/api/git-auth/repos", admTok, nil)
	if ovW.Code != http.StatusOK || strings.Contains(ovW.Body.String(), "HTTP-SECRET") {
		t.Fatalf("授权总览异常或泄露明文: %d %s", ovW.Code, ovW.Body.String())
	}
	testW := doRefDocJSONReq(r, http.MethodPost, fmt.Sprintf("/api/git-auth/repos/%d/test", repo.ID), admTok, nil)
	if testW.Code != http.StatusOK || !strings.Contains(testW.Body.String(), `"reachable":true`) {
		t.Fatalf("探测授权失败: %d %s", testW.Code, testW.Body.String())
	}

	// 8. 正常提交 MR -> 200 & 记录 !77
	w = doRefDocJSONReq(r, http.MethodPost, fmt.Sprintf("/api/ref-docs/%d/submit-mr", docID), admTok, map[string]any{})
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"mr_iid":77`) {
		t.Fatalf("提交 MR 失败: %d %s", w.Code, w.Body.String())
	}
	if fakeProv.lastToken != secretTok {
		t.Fatalf("未正确解密使用仓库独立 Token")
	}

	// 9. 删除仓库授权 & 删除作用域绑定
	if delW := doRefDocJSONReq(r, http.MethodDelete, fmt.Sprintf("/api/git-auth/repos/%d", repo.ID), admTok, nil); delW.Code != http.StatusOK {
		t.Fatalf("删除仓库授权失败: %d %s", delW.Code, delW.Body.String())
	}
	if delBW := doRefDocJSONReq(r, http.MethodDelete, fmt.Sprintf("/api/doc-repos/binding?scope_level=product&arch_element_id=%d", prod.ID), admTok, nil); delBW.Code != http.StatusOK {
		t.Fatalf("删除作用域绑定失败: %d %s", delBW.Code, delBW.Body.String())
	}
}
