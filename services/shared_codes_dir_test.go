package services

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"code-archdoc/models"
	"code-archdoc/pkg/sandbox"
	"code-common/backend/gitsync"
	commonModels "code-common/backend/models"
)

type stubPreviewDocRepo struct {
	DocumentRepo
	doc *models.Document
	rev *models.DocumentRevision
}

func (r stubPreviewDocRepo) GetByID(_ context.Context, _ uint) (*models.Document, error) {
	if r.doc == nil {
		return nil, models.ErrNotFound
	}
	cp := *r.doc
	return &cp, nil
}

func (r stubPreviewDocRepo) GetRevisionByIDWithSections(_ context.Context, _, _ uint) (*models.DocumentRevision, []models.SectionEvidence, error) {
	if r.rev == nil {
		return nil, nil, models.ErrNotFound
	}
	cp := *r.rev
	return &cp, nil, nil
}

func (r stubPreviewDocRepo) GetRevisionWithSections(_ context.Context, _ uint, _ int) (*models.DocumentRevision, []models.SectionEvidence, error) {
	if r.rev == nil {
		return nil, nil, models.ErrNotFound
	}
	cp := *r.rev
	return &cp, nil, nil
}

type stubPreviewMasterRepo struct {
	SharedMasterRepo
	repo *commonModels.Repository
}

func (r stubPreviewMasterRepo) GetRepository(_ context.Context, _ uint) (*commonModels.Repository, error) {
	if r.repo == nil {
		return nil, models.ErrNotFound
	}
	cp := *r.repo
	return &cp, nil
}

func runTestGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmdArgs := args
	if dir != "" {
		cmdArgs = append([]string{"-C", dir}, args...)
	}
	cmd := exec.Command("git", cmdArgs...)
	cmd.Env = append(os.Environ(),
		"GIT_AUTHOR_NAME=Tester",
		"GIT_AUTHOR_EMAIL=test@archdoc.local",
		"GIT_COMMITTER_NAME=Tester",
		"GIT_COMMITTER_EMAIL=test@archdoc.local",
	)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v failed: %v (%s)", cmdArgs, err, string(out))
	}
	return strings.TrimSpace(string(out))
}

func writeTestRepoFile(t *testing.T, root, rel, content string) {
	t.Helper()
	p := filepath.Join(root, rel)
	if err := os.MkdirAll(filepath.Dir(p), 0o750); err != nil {
		t.Fatalf("mkdir %s failed: %v", p, err)
	}
	if err := os.WriteFile(p, []byte(content), 0o640); err != nil {
		t.Fatalf("write %s failed: %v", p, err)
	}
}

// createSharedBareRemote 创建含 master 与 develop 两分支的本地裸远端仓库，返回 file:// URL 与两个分支的 commit SHA。
func createSharedBareRemote(t *testing.T) (bareDir, remoteURL, masterSHA, developSHA string) {
	t.Helper()
	bareDir = filepath.Join(t.TempDir(), "team", "demo-service.git")
	if err := os.MkdirAll(filepath.Dir(bareDir), 0o750); err != nil {
		t.Fatal(err)
	}
	runTestGit(t, "", "init", "--bare", "--initial-branch=master", bareDir)

	workDir := t.TempDir()
	runTestGit(t, workDir, "init", "--initial-branch=master")
	writeTestRepoFile(t, workDir, "main.go", "package main\n\nfunc Version() string { return \"master-v1\" }\n")
	writeTestRepoFile(t, workDir, ".env.prod", "SECRET=must-not-export\n")
	writeTestRepoFile(t, workDir, "modules/order/order.go", "package order\n\nfunc Create() {}\n")
	writeTestRepoFile(t, workDir, "modules/order/.clang-format", "BasedOnStyle: Google\n")
	writeTestRepoFile(t, workDir, "modules/order/.env.local", "TOKEN=secret\n")
	writeTestRepoFile(t, workDir, "modules/billing/bill.go", "package billing\n\nfunc Pay() {}\n")
	runTestGit(t, workDir, "add", ".")
	runTestGit(t, workDir, "commit", "-m", "master init")
	masterSHA = runTestGit(t, workDir, "rev-parse", "HEAD")
	runTestGit(t, workDir, "remote", "add", "origin", "file://"+bareDir)
	runTestGit(t, workDir, "push", "-u", "origin", "master")

	runTestGit(t, workDir, "checkout", "-b", "develop")
	writeTestRepoFile(t, workDir, "main.go", "package main\n\nfunc Version() string { return \"develop-v1\" }\n")
	writeTestRepoFile(t, workDir, "dev_only.go", "package main\n\nfunc DevOnly() {}\n")
	runTestGit(t, workDir, "add", ".")
	runTestGit(t, workDir, "commit", "-m", "develop commit")
	developSHA = runTestGit(t, workDir, "rev-parse", "HEAD")
	runTestGit(t, workDir, "push", "-u", "origin", "develop")

	return bareDir, "file://" + bareDir, masterSHA, developSHA
}

func pushNewMasterCommit(t *testing.T, bareDir, rel, content string) string {
	t.Helper()
	workDir := t.TempDir()
	runTestGit(t, "", "clone", "-b", "master", "file://"+bareDir, workDir)
	writeTestRepoFile(t, workDir, rel, content)
	runTestGit(t, workDir, "add", ".")
	runTestGit(t, workDir, "commit", "-m", "update master")
	sha := runTestGit(t, workDir, "rev-parse", "HEAD")
	runTestGit(t, workDir, "push", "origin", "master")
	return sha
}

func TestSharedCodesDir_ColdCloneWhenRepoMissingAndCodeShieldCompatible(t *testing.T) {
	bareDir, remoteURL, masterSHA, _ := createSharedBareRemote(t)
	codesDir := filepath.Join(t.TempDir(), "codes")
	dataDir := filepath.Join(t.TempDir(), "archdoc-data")
	sandboxDir := filepath.Join(dataDir, "sandbox_dir")

	snapSvc := NewSnapshotService(nil, DefaultGitSyncer{}, sandboxDir, 1024*1024).
		WithSharedCodesDir(codesDir, true)

	repo := &commonModels.Repository{ID: 701, Name: "demo-service", URL: remoteURL, Branch: "master"}

	// 1. 共享 codes_dir 尚未缓存该仓：允许自动执行完整 clone --no-checkout 并导出只读视图
	snapReady, err := snapSvc.EnsureSnapshot(context.Background(), repo, "", "master")
	if err != nil {
		t.Fatalf("冷启动共享同步失败: %v", err)
	}
	if snapReady.Snapshot.CommitSHA != masterSHA {
		t.Fatalf("期望 commit=%s，实际 %s", masterSHA, snapReady.Snapshot.CommitSHA)
	}
	if !strings.HasPrefix(filepath.Base(snapReady.RepoRoot), "v2_repo_701_") || !strings.HasSuffix(filepath.Base(snapReady.RepoRoot), "_root") {
		t.Fatalf("整仓视图目录命名异常: %q", filepath.Base(snapReady.RepoRoot))
	}
	if snapReady.GitRepoDir == snapReady.RepoRoot {
		t.Fatalf("共享模式 RepoRoot 应指向只读视图而非共享 Git 目录: %q", snapReady.RepoRoot)
	}

	// 2. 模拟 code-shield 后续在同一共享目录执行 gitsync.Sync 检出工作树
	shieldRes, err := gitsync.Sync(context.Background(), gitsync.SyncOptions{
		RepoURL:        remoteURL,
		LocalPath:      snapReady.GitRepoDir,
		CodesRoot:      codesDir,
		Branch:         "develop",
		Depth:          0,
		AutoHealCache:  true,
		CleanUntracked: true,
	})
	if err != nil {
		t.Fatalf("code-shield 复用冷启动目录执行 Sync 失败: %v", err)
	}
	if shieldRes.ResolvedBranch != "develop" {
		t.Fatalf("期望 code-shield 检出 develop，实际 %q", shieldRes.ResolvedBranch)
	}

	// 3. 远端 master 新增提交，code-archdoc 再次同步应拉取到最新提交且不破坏 code-shield 工作树
	newMasterSHA := pushNewMasterCommit(t, bareDir, "main.go", "package main\n\nfunc Version() string { return \"master-v2\" }\n")
	snapReady2, err := snapSvc.EnsureSnapshot(context.Background(), repo, "", "master")
	if err != nil {
		t.Fatalf("增量拉新共享同步失败: %v", err)
	}
	if snapReady2.Snapshot.CommitSHA != newMasterSHA {
		t.Fatalf("期望拉取到新 commit=%s，实际 %s", newMasterSHA, snapReady2.Snapshot.CommitSHA)
	}
	data, err := os.ReadFile(filepath.Join(snapReady2.RepoRoot, "main.go"))
	if err != nil || !strings.Contains(string(data), "master-v2") {
		t.Fatalf("最新整仓视图内容不符合预期: data=%q err=%v", string(data), err)
	}
	// code-shield 仍停留在 develop 分支
	if curBr := runTestGit(t, snapReady.GitRepoDir, "rev-parse", "--abbrev-ref", "HEAD"); curBr != "develop" {
		t.Fatalf("共享拉新不应切换 code-shield 分支，实际 HEAD=%q", curBr)
	}
}

func TestSharedCodesDir_FetchBranchToRefDoesNotTouchCodeShieldWorktree(t *testing.T) {
	_, remoteURL, masterSHA, _ := createSharedBareRemote(t)
	codesDir := filepath.Join(t.TempDir(), "codes")
	dataDir := filepath.Join(t.TempDir(), "archdoc-data")
	sandboxDir := filepath.Join(dataDir, "sandbox_dir")

	localPath, err := gitsync.ResolveRepoLocalPath(codesDir, remoteURL)
	if err != nil {
		t.Fatal(err)
	}
	// 预先模拟 code-shield 检出 develop 分支并留下未跟踪临时文件
	if _, err := gitsync.Sync(context.Background(), gitsync.SyncOptions{
		RepoURL:        remoteURL,
		LocalPath:      localPath,
		CodesRoot:      codesDir,
		Branch:         "develop",
		Depth:          0,
		AutoHealCache:  true,
		CleanUntracked: true,
	}); err != nil {
		t.Fatalf("模拟 code-shield Sync 失败: %v", err)
	}
	untrackedPath := filepath.Join(localPath, "shield_temp.txt")
	if err := os.WriteFile(untrackedPath, []byte("keep-me"), 0o644); err != nil {
		t.Fatal(err)
	}
	origOriginMaster := ""
	if out, err := exec.Command("git", "-C", localPath, "rev-parse", "--verify", "--quiet", "refs/remotes/origin/master").Output(); err == nil {
		origOriginMaster = strings.TrimSpace(string(out))
	}

	snapSvc := NewSnapshotService(nil, DefaultGitSyncer{}, sandboxDir, 1024*1024).
		WithSharedCodesDir(codesDir, true)
	repo := &commonModels.Repository{ID: 702, Name: "demo-service", URL: remoteURL, Branch: "master"}

	// 12 并发导出整仓视图，断言零竞态、内容来自 master、无 .git/.env*/.tmp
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
			v, cleanup, vErr := snapSvc.ExportReadOnlySubmoduleView(context.Background(), repo.ID, localPath, masterSHA, "")
			if cleanup != nil {
				defer cleanup()
			}
			results[idx] = v
			errs[idx] = vErr
		}()
	}
	close(start)
	wg.Wait()

	var wholeView string
	for i := 0; i < workers; i++ {
		if errs[i] != nil {
			t.Fatalf("并发整仓导出 worker %d 失败: %v", i, errs[i])
		}
		if i == 0 {
			wholeView = results[i]
		} else if results[i] != wholeView {
			t.Fatalf("并发整仓导出路径不一致: %q vs %q", results[i], wholeView)
		}
	}
	if !strings.HasSuffix(filepath.Base(wholeView), "_root") {
		t.Fatalf("整仓视图名应以 _root 结尾，got %q", filepath.Base(wholeView))
	}
	mainData, err := os.ReadFile(filepath.Join(wholeView, "main.go"))
	if err != nil || !strings.Contains(string(mainData), "master-v1") {
		t.Fatalf("整仓视图应导出 master 内容，got=%q err=%v", string(mainData), err)
	}
	if _, err := os.Stat(filepath.Join(wholeView, "dev_only.go")); !os.IsNotExist(err) {
		t.Fatalf("整仓视图不应包含 develop 分支独有文件")
	}
	for _, forbidden := range []string{".git", ".env.prod", "modules/order/.env.local"} {
		if _, err := os.Stat(filepath.Join(wholeView, forbidden)); !os.IsNotExist(err) {
			t.Fatalf("整仓视图严禁包含敏感/元数据路径 %s", forbidden)
		}
	}

	// 同时执行 EnsureSnapshot（含私有 ref 拉取与子模块 RepoMap 构图）
	subSnap, err := snapSvc.EnsureSnapshot(context.Background(), repo, "modules/order", "master")
	if err != nil {
		t.Fatalf("子模块共享快照构建失败: %v", err)
	}
	if subSnap.RepoMap == nil || subSnap.RepoMap.TotalFiles == 0 {
		t.Fatalf("期望子模块 RepoMap 非空，got=%+v", subSnap.RepoMap)
	}
	if subSnap.RepoRoot != "" {
		t.Fatalf("无 activeModules 的子模块共享快照不应导出整仓根: %q", subSnap.RepoRoot)
	}

	// 断言 code-shield 工作树与 refs/remotes/origin/master 均未受影响
	if curBr := runTestGit(t, localPath, "rev-parse", "--abbrev-ref", "HEAD"); curBr != "develop" {
		t.Fatalf("code-shield 当前分支被意外修改: %q", curBr)
	}
	if raw, err := os.ReadFile(untrackedPath); err != nil || string(raw) != "keep-me" {
		t.Fatalf("code-shield 未跟踪文件被意外破坏: raw=%q err=%v", string(raw), err)
	}
	if gotRef := runTestGit(t, localPath, "rev-parse", "--verify", "refs/archdoc/heads/master"); gotRef != masterSHA {
		t.Fatalf("私有 ref 未指向期望提交: got=%s want=%s", gotRef, masterSHA)
	}
	if origOriginMaster != "" {
		if after := runTestGit(t, localPath, "rev-parse", "--verify", "refs/remotes/origin/master"); after != origOriginMaster {
			t.Fatalf("refs/remotes/origin/master 不应被改写: before=%s after=%s", origOriginMaster, after)
		}
	}
	if entries, err := os.ReadDir(filepath.Join(dataDir, "sandbox_views")); err == nil {
		for _, ent := range entries {
			if strings.Contains(ent.Name(), ".tmp") {
				t.Fatalf("sandbox_views 不应残留临时目录: %s", ent.Name())
			}
		}
	}
}

func TestSharedCodesDir_ReadOnlyModeReusesOriginRefWithoutNetwork(t *testing.T) {
	_, remoteURL, masterSHA, _ := createSharedBareRemote(t)
	codesDir := filepath.Join(t.TempDir(), "codes")
	sandboxDir := filepath.Join(t.TempDir(), "archdoc-data", "sandbox_dir")

	localPath, err := gitsync.ResolveRepoLocalPath(codesDir, remoteURL)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := gitsync.Sync(context.Background(), gitsync.SyncOptions{
		RepoURL:   remoteURL,
		LocalPath: localPath,
		CodesRoot: codesDir,
		Branch:    "master",
	}); err != nil {
		t.Fatal(err)
	}
	// 删除远端仓，模拟断网场景；origin URL 保持不变以通过一致性校验
	badBare := strings.TrimPrefix(remoteURL, "file://")
	if err := os.RemoveAll(badBare); err != nil {
		t.Fatal(err)
	}

	snapSvc := NewSnapshotService(nil, DefaultGitSyncer{}, sandboxDir, 1024*1024).
		WithSharedCodesDir(codesDir, false)

	repo := &commonModels.Repository{ID: 703, Name: "demo-service", URL: remoteURL, Branch: "master"}
	gotPath, gotSHA, err := snapSvc.EnsureSandboxSynced(context.Background(), repo, "master")
	if err != nil {
		t.Fatalf("纯只读复用本地缓存失败: %v", err)
	}
	if gotPath != localPath || gotSHA != masterSHA {
		t.Fatalf("纯只读结果异常: path=%q sha=%q", gotPath, gotSHA)
	}

	// 未缓存的仓库应直接返回清晰错误
	missingRepo := &commonModels.Repository{ID: 704, Name: "missing", URL: "file:///nonexistent/team/missing.git", Branch: "master"}
	if _, _, err := snapSvc.EnsureSandboxSynced(context.Background(), missingRepo, "master"); err == nil {
		t.Fatalf("纯只读模式下缓存缺失应报错")
	}
}

func TestSharedCodesDir_GitArchiveFailureDoesNotFallbackToWorktree(t *testing.T) {
	_, remoteURL, _, _ := createSharedBareRemote(t)
	codesDir := filepath.Join(t.TempDir(), "codes")
	sandboxDir := filepath.Join(t.TempDir(), "archdoc-data", "sandbox_dir")

	localPath, err := gitsync.ResolveRepoLocalPath(codesDir, remoteURL)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := gitsync.Sync(context.Background(), gitsync.SyncOptions{
		RepoURL:   remoteURL,
		LocalPath: localPath,
		CodesRoot: codesDir,
		Branch:    "master",
	}); err != nil {
		t.Fatal(err)
	}

	snapSvc := NewSnapshotService(nil, DefaultGitSyncer{}, sandboxDir, 1024*1024).
		WithSharedCodesDir(codesDir, true)

	_, _, err = snapSvc.ExportReadOnlySubmoduleView(
		context.Background(),
		705,
		localPath,
		"deadbeefdeadbeefdeadbeefdeadbeefdeadbeef",
		"modules/order",
	)
	if err == nil {
		t.Fatalf("共享模式下 git archive 失败必须直接报错，严禁降级拷贝工作树")
	}
}

func TestSharedCodesDir_SourcePreviewReadsCommitObjectWithoutWorktree(t *testing.T) {
	_, remoteURL, masterSHA, _ := createSharedBareRemote(t)
	codesDir := filepath.Join(t.TempDir(), "codes")
	sandboxDir := filepath.Join(t.TempDir(), "archdoc-data", "sandbox_dir")

	localPath, err := gitsync.ResolveRepoLocalPath(codesDir, remoteURL)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := gitsync.Sync(context.Background(), gitsync.SyncOptions{
		RepoURL:   remoteURL,
		LocalPath: localPath,
		CodesRoot: codesDir,
		Branch:    "develop",
	}); err != nil {
		t.Fatal(err)
	}
	// 删除工作树中的 main.go，证明 SourcePreview 走 Git 对象而非物理工作树
	if err := os.Remove(filepath.Join(localPath, "main.go")); err != nil {
		t.Fatal(err)
	}

	repo := &commonModels.Repository{ID: 706, Name: "demo-service", URL: remoteURL, Branch: "master"}
	doc := &models.Document{
		ID:                1,
		RepoID:            repo.ID,
		Subdirectory:      "",
		RefName:           "master",
		Status:            models.DocStatusApproved,
		CurrentRevisionNo: 1,
	}
	revID := uint(11)
	doc.PublishedRevisionID = &revID
	rev := &models.DocumentRevision{
		ID:         revID,
		DocumentID: doc.ID,
		RevisionNo: 1,
		CommitSHA:  masterSHA,
	}

	snapSvc := NewSnapshotService(nil, DefaultGitSyncer{}, sandboxDir, 1024*1024).
		WithSharedCodesDir(codesDir, true)
	previewSvc := NewSourcePreviewService(
		stubPreviewDocRepo{doc: doc, rev: rev},
		stubPreviewMasterRepo{repo: repo},
		DefaultGitSyncer{},
		sandboxDir,
	).WithSnapshotService(snapSvc)

	vo, err := previewSvc.GetSourcePreview(context.Background(), SourcePreviewRequest{
		DocID:    doc.ID,
		Commit:   masterSHA,
		File:     "main.go",
		CanWrite: true,
	})
	if err != nil {
		t.Fatalf("共享模式源码预览失败: %v", err)
	}
	if !strings.Contains(vo.Content, "master-v1") {
		t.Fatalf("期望读取 master 提交内容，实际: %q", vo.Content)
	}

	if _, err := previewSvc.GetSourcePreview(context.Background(), SourcePreviewRequest{
		DocID:    doc.ID,
		Commit:   masterSHA,
		File:     "../etc/passwd",
		CanWrite: true,
	}); !errors.Is(err, sandbox.ErrPathEscape) {
		t.Fatalf("期望拦截路径穿越返 ErrPathEscape，实际: %v", err)
	}
}

func TestSharedCodesDir_ResourceReaperNeverDeletesSharedRepoButReapsViews(t *testing.T) {
	baseDir := t.TempDir()
	sandboxDir := filepath.Join(baseDir, "sandbox_dir")
	viewsDir := filepath.Join(baseDir, "sandbox_views")
	for _, d := range []string{sandboxDir, viewsDir} {
		if err := os.MkdirAll(d, 0o750); err != nil {
			t.Fatal(err)
		}
	}

	oldTime := time.Now().Add(-48 * time.Hour)
	mkOld := func(dir, name, content string) string {
		full := filepath.Join(dir, name)
		file := filepath.Join(full, "data.txt")
		if err := os.MkdirAll(full, 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, []byte(content), 0o440); err != nil {
			t.Fatal(err)
		}
		_ = os.Chtimes(file, oldTime, oldTime)
		_ = os.Chtimes(full, oldTime, oldTime)
		return full
	}

	// 即使沙箱目录体积超配额且超 24h，SharedCodesMode=true 也必须硬熔断跳过删除
	preservedRepo := mkOld(sandboxDir, "repo_520", strings.Repeat("A", 8*1024))
	// sandbox_views 下活跃的整仓视图保留，过期的整仓视图回收
	activeWholeView := mkOld(viewsDir, "v2_repo_520_9cb5d5fa76c3_root", "ok")
	expiredWholeView := mkOld(viewsDir, "v2_repo_521_111111111111_root", "old")

	leaseMgr := NewActiveLeaseManager()
	rel520 := leaseMgr.AcquireRepo(520)
	defer rel520()

	reaper := NewResourceReaper(ReaperConfig{
		SandboxDir:      sandboxDir,
		SandboxMaxBytes: 1024,
		SharedCodesMode: true,
	}, nil, nil, leaseMgr, nil)

	res, err := reaper.Reap(context.Background())
	if err != nil {
		t.Fatalf("Reap 失败: %v", err)
	}
	if _, err := os.Stat(preservedRepo); err != nil {
		t.Fatalf("SharedCodesMode 硬熔断失效，仓库目录被误删: %v", err)
	}
	if _, err := os.Stat(activeWholeView); err != nil {
		t.Fatalf("活跃整仓视图被误删: %v", err)
	}
	if _, err := os.Stat(expiredWholeView); !os.IsNotExist(err) {
		t.Fatalf("过期整仓视图未被回收: err=%v", err)
	}
	if res.SkippedActiveLeases < 1 {
		t.Fatalf("期望至少跳过 1 个活跃整仓视图，got %+v", res)
	}
}
