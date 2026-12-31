package services

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"code-archdoc/config"
	"code-archdoc/models"
	"code-archdoc/pkg/gitprovider"
	"code-archdoc/pkg/security"
	"code-common/backend/gitsync"
	commonModels "code-common/backend/models"
	"code-common/backend/testdb"

	"gorm.io/datatypes"
	"gorm.io/gorm"
)

type fakeDocRepoGitSyncer struct {
	commitSHA string
	files     map[string]string
	err       error
}

func (f *fakeDocRepoGitSyncer) Sync(_ context.Context, opts gitsync.SyncOptions) (*gitsync.SyncResult, error) {
	if f.err != nil {
		return nil, f.err
	}
	if err := os.MkdirAll(opts.LocalPath, 0o755); err != nil {
		return nil, err
	}
	// 清空旧文件（保留模拟远端状态）
	entries, _ := os.ReadDir(opts.LocalPath)
	for _, e := range entries {
		_ = os.RemoveAll(filepath.Join(opts.LocalPath, e.Name()))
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

type fakeCodeArtsProvider struct {
	lastToken     string
	ensuredBranch string
	lastCommitReq gitprovider.CommitRequest
	lastMRReq     gitprovider.UpsertMRRequest
	listMRErr     error
	mrCreated     bool
	mrIID         int64
	mrURL         string
}

func (p *fakeCodeArtsProvider) EnsureBranch(_ context.Context, _, branchName, _ string) error {
	p.ensuredBranch = branchName
	return nil
}

func (p *fakeCodeArtsProvider) CommitFiles(_ context.Context, _ string, req gitprovider.CommitRequest) (*gitprovider.CommitResult, error) {
	if !req.AllowProtectedPush && (req.Branch == "main" || req.Branch == "master") {
		return nil, fmt.Errorf("protected branch push denied")
	}
	p.lastCommitReq = req
	return &gitprovider.CommitResult{
		ID:      "1234567890abcdef1234567890abcdef12345678",
		ShortID: "12345678",
	}, nil
}

func (p *fakeCodeArtsProvider) ListOpenMergeRequests(_ context.Context, _, _, _ string) ([]gitprovider.MergeRequest, error) {
	if p.listMRErr != nil {
		return nil, p.listMRErr
	}
	return []gitprovider.MergeRequest{}, nil
}

func (p *fakeCodeArtsProvider) CreateOrUpdateMergeRequest(_ context.Context, _ string, req gitprovider.UpsertMRRequest) (*gitprovider.MergeRequest, bool, error) {
	p.lastMRReq = req
	iid := p.mrIID
	if iid == 0 {
		iid = 42
	}
	u := p.mrURL
	if u == "" {
		u = fmt.Sprintf("https://codearts.internal/mrs/%d", iid)
	}
	return &gitprovider.MergeRequest{
		ID:           fmt.Sprintf("%d", iid),
		IID:          iid,
		Title:        req.Title,
		SourceBranch: req.SourceBranch,
		TargetBranch: req.TargetBranch,
		WebURL:       u,
	}, p.mrCreated, nil
}

func (p *fakeCodeArtsProvider) PostMergeRequestNote(_ context.Context, _ string, _ int64, body string) (*gitprovider.MRNote, error) {
	return &gitprovider.MRNote{ID: 1, Body: body}, nil
}

func (p *fakeCodeArtsProvider) ListMergeRequestChangedFiles(_ context.Context, _ string, _ int64) ([]string, error) {
	return nil, nil
}

func setupDocRepoTestEnv(t *testing.T) (
	*gorm.DB,
	*DocRepoService,
	*RefDocService,
	*RepoService,
	*fakeDocRepoGitSyncer,
	*fakeCodeArtsProvider,
	*commonModels.User,
	*commonModels.User,
	map[string]uint,
	*config.CodeArtsSection,
) {
	t.Helper()
	db := testdb.SetupIsolatedDB(t, config.ModuleKey)
	if err := models.SetupTestDB(t, db); err != nil {
		t.Fatalf("SetupTestDB 失败: %v", err)
	}
	pgvec, _ := models.SetupIndexSchema(db)
	indexStore := models.NewIndexStore(db, pgvec)

	admin := &commonModels.User{Username: "admin", Email: "admin@test.local", Name: "管理员", Roles: datatypes.JSON(`["archdoc_admin"]`), IsActive: true}
	normal := &commonModels.User{Username: "dev", Email: "dev@test.local", Name: "普通研发", Roles: datatypes.JSON(`["user"]`), IsActive: true}
	if err := db.Create(admin).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(normal).Error; err != nil {
		t.Fatal(err)
	}

	docsRepo := &commonModels.Repository{
		Name:      "arch-product-a",
		ProjectID: "proj-docs-a",
		URL:       "git@internal:arch/arch-product-a.git",
		HTTPURL:   "https://codearts.internal/arch/arch-product-a",
		OwnerID:   admin.ID,
		Branch:    "main",
		IsActive:  true,
	}
	bizRepo := &commonModels.Repository{
		Name:      "svc-motion-ctrl",
		ProjectID: "proj-biz-mc",
		URL:       "git@internal:mc/svc-motion-ctrl.git",
		OwnerID:   normal.ID,
		Branch:    "master",
		IsActive:  true,
	}
	orphanRepo := &commonModels.Repository{
		Name:      "svc-orphan",
		ProjectID: "proj-orphan",
		URL:       "git@internal:misc/svc-orphan.git",
		OwnerID:   normal.ID,
		Branch:    "master",
		IsActive:  true,
	}
	for _, r := range []*commonModels.Repository{docsRepo, bizRepo, orphanRepo} {
		if err := db.Create(r).Error; err != nil {
			t.Fatal(err)
		}
	}

	prod := &models.ArchitectureElement{Identifier: "PROD_A", NameCn: "产品A", NameEn: "Prod A", Type: models.RefDocScopeProduct, OwnerID: &admin.ID}
	if err := db.Create(prod).Error; err != nil {
		t.Fatal(err)
	}
	sub := &models.ArchitectureElement{Identifier: "MC", NameCn: "机器控制", NameEn: "Motion Ctrl", Type: models.RefDocScopeSubsystem, ParentID: &prod.ID, OwnerID: &normal.ID}
	if err := db.Create(sub).Error; err != nil {
		t.Fatal(err)
	}
	grp := &models.ArchitectureElement{Identifier: "MC_A", NameCn: "主控制组", NameEn: "Main Ctrl", Type: models.RefDocScopeGroup, ParentID: &sub.ID, OwnerID: &normal.ID}
	if err := db.Create(grp).Error; err != nil {
		t.Fatal(err)
	}
	mod := &models.ArchitectureElement{Identifier: "MC_MOD", NameCn: "控制模块", NameEn: "Ctrl Mod", Type: models.RefDocScopeModule, ParentID: &grp.ID, OwnerID: &normal.ID, RepoID: &bizRepo.ID}
	if err := db.Create(mod).Error; err != nil {
		t.Fatal(err)
	}

	ids := map[string]uint{
		"docs_repo":   docsRepo.ID,
		"biz_repo":    bizRepo.ID,
		"orphan_repo": orphanRepo.ID,
		"prod":        prod.ID,
		"sub":         sub.ID,
		"grp":         grp.ID,
		"mod":         mod.ID,
	}

	masterStore := models.NewSharedMasterStore(db)
	docStore := models.NewDocumentStore(db)
	snapStore := models.NewSnapshotStore(db)
	taskStore := models.NewTaskStore(db)
	driftStore := models.NewDriftStore(db)
	refDocStore := models.NewReferenceDocStore(db)
	docRepoStore := models.NewDocRepoStore(db)
	rbacSvc := NewRBACService(masterStore)

	refDocsDir := t.TempDir()
	sandboxDir := t.TempDir()
	refDocSvc, err := NewRefDocService(refDocStore, masterStore, rbacSvc, refDocsDir, 512*1024)
	if err != nil {
		t.Fatal(err)
	}

	platformCfg := &config.CodeArtsSection{
		BaseURL:        "",
		Token:          "",
		TimeoutSeconds: 15,
	}
	encKey := security.DeriveAES256Key("test-doc-repo-enc-key")
	fakeSync := &fakeDocRepoGitSyncer{commitSHA: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", files: map[string]string{}}
	fakeProv := &fakeCodeArtsProvider{mrCreated: true, mrIID: 101}

	docRepoSvc := NewDocRepoService(docRepoStore, refDocStore, refDocSvc, masterStore, rbacSvc, sandboxDir).
		WithGitSyncer(fakeSync).
		WithCodeArtsConfigGetter(func() config.CodeArtsSection { return *platformCfg }).
		WithEncryptionKeyGetter(func() []byte { return encKey }).
		WithProviderFactory(func(cfg gitprovider.CodeArtsConfig) (gitprovider.Provider, error) {
			fakeProv.lastToken = cfg.Token
			return fakeProv, nil
		}).
		WithIndexStore(indexStore)

	repoSvc := NewRepoService(masterStore, docStore, snapStore, taskStore, driftStore, rbacSvc).
		WithRefDocRepo(refDocStore).
		WithDocRepoBindingRepo(docRepoStore)

	return db, docRepoSvc, refDocSvc, repoSvc, fakeSync, fakeProv, admin, normal, ids, platformCfg
}

func TestDocRepoInheritanceAndDocsOnlyExclusion(t *testing.T) {
	ctx := context.Background()
	_, docRepoSvc, _, repoSvc, _, _, admin, normal, ids, _ := setupDocRepoTestEnv(t)

	// 1. 未配置时返回 Configured=false
	prodID := ids["prod"]
	subID := ids["sub"]
	grpID := ids["grp"]
	effEmpty, err := docRepoSvc.ResolveEffectiveDocRepo(ctx, admin, models.RefDocScopeProduct, &prodID)
	if err != nil || effEmpty.Configured {
		t.Fatalf("期望未配置状态，实际 eff=%+v err=%v", effEmpty, err)
	}

	// 2. 普通用户无权绑定产品 A（owner 是 admin）
	_, _, err = docRepoSvc.UpsertScopeDocRepo(ctx, normal, UpsertScopeDocRepoRequest{
		ScopeLevel:    models.RefDocScopeProduct,
		ArchElementID: &prodID,
		RepoID:        ids["docs_repo"],
	})
	if !errors.Is(err, ErrDocRepoForbidden) {
		t.Fatalf("期望越权返回 ErrDocRepoForbidden，实际 %v", err)
	}

	// 3. 路径穿越应被拦截
	_, _, err = docRepoSvc.UpsertScopeDocRepo(ctx, admin, UpsertScopeDocRepoRequest{
		ScopeLevel:    models.RefDocScopeProduct,
		ArchElementID: &prodID,
		RepoID:        ids["docs_repo"],
		DocRootPath:   "../secrets",
	})
	if err == nil {
		t.Fatal("期望路径穿越被拒绝")
	}

	// 4. 管理员在产品 A 绑定 docs_only 纯文档仓，子系统/功能组自动向上继承并拼接默认子目录
	bound, _, err := docRepoSvc.UpsertScopeDocRepo(ctx, admin, UpsertScopeDocRepoRequest{
		ScopeLevel:    models.RefDocScopeProduct,
		ArchElementID: &prodID,
		RepoID:        ids["docs_repo"],
		DocRootPath:   "docs",
		RepoRole:      models.DocRepoRoleDocsOnly,
	})
	if err != nil {
		t.Fatalf("绑定产品文档仓失败: %v", err)
	}
	if bound.EffectiveBranch != "main" || bound.RepoRole != models.DocRepoRoleDocsOnly {
		t.Fatalf("绑定返回值异常: %+v", bound)
	}

	effSub, err := docRepoSvc.ResolveEffectiveDocRepo(ctx, normal, models.RefDocScopeSubsystem, &subID)
	if err != nil {
		t.Fatalf("解析子系统继承文档仓失败: %v", err)
	}
	if !effSub.Configured || !effSub.IsInherited || effSub.EffectiveRootPath != "docs/subsystems/MC" {
		t.Fatalf("子系统继承路径错误: %+v", effSub)
	}

	effGrp, err := docRepoSvc.ResolveEffectiveDocRepo(ctx, normal, models.RefDocScopeGroup, &grpID)
	if err != nil {
		t.Fatalf("解析功能组继承文档仓失败: %v", err)
	}
	if !effGrp.IsInherited || effGrp.EffectiveRootPath != "docs/subsystems/MC/groups/MC_A" {
		t.Fatalf("功能组继承路径错误: %+v", effGrp)
	}

	// 5. 全景树展示 doc_repo 且 docs_only 仓自动从 unassigned_repo_count 中排除（仅剩 svc-orphan）
	tree, err := repoSvc.GetArchTree(ctx, admin, RepoCoverageFilter{})
	if err != nil {
		t.Fatalf("GetArchTree 失败: %v", err)
	}
	if tree.Summary.UnassignedRepoCount != 1 {
		t.Fatalf("期望排除 docs_only 仓后未关联仓数为 1，实际 %d", tree.Summary.UnassignedRepoCount)
	}
	if len(tree.Nodes) == 0 || tree.Nodes[0].DocRepo == nil || tree.Nodes[0].DocRepo.RepoID != ids["docs_repo"] {
		t.Fatalf("期望产品节点携带 DocRepo 摘要，实际 %+v", tree.Nodes)
	}
	cov, err := repoSvc.ListRepoCoverage(ctx, admin, RepoCoverageFilter{ArchBinding: ArchBindingFilterUnboundRepo})
	if err != nil {
		t.Fatalf("ListRepoCoverage 失败: %v", err)
	}
	for _, it := range cov.Items {
		if it.RepoID == ids["docs_repo"] {
			t.Fatalf("docs_only 纯文档仓不应出现在 unbound_repo 列表中: %+v", it)
		}
	}

	// 6. 子系统显式覆盖后删除绑定应回退继承产品 A
	_, _, err = docRepoSvc.UpsertScopeDocRepo(ctx, normal, UpsertScopeDocRepoRequest{
		ScopeLevel:    models.RefDocScopeSubsystem,
		ArchElementID: &subID,
		RepoID:        ids["biz_repo"],
		DocRootPath:   "docs/subsys",
		RepoRole:      models.DocRepoRoleMixed,
	})
	if err != nil {
		t.Fatalf("子系统显式覆盖绑定失败: %v", err)
	}
	effSubOverride, _ := docRepoSvc.ResolveEffectiveDocRepo(ctx, normal, models.RefDocScopeSubsystem, &subID)
	if effSubOverride.IsInherited || effSubOverride.RepoID != ids["biz_repo"] || effSubOverride.EffectiveRootPath != "docs/subsys" {
		t.Fatalf("显式覆盖结果异常: %+v", effSubOverride)
	}
	if _, err := docRepoSvc.DeleteScopeDocRepo(ctx, normal, models.RefDocScopeSubsystem, &subID); err != nil {
		t.Fatalf("删除显式绑定失败: %v", err)
	}
	effSubBack, _ := docRepoSvc.ResolveEffectiveDocRepo(ctx, normal, models.RefDocScopeSubsystem, &subID)
	if !effSubBack.IsInherited || effSubBack.RepoID != ids["docs_repo"] {
		t.Fatalf("删除后应回退继承产品仓，实际 %+v", effSubBack)
	}
}

func TestDualTrackGitAuthAndMasking(t *testing.T) {
	ctx := context.Background()
	db, docRepoSvc, _, _, _, fakeProv, admin, normal, ids, platformCfg := setupDocRepoTestEnv(t)

	var docsRepo commonModels.Repository
	if err := db.First(&docsRepo, ids["docs_repo"]).Error; err != nil {
		t.Fatal(err)
	}

	// 1. 平台与仓库均未配置 -> ErrGitAuthNotConfigured
	if _, _, _, _, err := docRepoSvc.ResolveCodeArtsClient(ctx, &docsRepo); !errors.Is(err, models.ErrGitAuthNotConfigured) {
		t.Fatalf("期望未配置返回 ErrGitAuthNotConfigured，实际 %v", err)
	}

	// 2. 仅配置平台默认 -> 走 platform_default
	platformCfg.BaseURL = "https://codearts.internal/api/v4"
	platformCfg.Token = "glpat-PLATFORM-SECRET-1111"
	_, src, _, _, err := docRepoSvc.ResolveCodeArtsClient(ctx, &docsRepo)
	if err != nil || src != "platform_default" || fakeProv.lastToken != platformCfg.Token {
		t.Fatalf("期望走 platform_default，实际 src=%s tok=%s err=%v", src, fakeProv.lastToken, err)
	}

	// 3. 配置仓库独立加密授权 -> 优先级高于平台默认且脱敏不泄露明文
	secretRepoTok := "glpat-REPO-OVERRIDE-9999"
	vo, snap, err := docRepoSvc.UpsertRepoGitAuth(ctx, admin, docsRepo.ID, UpsertRepoGitAuthRequest{
		Token:    secretRepoTok,
		AuthNote: "产品A文档仓专用Token",
	})
	if err != nil {
		t.Fatalf("保存仓库独立授权失败: %v", err)
	}
	if strings.Contains(vo.TokenMasked, "OVERRIDE") || strings.Contains(snap.TokenMasked, "OVERRIDE") {
		t.Fatalf("脱敏字段泄露了明文: vo=%s snap=%s", vo.TokenMasked, snap.TokenMasked)
	}
	// 非管理员无权编辑他人仓库授权
	if _, _, err := docRepoSvc.UpsertRepoGitAuth(ctx, normal, docsRepo.ID, UpsertRepoGitAuthRequest{Token: "evil"}); !errors.Is(err, ErrDocRepoForbidden) {
		t.Fatalf("期望普通用户越权编辑返回 ErrDocRepoForbidden，实际 %v", err)
	}

	_, src2, _, _, err := docRepoSvc.ResolveCodeArtsClient(ctx, &docsRepo)
	if err != nil || src2 != "repo_override" || fakeProv.lastToken != secretRepoTok {
		t.Fatalf("期望仓库级覆盖优先，实际 src=%s tok=%s err=%v", src2, fakeProv.lastToken, err)
	}

	// 4. TestRepoGitAuth 正常与 403 鉴权拒绝
	testOK, err := docRepoSvc.TestRepoGitAuth(ctx, admin, docsRepo.ID)
	if err != nil || !testOK.Reachable || testOK.AuthSource != "repo_override" {
		t.Fatalf("探测应成功: %+v err=%v", testOK, err)
	}
	fakeProv.listMRErr = &gitprovider.APIError{HTTPStatus: http.StatusForbidden, Code: gitprovider.ErrCodeNoWritePermission, Message: "denied"}
	testDenied, err := docRepoSvc.TestRepoGitAuth(ctx, admin, docsRepo.ID)
	if err != nil || testDenied.Reachable || !strings.Contains(testDenied.ErrorMessage, "CH.00401008") {
		t.Fatalf("鉴权拒绝提示异常: %+v err=%v", testDenied, err)
	}

	// 5. 删除仓库独立授权 -> 回退 platform_default
	if _, err := docRepoSvc.DeleteRepoGitAuth(ctx, admin, docsRepo.ID); err != nil {
		t.Fatal(err)
	}
	_, src3, _, _, err := docRepoSvc.ResolveCodeArtsClient(ctx, &docsRepo)
	if err != nil || src3 != "platform_default" {
		t.Fatalf("删除后应回退 platform_default，实际 src=%s err=%v", src3, err)
	}
}

func TestSyncScopeDocRepoLifecycleAndSubmitMR(t *testing.T) {
	ctx := context.Background()
	_, docRepoSvc, refDocSvc, _, fakeSync, fakeProv, admin, normal, ids, platformCfg := setupDocRepoTestEnv(t)
	prodID := ids["prod"]

	platformCfg.BaseURL = "https://codearts.internal/api/v4"
	platformCfg.Token = "glpat-PLATFORM-BOT-2222"

	// 绑定产品 A 文档仓
	if _, _, err := docRepoSvc.UpsertScopeDocRepo(ctx, admin, UpsertScopeDocRepoRequest{
		ScopeLevel:    models.RefDocScopeProduct,
		ArchElementID: &prodID,
		RepoID:        ids["docs_repo"],
		DocRootPath:   "docs",
	}); err != nil {
		t.Fatal(err)
	}

	// Round 1：新建 1 篇规范文档 + 1 篇含高危明文 Token 文档（必须被门禁跳过不入库）
	fakeSync.commitSHA = "1111111111111111111111111111111111111111"
	fakeSync.files = map[string]string{
		"docs/arch.md": "---\nid: \"doc://prod-a/arch\"\ntitle: \"产品 A 总架构\"\nlayer: \"system\"\nsubsystem: \"prod-a\"\ndoc_kind: \"architecture\"\nstatus: \"active\"\nowner: \"team-arch\"\n---\n# 产品 A 总架构\n\n整体设计第一版。\n",
		"docs/leak.md": "# 泄漏测试\n\ntoken: \"glpat-1234567890abcdefghijklmnop\"\n",
	}
	res1, _, err := docRepoSvc.SyncScopeDocRepo(ctx, admin, models.RefDocScopeProduct, &prodID)
	if err != nil {
		t.Fatalf("首次同步失败: %v", err)
	}
	if res1.CreatedCount != 1 || len(res1.SkippedFiles) != 1 || res1.SkippedFiles[0].Code != "SECRET_DETECTED" {
		t.Fatalf("首次同步结果异常: %+v", res1)
	}

	// Round 2：内容不变 -> Unchanged=1
	res2, _, err := docRepoSvc.SyncScopeDocRepo(ctx, admin, models.RefDocScopeProduct, &prodID)
	if err != nil || res2.UnchangedCount != 1 || res2.CreatedCount != 0 || res2.UpdatedCount != 0 {
		t.Fatalf("幂等同步结果异常: %+v err=%v", res2, err)
	}

	// Round 3：正文变更 + 远端新增第二篇 -> Updated=1, Created=1
	fakeSync.commitSHA = "2222222222222222222222222222222222222222"
	fakeSync.files = map[string]string{
		"docs/arch.md":     "---\nid: \"doc://prod-a/arch\"\ntitle: \"产品 A 总架构\"\nlayer: \"system\"\nsubsystem: \"prod-a\"\ndoc_kind: \"architecture\"\nstatus: \"active\"\nowner: \"team-arch\"\n---\n# 产品 A 总架构\n\n整体设计第二版已更新。\n",
		"docs/glossary.md": "# 领域术语表\n\n- 急停 / E-Stop\n",
	}
	res3, _, err := docRepoSvc.SyncScopeDocRepo(ctx, admin, models.RefDocScopeProduct, &prodID)
	if err != nil || res3.UpdatedCount != 1 || res3.CreatedCount != 1 {
		t.Fatalf("增量更新同步异常: %+v err=%v", res3, err)
	}

	// 查询 synced 文档并测试 SubmitRefDocMR
	listRes, err := refDocSvc.ListRefDocs(ctx, RefDocListQuery{Status: "all", Page: 1, PageSize: 20}, admin)
	if err != nil || len(listRes.Items) != 2 {
		t.Fatalf("期望 2 篇参考文档，实际 %+v err=%v", listRes, err)
	}
	var archDocID uint
	for _, it := range listRes.Items {
		if it.SourcePath == "docs/arch.md" {
			archDocID = it.ID
			if it.Origin != models.RefDocOriginGitSynced || it.CurrentVersion != 2 {
				t.Fatalf("同步后文档状态异常: %+v", it)
			}
		}
	}

	// 越权提交 MR 拦截
	if _, _, err := docRepoSvc.SubmitRefDocMR(ctx, normal, archDocID, SubmitRefDocMRRequest{}); !errors.Is(err, ErrRefDocForbidden) {
		t.Fatalf("期望普通用户提交 MR 返回 ErrRefDocForbidden，实际 %v", err)
	}
	// 含明文私钥提交 MR 硬阻断
	leakContent := "# 测试\n-----BEGIN RSA PRIVATE KEY-----\nMIIEowIBAAKCAQEA\n-----END RSA PRIVATE KEY-----\n"
	_, _, err = docRepoSvc.SubmitRefDocMR(ctx, admin, archDocID, SubmitRefDocMRRequest{ContentMD: &leakContent})
	var gateErr *RefDocGateError
	if !errors.As(err, &gateErr) || gateErr.Failure.Code != "SECRET_DETECTED" {
		t.Fatalf("期望明文私钥被 SECRET_DETECTED 阻断，实际 %v", err)
	}
	// 正常提 MR
	refined := "# 产品 A 总架构\n\n经 RefDoc Studio 精修后的内容。\n"
	mrRes, _, err := docRepoSvc.SubmitRefDocMR(ctx, admin, archDocID, SubmitRefDocMRRequest{
		ContentMD: &refined,
	})
	if err != nil {
		t.Fatalf("正常提交 MR 失败: %v", err)
	}
	if !strings.HasPrefix(mrRes.SourceBranch, "archdoc/refdoc/") || mrRes.TargetPath != "docs/arch.md" || mrRes.MRIID != 101 {
		t.Fatalf("MR 返回结果异常: %+v", mrRes)
	}
	if fakeProv.lastCommitReq.Actions[0].Action != "update" || fakeProv.ensuredBranch != mrRes.SourceBranch {
		t.Fatalf("Provider 调用参数异常: branch=%s req=%+v", fakeProv.ensuredBranch, fakeProv.lastCommitReq)
	}
	detail, err := refDocSvc.GetRefDocDetail(ctx, archDocID, 0, admin)
	if err != nil || detail.LastMRIID != 101 || detail.LastMRURL == "" {
		t.Fatalf("文档未记录最近 MR 信息: %+v err=%v", detail, err)
	}

	// Round 4：远端删除 docs/glossary.md -> 自动归档
	fakeSync.commitSHA = "3333333333333333333333333333333333333333"
	fakeSync.files = map[string]string{
		"docs/arch.md": refined,
	}
	res4, _, err := docRepoSvc.SyncScopeDocRepo(ctx, admin, models.RefDocScopeProduct, &prodID)
	if err != nil || res4.ArchivedCount != 1 {
		t.Fatalf("期望远端删除触发归档 1 篇，实际 %+v err=%v", res4, err)
	}
}

func TestDocRepoMaxSyncFilesAndRefDocListAllAndSourcePathSearch(t *testing.T) {
	ctx := context.Background()
	_, docRepoSvc, refDocSvc, _, fakeSync, _, admin, _, ids, _ := setupDocRepoTestEnv(t)
	prodID := ids["prod"]

	if _, _, err := docRepoSvc.UpsertScopeDocRepo(ctx, admin, UpsertScopeDocRepoRequest{
		ScopeLevel:    models.RefDocScopeProduct,
		ArchElementID: &prodID,
		RepoID:        ids["docs_repo"],
		DocRootPath:   "docs",
	}); err != nil {
		t.Fatal(err)
	}

	// 1. 验证 WithMaxSyncFiles 可配置并正确生成 SYNC_LIMIT_REACHED 跳过记录
	docRepoSvc.WithMaxSyncFiles(3)
	fakeSync.commitSHA = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	fakeSync.files = map[string]string{
		"docs/adr/001.md":   "# ADR 001\n\n架构决策一\n",
		"docs/adr/002.md":   "# ADR 002\n\n架构决策二\n",
		"docs/guide/003.md": "# Guide 003\n\n使用指南三\n",
		"docs/extra/004.md": "# Extra 004\n\n超出上限的第四篇\n",
	}
	resLimit, _, err := docRepoSvc.SyncScopeDocRepo(ctx, admin, models.RefDocScopeProduct, &prodID)
	if err != nil {
		t.Fatalf("限流同步失败: %v", err)
	}
	if resLimit.CreatedCount != 3 || len(resLimit.SkippedFiles) != 1 || resLimit.SkippedFiles[0].Code != "SYNC_LIMIT_REACHED" {
		t.Fatalf("期望创建 3 篇且触发 SYNC_LIMIT_REACHED，实际 %+v", resLimit)
	}

	// 2. 放开上限并同步超过 100 篇，验证 ListRefDocs All=true 可完整拉取并携带 summary_md/summary_stale 与按 source_path 检索
	docRepoSvc.WithMaxSyncFiles(150)
	manyFiles := make(map[string]string, 105)
	for i := 1; i <= 105; i++ {
		dir := "arch"
		if i%2 == 0 {
			dir = "adr-special"
		}
		manyFiles[fmt.Sprintf("docs/%s/doc-%03d.md", dir, i)] = fmt.Sprintf("# 参考文档 %03d\n\n第 %d 篇架构说明正文。\n", i, i)
	}
	fakeSync.commitSHA = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	fakeSync.files = manyFiles
	resAllSync, _, err := docRepoSvc.SyncScopeDocRepo(ctx, admin, models.RefDocScopeProduct, &prodID)
	if err != nil {
		t.Fatalf("大批量同步失败: %v", err)
	}
	if resAllSync.CreatedCount != 105 {
		t.Fatalf("期望同步创建 105 篇，实际 %+v", resAllSync)
	}

	// 默认分页仍为 25
	paged, err := refDocSvc.ListRefDocs(ctx, RefDocListQuery{Status: models.RefDocStatusActive}, admin)
	if err != nil {
		t.Fatalf("默认分页查询失败: %v", err)
	}
	if len(paged.Items) != 25 || paged.Total != 105 {
		t.Fatalf("默认分页期望 items=25 total=105，实际 items=%d total=%d", len(paged.Items), paged.Total)
	}

	// All=true 返回全部 105 篇，且包含 SummaryMD
	allResp, err := refDocSvc.ListRefDocs(ctx, RefDocListQuery{Status: models.RefDocStatusActive, All: true}, admin)
	if err != nil {
		t.Fatalf("All=true 查询失败: %v", err)
	}
	if len(allResp.Items) != 105 || allResp.Total != 105 || allResp.Page != 1 || allResp.PageSize != 105 {
		t.Fatalf("All=true 期望返回全部 105 篇，实际 items=%d total=%d page=%d pageSize=%d", len(allResp.Items), allResp.Total, allResp.Page, allResp.PageSize)
	}
	if strings.TrimSpace(allResp.Items[0].SummaryMD) == "" {
		t.Fatalf("期望 ListRefDocs 返回 SummaryMD，实际为空: %+v", allResp.Items[0])
	}

	// 按 source_path 目录名关键词检索
	pathHit, err := refDocSvc.ListRefDocs(ctx, RefDocListQuery{Status: models.RefDocStatusActive, Search: "adr-special", All: true}, admin)
	if err != nil {
		t.Fatalf("按 source_path 检索失败: %v", err)
	}
	if pathHit.Total != 52 || len(pathHit.Items) != 52 {
		t.Fatalf("按 source_path=adr-special 检索期望 52 篇，实际 total=%d items=%d", pathHit.Total, len(pathHit.Items))
	}
}
