package services

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"code-archdoc/models"
	"code-archdoc/pkg/repomap"
	"code-archdoc/pkg/sandbox"
	"code-common/backend/gitsync"
	commonModels "code-common/backend/models"

	"golang.org/x/sync/singleflight"
	"gorm.io/datatypes"
)

// GitSyncer 抽象代码仓同步行为（默认复用 code-common/backend/gitsync，测试可注入计数桩）。
type GitSyncer interface {
	Sync(ctx context.Context, opts gitsync.SyncOptions) (*gitsync.SyncResult, error)
}

// DefaultGitSyncer 直接复用 code-common/backend/gitsync 公共包，严禁在模块内复制 Git 同步代码。
type DefaultGitSyncer struct{}

func (DefaultGitSyncer) Sync(ctx context.Context, opts gitsync.SyncOptions) (*gitsync.SyncResult, error) {
	return gitsync.Sync(ctx, opts)
}

// SnapshotReady 表示已就绪的轻量元数据快照与纯 Go RepoMap（ADR-15：零 CGO、零 CodeIRFacet）。
type SnapshotReady struct {
	Snapshot   *models.RepoSnapshot
	RepoMap    *repomap.RepoMap
	GitRepoDir string // 底层 Git 仓库目录（独立模式同 RepoRoot；共享模式指向 code-shield 共享 .git 目录）
	RepoRoot   string // 只读代码视图整仓根（独立模式为沙箱根；共享模式仅在导出整仓视图时非空）
	ScopeRoot  string // 当前分析范围只读根目录
	Reused     bool
}

// SnapshotService 编排受控 Git 沙箱同步（或共享 code-shield codes_dir 无工作树私有 ref 同步）、
// 工作树读写互斥、无 .git 只读视图导出与轻量 RepoMap 构建（ADR-15）。
type SnapshotService struct {
	snapRepo           SnapshotRepo
	gitSyncer          GitSyncer
	sandboxDir         string
	sharedCodesDir     string
	sharedWriteEnabled bool
	maxFileBytes       int64
	maxRepoFiles       int
	maxRepoDuration    time.Duration
	leaseMgr           *ActiveLeaseManager
	worktreeLocker     *RepoWorktreeLocker
	onBaseExtracted    func(ctx context.Context, repoID uint, commitSHA string, rm *repomap.RepoMap)

	syncSF        singleflight.Group
	syncExtractSF singleflight.Group
	viewExportSF  singleflight.Group
}

// WithSharedCodesDir 启用共享 code-shield codes_dir 缓存复用模式。
// writeEnabled=true 时通过 gitsync.FetchBranchToRef 更新私有 refs/archdoc/heads/*（缓存缺失时自动完整 clone --no-checkout）；
// writeEnabled=false 时纯只读复用本地已有缓存引用。
func (s *SnapshotService) WithSharedCodesDir(codesDir string, writeEnabled bool) *SnapshotService {
	s.sharedCodesDir = strings.TrimSpace(codesDir)
	s.sharedWriteEnabled = writeEnabled
	return s
}

// IsSharedCodesMode 判断当前是否启用了共享 code-shield codes_dir 模式。
func (s *SnapshotService) IsSharedCodesMode() bool {
	return s != nil && strings.TrimSpace(s.sharedCodesDir) != ""
}

// IsSharedWriteEnabled 返回共享模式下是否允许拉取最新代码与冷启动克隆。
func (s *SnapshotService) IsSharedWriteEnabled() bool {
	return s != nil && s.sharedWriteEnabled
}

// SharedCodesDir 返回共享 codes_dir 根目录。
func (s *SnapshotService) SharedCodesDir() string {
	if s == nil {
		return ""
	}
	return strings.TrimSpace(s.sharedCodesDir)
}

// ResolveRepoLocalPath 解析指定仓库的本地 Git 仓库物理路径：
// 共享模式走 gitsync.ResolveRepoLocalPath，独立模式走 <sandboxDir>/repo_<repoID>。
func (s *SnapshotService) ResolveRepoLocalPath(repoID uint, repoURL string) (string, error) {
	if s.IsSharedCodesMode() {
		return gitsync.ResolveRepoLocalPath(s.sharedCodesDir, repoURL)
	}
	if s == nil || s.sandboxDir == "" || repoID == 0 {
		return "", fmt.Errorf("仓库沙箱路径不可用 (repo_id=%d)", repoID)
	}
	return filepath.Join(s.sandboxDir, fmt.Sprintf("repo_%d", repoID)), nil
}

// WithRepoSharedReadLock 持共享读锁执行秒级只读 Git 对象操作：
// 共享模式下获取「进程内 RWMutex + 跨进程 flock」两层共享读锁；独立模式委托 WithRepoReadLock。
func (s *SnapshotService) WithRepoSharedReadLock(ctx context.Context, repoID uint, repoPath string, fn func() error) error {
	if s.IsSharedCodesMode() && strings.TrimSpace(repoPath) != "" {
		if ctx == nil {
			ctx = context.Background()
		}
		lock, err := gitsync.AcquireRepoLock(ctx, s.sharedCodesDir, repoPath, gitsync.LockShared)
		if err != nil {
			return err
		}
		defer func() {
			_ = lock.Release()
		}()
		return fn()
	}
	return s.WithRepoReadLock(repoID, fn)
}

// WithLeaseManager 注入活跃租约管理器，在 Git 同步与快照读取期间保护目录不被 LRU 回收（F-27）。
func (s *SnapshotService) WithLeaseManager(leaseMgr *ActiveLeaseManager) *SnapshotService {
	s.leaseMgr = leaseMgr
	return s
}

// WithExtractLimits 配置全仓文件扫描软阈值。
func (s *SnapshotService) WithExtractLimits(maxRepoFiles int, maxRepoDuration time.Duration) *SnapshotService {
	if maxRepoFiles > 0 {
		s.maxRepoFiles = maxRepoFiles
	}
	if maxRepoDuration > 0 {
		s.maxRepoDuration = maxRepoDuration
	}
	return s
}

// WithOnBaseExtracted 注入全仓 RepoMap 构建完成后的回调（供 ModuleService 自动刷新模块索引）。
func (s *SnapshotService) WithOnBaseExtracted(fn func(ctx context.Context, repoID uint, commitSHA string, rm *repomap.RepoMap)) *SnapshotService {
	s.onBaseExtracted = fn
	return s
}

func NewSnapshotService(
	snapRepo SnapshotRepo,
	gitSyncer GitSyncer,
	sandboxDir string,
	maxFileBytes int64,
) *SnapshotService {
	if gitSyncer == nil {
		gitSyncer = DefaultGitSyncer{}
	}
	if maxFileBytes <= 0 {
		maxFileBytes = 1048576
	}
	return &SnapshotService{
		snapRepo:        snapRepo,
		gitSyncer:       gitSyncer,
		sandboxDir:      sandboxDir,
		maxFileBytes:    maxFileBytes,
		maxRepoFiles:    50000,
		maxRepoDuration: 600 * time.Second,
		worktreeLocker:  NewRepoWorktreeLocker(),
	}
}

// WithRepoReadLock 持指定仓库的共享读锁执行工作树只读操作（供 SourcePreviewService / DriftOrchestrator 复用）。
func (s *SnapshotService) WithRepoReadLock(repoID uint, fn func() error) error {
	if s == nil || s.worktreeLocker == nil || repoID == 0 {
		return fn()
	}
	rw := s.worktreeLocker.Get(repoID)
	rw.RLock()
	defer rw.RUnlock()
	return fn()
}

// WithRepoWriteLock 持指定仓库的独占写锁执行工作树修改操作。
func (s *SnapshotService) WithRepoWriteLock(repoID uint, fn func() error) error {
	if s == nil || s.worktreeLocker == nil || repoID == 0 {
		return fn()
	}
	rw := s.worktreeLocker.Get(repoID)
	rw.Lock()
	defer rw.Unlock()
	return fn()
}

// EnsureSandboxSynced 同步指定仓库并返回底层 Git 仓库目录与 HEAD 提交 SHA：
//   - 独立模式：在独占写锁下同步独立工作树（严禁外部绕过锁直接调用 gitsync.Sync）；
//   - 共享模式：绝不触碰 code-shield 工作树，通过 FetchBranchToRef 拉取至私有 refs/archdoc/heads/*
//     （缺失缓存时自动执行完整 git clone --no-checkout），或在纯只读模式下复用本地已有缓存引用。
func (s *SnapshotService) EnsureSandboxSynced(ctx context.Context, repo *commonModels.Repository, branch string) (string, string, error) {
	if repo == nil || strings.TrimSpace(repo.URL) == "" {
		return "", "", fmt.Errorf("仓库信息或地址为空")
	}
	targetBranch := strings.TrimSpace(branch)
	if targetBranch == "" {
		targetBranch = strings.TrimSpace(repo.Branch)
	}
	if targetBranch == "" {
		targetBranch = "master"
	}

	releaseRepoLease := s.leaseMgr.AcquireRepo(repo.ID)
	defer releaseRepoLease()

	if s.IsSharedCodesMode() {
		return s.ensureSharedRepoSynced(ctx, repo, targetBranch)
	}

	localPath := filepath.Join(s.sandboxDir, fmt.Sprintf("repo_%d", repo.ID))
	type syncOutcome struct {
		resolvedPath string
		commitSHA    string
	}
	syncKey := fmt.Sprintf("sync|%d|%s", repo.ID, targetBranch)
	val, err, _ := s.syncSF.Do(syncKey, func() (any, error) {
		var (
			resolvedPath string
			commitSHA    string
		)
		lockErr := s.WithRepoWriteLock(repo.ID, func() error {
			if err := os.MkdirAll(s.sandboxDir, 0750); err != nil {
				return fmt.Errorf("创建沙箱目录失败: %w", err)
			}
			syncRes, syncErr := s.gitSyncer.Sync(ctx, gitsync.SyncOptions{
				RepoURL:        repo.URL,
				LocalPath:      localPath,
				Branch:         targetBranch,
				Depth:          1,
				AutoHealCache:  true,
				CleanUntracked: true,
			})
			if syncErr != nil {
				return syncErr
			}
			if syncRes != nil {
				resolvedPath = syncRes.LocalPath
				commitSHA = strings.TrimSpace(syncRes.CommitSHA)
			}
			if resolvedPath == "" {
				resolvedPath = localPath
			}
			return nil
		})
		if lockErr != nil {
			return nil, lockErr
		}
		return syncOutcome{resolvedPath: resolvedPath, commitSHA: commitSHA}, nil
	})
	if err != nil {
		return "", "", err
	}
	out := val.(syncOutcome)
	return out.resolvedPath, out.commitSHA, nil
}

func (s *SnapshotService) ensureSharedRepoSynced(ctx context.Context, repo *commonModels.Repository, targetBranch string) (string, string, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	localPath, err := gitsync.ResolveRepoLocalPath(s.sharedCodesDir, repo.URL)
	if err != nil {
		return "", "", fmt.Errorf("解析共享代码仓路径失败: %w", err)
	}

	type syncOutcome struct {
		resolvedPath string
		commitSHA    string
	}
	syncKey := fmt.Sprintf("shared-sync|%d|%s|%t", repo.ID, targetBranch, s.sharedWriteEnabled)
	val, sfErr, _ := s.syncSF.Do(syncKey, func() (any, error) {
		syncCtx := context.WithoutCancel(ctx)
		var commitSHA string
		if s.sharedWriteEnabled {
			// 允许拉新及冷启动完整 clone --no-checkout，写入私有 refs/archdoc/heads/*，绝不修改工作树或 refs/remotes/origin/*
			_, fullRef, fetchErr := gitsync.FetchBranchToRef(
				syncCtx,
				s.sharedCodesDir,
				localPath,
				repo.URL,
				targetBranch,
				"refs/archdoc/heads",
			)
			if fetchErr != nil {
				return nil, fmt.Errorf("共享代码仓无工作树同步失败: %w", fetchErr)
			}
			if readErr := s.WithRepoSharedReadLock(syncCtx, repo.ID, localPath, func() error {
				meta, mErr := gitsync.ReadCommitMeta(syncCtx, localPath, fullRef)
				if mErr != nil {
					return mErr
				}
				commitSHA = strings.TrimSpace(meta.CommitSHA)
				return nil
			}); readErr != nil {
				return nil, fmt.Errorf("读取共享代码仓提交元数据失败: %w", readErr)
			}
		} else {
			if st, statErr := os.Stat(filepath.Join(localPath, ".git")); statErr != nil || !st.IsDir() {
				return nil, fmt.Errorf("共享代码仓缓存尚未就绪 (%s)", localPath)
			}
			if readErr := s.WithRepoSharedReadLock(syncCtx, repo.ID, localPath, func() error {
				if vErr := gitsync.VerifyOriginURLConsistency(syncCtx, localPath, repo.URL); vErr != nil {
					return vErr
				}
				_, fullRef, rErr := gitsync.ResolveLocalRef(syncCtx, localPath, "refs/remotes/origin", targetBranch)
				if rErr != nil {
					_, fullRef, rErr = gitsync.ResolveLocalRef(syncCtx, localPath, "refs/archdoc/heads", targetBranch)
					if rErr != nil {
						return rErr
					}
				}
				meta, mErr := gitsync.ReadCommitMeta(syncCtx, localPath, fullRef)
				if mErr != nil {
					return mErr
				}
				commitSHA = strings.TrimSpace(meta.CommitSHA)
				return nil
			}); readErr != nil {
				return nil, fmt.Errorf("只读复用共享代码仓缓存失败: %w", readErr)
			}
		}
		if commitSHA == "" {
			return nil, fmt.Errorf("无法解析共享代码仓分支 %q 的提交哈希", targetBranch)
		}
		return syncOutcome{resolvedPath: localPath, commitSHA: commitSHA}, nil
	})
	if sfErr != nil {
		return "", "", sfErr
	}
	if err := ctx.Err(); err != nil {
		return "", "", err
	}
	out := val.(syncOutcome)
	return out.resolvedPath, out.commitSHA, nil
}

// AcquireRepoLease 暴露仓库活跃租约获取接口，供外部长操作保护沙箱不被并发回收。
func (s *SnapshotService) AcquireRepoLease(repoID uint) func() {
	return s.leaseMgr.AcquireRepo(repoID)
}

// ResolveSandboxScope 解析指定仓库与规范化子目录对应的沙箱根目录及分析根目录（含越界校验）。
// 共享 codes_dir 模式下直接返回 false，防止上层误将 code-shield 工作树暴露给 OpenCode / Verifier。
func (s *SnapshotService) ResolveSandboxScope(repoID uint, normSubdir string) (repoRoot string, scopeRoot string, ok bool) {
	if s == nil || s.sandboxDir == "" || repoID == 0 || s.IsSharedCodesMode() {
		return "", "", false
	}
	repoRoot = filepath.Join(s.sandboxDir, fmt.Sprintf("repo_%d", repoID))
	if st, err := os.Stat(repoRoot); err != nil || !st.IsDir() {
		return "", "", false
	}
	if normSubdir == "" {
		return repoRoot, repoRoot, true
	}
	joined, err := sandbox.SafeJoin(repoRoot, normSubdir)
	if err != nil {
		return "", "", false
	}
	if st, err := os.Stat(joined); err != nil || !st.IsDir() {
		return "", "", false
	}
	return repoRoot, joined, true
}

// ResolveExportedViewScope 基于已导出的 sandbox_views 静态只读视图解析指定提交对应的整仓/子模块根路径。
func (s *SnapshotService) ResolveExportedViewScope(repoID uint, commitSHA, normSubdir string) (repoRoot string, scopeRoot string, ok bool) {
	if s == nil || s.sandboxDir == "" || repoID == 0 || strings.TrimSpace(commitSHA) == "" {
		return "", "", false
	}
	cleanSub, err := sandbox.NormalizeSubdir(normSubdir)
	if err != nil {
		return "", "", false
	}
	viewsBase := filepath.Join(filepath.Dir(s.sandboxDir), "sandbox_views")
	wholeName := viewDirName(repoID, commitSHA, "")
	if wholeDir, jErr := sandbox.SafeJoin(viewsBase, wholeName); jErr == nil && isReadyViewDir(wholeDir) {
		repoRoot = wholeDir
	}
	if cleanSub == "" {
		if repoRoot != "" {
			return repoRoot, repoRoot, true
		}
		return "", "", false
	}
	subName := viewDirName(repoID, commitSHA, cleanSub)
	if subDir, jErr := sandbox.SafeJoin(viewsBase, subName); jErr == nil && isReadyViewDir(subDir) {
		scopeRoot = subDir
		return repoRoot, scopeRoot, true
	}
	if repoRoot != "" {
		if joined, jErr := sandbox.SafeJoin(repoRoot, cleanSub); jErr == nil {
			if st, sErr := os.Stat(joined); sErr == nil && st.IsDir() {
				return repoRoot, joined, true
			}
		}
	}
	return "", "", false
}

// SnapshotKey 返回用于 singleflight 去重的唯一快照键。
func SnapshotKey(repoID uint, normSubdir, refName, commitSHA string) string {
	return fmt.Sprintf("%d|%s|%s|%s|2.0", repoID, normSubdir, refName, commitSHA)
}

// EnsureSnapshot 同步代码仓并构建纯 Go RepoMap 轻量快照（singleflight 去重，零 CGO、零 CodeIRFacet）。
func (s *SnapshotService) EnsureSnapshot(
	ctx context.Context,
	repo *commonModels.Repository,
	rawSubdir string,
	refName string,
) (*SnapshotReady, error) {
	return s.EnsureSnapshotWithModules(ctx, repo, rawSubdir, refName, nil)
}

// EnsureSnapshotWithModules 同步代码仓并构建含活跃模块边界的纯 Go RepoMap 轻量快照（singleflight 去重）。
func (s *SnapshotService) EnsureSnapshotWithModules(
	ctx context.Context,
	repo *commonModels.Repository,
	rawSubdir string,
	refName string,
	activeModules []string,
) (*SnapshotReady, error) {
	normSub, err := sandbox.NormalizeSubdir(rawSubdir)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(refName) == "" {
		refName = models.NormalizeRepoDefaultBranch(repo.Branch)
	}

	sfKey := fmt.Sprintf("ensure|%d|%s|%s", repo.ID, normSub, refName)
	v, err, _ := s.syncExtractSF.Do(sfKey, func() (any, error) {
		gitRepoDir, commitSHA, syncErr := s.EnsureSandboxSynced(ctx, repo, refName)
		if syncErr != nil {
			return nil, syncErr
		}

		var (
			repoRoot  string
			scopeRoot string
			rm        *repomap.RepoMap
		)
		if s.IsSharedCodesMode() {
			if normSub == "" || len(activeModules) > 0 {
				wholeViewDir, _, vErr := s.ExportReadOnlySubmoduleView(ctx, repo.ID, gitRepoDir, commitSHA, "")
				if vErr != nil {
					return nil, vErr
				}
				repoRoot = wholeViewDir
				scopeRoot = wholeViewDir
				if normSub != "" {
					var jErr error
					scopeRoot, jErr = sandbox.SafeJoin(wholeViewDir, normSub)
					if jErr != nil {
						return nil, jErr
					}
				}
				var bErr error
				rm, bErr = s.BuildRepoMapForScope(ctx, wholeViewDir, normSub, activeModules)
				if bErr != nil {
					return nil, bErr
				}
			} else {
				subViewDir, _, vErr := s.ExportReadOnlySubmoduleView(ctx, repo.ID, gitRepoDir, commitSHA, normSub)
				if vErr != nil {
					return nil, vErr
				}
				scopeRoot = subViewDir
				var bErr error
				rm, bErr = s.buildRepoMapFromExportedSubdir(ctx, subViewDir, normSub)
				if bErr != nil {
					return nil, bErr
				}
			}
		} else {
			repoRoot = gitRepoDir
			scopeRoot = gitRepoDir
			if normSub != "" {
				var jErr error
				scopeRoot, jErr = sandbox.SafeJoin(gitRepoDir, normSub)
				if jErr != nil {
					return nil, jErr
				}
			}
			if rErr := s.WithRepoReadLock(repo.ID, func() error {
				var bErr error
				rm, bErr = s.BuildRepoMapForScope(ctx, gitRepoDir, normSub, activeModules)
				return bErr
			}); rErr != nil {
				return nil, rErr
			}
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
			RepoID:          repo.ID,
			Subdirectory:    normSub,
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
		if s.snapRepo != nil {
			if existing, fErr := s.snapRepo.FindByKey(ctx, repo.ID, normSub, refName, commitSHA, "2.0"); fErr == nil && existing != nil {
				_ = s.snapRepo.TouchSnapshotAccessed(ctx, existing.ID, time.Now())
				snap = existing
			} else if uErr := s.snapRepo.UpsertSnapshot(ctx, snap); uErr != nil {
				return nil, uErr
			}
		}

		if normSub == "" && s.onBaseExtracted != nil && rm != nil {
			s.onBaseExtracted(ctx, repo.ID, commitSHA, rm)
		}

		return &SnapshotReady{
			Snapshot:   snap,
			RepoMap:    rm,
			GitRepoDir: gitRepoDir,
			RepoRoot:   repoRoot,
			ScopeRoot:  scopeRoot,
		}, nil
	})
	if err != nil {
		return nil, err
	}
	return v.(*SnapshotReady), nil
}
