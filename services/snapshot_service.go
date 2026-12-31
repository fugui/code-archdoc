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
	Snapshot  *models.RepoSnapshot
	RepoMap   *repomap.RepoMap
	RepoRoot  string
	ScopeRoot string
	Reused    bool
}

// SnapshotService 编排受控 Git 沙箱同步、工作树读写互斥、无 .git 子模块只读视图与轻量 RepoMap 构建（ADR-15）。
type SnapshotService struct {
	snapRepo        SnapshotRepo
	gitSyncer       GitSyncer
	sandboxDir      string
	maxFileBytes    int64
	maxRepoFiles    int
	maxRepoDuration time.Duration
	leaseMgr        *ActiveLeaseManager
	worktreeLocker  *RepoWorktreeLocker
	onBaseExtracted func(ctx context.Context, repoID uint, commitSHA string, rm *repomap.RepoMap)

	syncSF        singleflight.Group
	syncExtractSF singleflight.Group
	viewExportSF  singleflight.Group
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

// EnsureSandboxSynced 在独占写锁下同步指定仓库的本地沙箱工作树（严禁外部绕过锁直接调用 gitsync.Sync）。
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

// AcquireRepoLease 暴露仓库活跃租约获取接口，供外部长操作保护沙箱不被并发回收。
func (s *SnapshotService) AcquireRepoLease(repoID uint) func() {
	return s.leaseMgr.AcquireRepo(repoID)
}

// ResolveSandboxScope 解析指定仓库与规范化子目录对应的沙箱根目录及分析根目录（含越界校验）。
func (s *SnapshotService) ResolveSandboxScope(repoID uint, normSubdir string) (repoRoot string, scopeRoot string, ok bool) {
	if s == nil || s.sandboxDir == "" || repoID == 0 {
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
		repoRoot, commitSHA, syncErr := s.EnsureSandboxSynced(ctx, repo, refName)
		if syncErr != nil {
			return nil, syncErr
		}

		scopeRoot := repoRoot
		if normSub != "" {
			var jErr error
			scopeRoot, jErr = sandbox.SafeJoin(repoRoot, normSub)
			if jErr != nil {
				return nil, jErr
			}
		}

		var rm *repomap.RepoMap
		if rErr := s.WithRepoReadLock(repo.ID, func() error {
			var bErr error
			rm, bErr = s.BuildRepoMapForScope(ctx, repoRoot, normSub, activeModules)
			return bErr
		}); rErr != nil {
			return nil, rErr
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
			Snapshot:  snap,
			RepoMap:   rm,
			RepoRoot:  repoRoot,
			ScopeRoot: scopeRoot,
		}, nil
	})
	if err != nil {
		return nil, err
	}
	return v.(*SnapshotReady), nil
}
