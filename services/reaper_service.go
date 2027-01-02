package services

import (
	"context"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"code-archdoc/config"
	"code-archdoc/models"
	"code-archdoc/pkg/agent"
)

const (
	defaultReapHighWatermark = 0.90
	defaultReapLowWatermark  = 0.75
	draftPriorityAgeWindow   = 24 * time.Hour
)

// ReaperConfig 定义沙箱配额及周期回收配置（F-27 / ADR-15 已移除 ir_cache）。
type ReaperConfig struct {
	SandboxDir      string
	PublishDir      string
	SandboxMaxBytes int64 // 默认 20 GB
	ReapInterval    time.Duration
	HighWatermark   float64 // 默认 0.90
	LowWatermark    float64 // 默认 0.75
	SharedCodesMode bool    // 启用共享 code-shield codes_dir 模式时硬熔断，严禁删除任何仓库目录
}

// ReapResultVO 对应 POST /api/admin/storage/reap 响应。
type ReapResultVO struct {
	ReapedSandboxes     int   `json:"reaped_sandboxes"`
	FreedBytes          int64 `json:"freed_bytes"`
	SkippedActiveLeases int   `json:"skipped_active_leases"`
}

// StorageStatsVO 对应 GET /api/admin/storage/stats 响应。
type StorageStatsVO struct {
	Sandbox    SandboxStorageStatVO `json:"sandbox"`
	PublishDir PublishStorageStatVO `json:"publish_dir"`
	Scheduler  SchedulerStatsVO     `json:"scheduler"`
}

type SandboxStorageStatVO struct {
	UsedMB       int64 `json:"used_mb"`
	MaxMB        int64 `json:"max_mb"`
	RepoCount    int   `json:"repo_count"`
	ActiveLeases int   `json:"active_leases"`
}

type PublishStorageStatVO struct {
	UsedMB         int64 `json:"used_mb"`
	PublishedFiles int   `json:"published_files"`
}

// ResourceReaper 实现受 ActiveLeaseManager 硬保护的双级 LRU 磁盘配额回收与存储观测统计（F-27 / ADR-16）。
type ResourceReaper struct {
	cfg         ReaperConfig
	snapRepo    SnapshotRepo
	govRepo     GovernanceRepo
	leaseMgr    *ActiveLeaseManager
	scheduler   *TaskScheduler
	preGenRepo  PreGenSessionRepo
	taskRepo    TaskRepo
	agentRunner agent.AgentRunner

	reapMu   sync.Mutex
	lifeMu   sync.Mutex
	started  bool
	stopFunc context.CancelFunc
	wg       sync.WaitGroup
}

// WithPreGenReaper 注入 ADR-16 前置对齐会话仓储、任务仓储与 AgentRunner，启用三项保底回收（僵尸轮次/2h空闲内存/7d草稿过期，严禁过期 confirmed）。
func (r *ResourceReaper) WithPreGenReaper(preGenRepo PreGenSessionRepo, taskRepo TaskRepo, runner agent.AgentRunner) *ResourceReaper {
	r.preGenRepo = preGenRepo
	r.taskRepo = taskRepo
	r.agentRunner = runner
	return r
}

// NewResourceReaper 构造磁盘配额回收与统计服务。
func NewResourceReaper(
	cfg ReaperConfig,
	snapRepo SnapshotRepo,
	govRepo GovernanceRepo,
	leaseMgr *ActiveLeaseManager,
	scheduler *TaskScheduler,
) *ResourceReaper {
	if cfg.SandboxMaxBytes <= 0 {
		cfg.SandboxMaxBytes = 20480 * 1024 * 1024
	}
	if cfg.ReapInterval <= 0 {
		cfg.ReapInterval = 10 * time.Minute
	}
	if cfg.HighWatermark <= 0 || cfg.HighWatermark > 1 {
		cfg.HighWatermark = defaultReapHighWatermark
	}
	if cfg.LowWatermark <= 0 || cfg.LowWatermark >= cfg.HighWatermark {
		cfg.LowWatermark = defaultReapLowWatermark
	}
	if leaseMgr == nil {
		leaseMgr = NewActiveLeaseManager()
	}
	return &ResourceReaper{
		cfg:       cfg,
		snapRepo:  snapRepo,
		govRepo:   govRepo,
		leaseMgr:  leaseMgr,
		scheduler: scheduler,
	}
}

// Start 启动后台周期水位监控与 LRU 回收协程；当 ctx 取消或调用 Stop() 时干净退出。
func (r *ResourceReaper) Start(parentCtx context.Context) {
	if parentCtx == nil {
		parentCtx = context.Background()
	}
	r.lifeMu.Lock()
	if r.started {
		r.lifeMu.Unlock()
		return
	}
	r.started = true
	loopCtx, cancel := context.WithCancel(parentCtx)
	r.stopFunc = cancel
	r.lifeMu.Unlock()

	r.wg.Add(1)
	go func() {
		defer r.wg.Done()
		ticker := time.NewTicker(r.cfg.ReapInterval)
		defer ticker.Stop()

		for {
			select {
			case <-loopCtx.Done():
				return
			case <-ticker.C:
				if _, err := r.Reap(loopCtx); err != nil && loopCtx.Err() == nil {
					log.Printf("[%s] 后台 LRU 磁盘配额回收执行异常: %v", config.ServiceName, err)
				}
			}
		}
	}()
}

// Stop 优雅停止后台回收协程并等待退出（AC-M6-03）。
func (r *ResourceReaper) Stop() {
	r.lifeMu.Lock()
	cancel := r.stopFunc
	r.started = false
	r.lifeMu.Unlock()

	if cancel != nil {
		cancel()
	}
	r.wg.Wait()
}

// Reap 执行一次完整的沙箱与 Code IR 分级 LRU 配额回收（高水位 90% -> 低水位 75%），严格保护全部活跃租约。
func (r *ResourceReaper) Reap(ctx context.Context) (*ReapResultVO, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	r.reapMu.Lock()
	defer r.reapMu.Unlock()

	res := &ReapResultVO{}

	// 1. 沙箱工作区 (sandbox_dir) 及子模块只读视图 (sandbox_views) LRU 回收
	sbReaped, sbFreed, sbSkipped, err := r.reapSandboxes(ctx)
	if err != nil {
		return nil, err
	}
	res.ReapedSandboxes = sbReaped
	res.FreedBytes += sbFreed
	res.SkippedActiveLeases += sbSkipped

	if vReaped, vFreed, vSkipped, vErr := r.reapSandboxViews(ctx); vErr == nil {
		res.ReapedSandboxes += vReaped
		res.FreedBytes += vFreed
		res.SkippedActiveLeases += vSkipped
	}

	if rReaped, rFreed, rErr := r.reapRefViews(ctx); rErr == nil {
		res.ReapedSandboxes += rReaped
		res.FreedBytes += rFreed
	}

	// 4. ADR-16 前置交互对齐会话三项保底清理（崩溃僵尸轮次、2h 空闲内存会话回收、7d 未确认草稿过期；严禁触碰 confirmed）
	r.ReapPreGenSessions(ctx, time.Now())

	return res, nil
}

// PreGenReapStats 记录一次前置对齐会话保底清理的统计结果（供监控与单测验证）。
type PreGenReapStats struct {
	RecoveredStuck       int
	DeletedIdleSessions  int
	ExpiredDraftSessions int64
}

// ReapPreGenSessions 执行 ADR-16 D-3.2 三项前置会话保底清理：
// 1. 超过 (pregen_turn_timeout + 60s) 仍滞留 analyzing/synthesizing 的崩溃僵尸轮次 → round>=1 回退 awaiting_answers，否则标 failed；
// 2. 非运行态且空闲超 2h 的 agent_session_id（confirmed 态须确保关联 GenTask 已终态）→ 调用 DeleteSession 释放内存并清空列；
// 3. 仅对未确认草稿 (draft/awaiting_answers/blueprint_ready/failed) 空闲超 7d 标为 expired，严禁过期 confirmed 永久血缘档案。
func (r *ResourceReaper) ReapPreGenSessions(ctx context.Context, now time.Time) PreGenReapStats {
	var stats PreGenReapStats
	if r == nil || r.preGenRepo == nil {
		return stats
	}
	if now.IsZero() {
		now = time.Now()
	}

	turnTimeout := time.Duration(config.AppConfig.OpenCode.EffectivePreGenTurnTimeoutSeconds())*time.Second + 60*time.Second
	stuckBefore := now.Add(-turnTimeout)
	if stuckRows, err := r.preGenRepo.ListStuckRunning(ctx, stuckBefore); err == nil {
		for _, row := range stuckRows {
			nextStatus := models.PreGenStatusFailed
			errMsg := "预分析/蓝图汇总轮次超时或服务异常中断，已自动恢复，请重试"
			if row.RoundCount >= 1 {
				nextStatus = models.PreGenStatusAwaitingAnswers
				errMsg = "上一轮追问或蓝图汇总因超时/服务重启中断，已无损保留已完成问答结果，请重试"
			}
			ok, tErr := r.preGenRepo.TransitionPreGenStatus(ctx, row.ID, models.PreGenRunningStatuses, nextStatus, map[string]any{
				"last_error": errMsg,
			})
			if tErr == nil && ok {
				stats.RecoveredStuck++
			}
		}
	}

	idleBefore := now.Add(-2 * time.Hour)
	if idleRows, err := r.preGenRepo.ListIdleWithAgentSession(ctx, idleBefore); err == nil {
		for _, row := range idleRows {
			sid := strings.TrimSpace(row.AgentSessionID)
			if sid == "" {
				continue
			}
			if row.Status == models.PreGenStatusConfirmed && row.GeneratedTaskID != nil && *row.GeneratedTaskID > 0 && r.taskRepo != nil {
				if t, _, tErr := r.taskRepo.GetTaskWithSlots(ctx, *row.GeneratedTaskID); tErr == nil && t != nil {
					if t.Status != models.TaskStatusReady && t.Status != models.TaskStatusFailed && t.Status != models.TaskStatusCanceled {
						// 关联生成任务仍在运行，暂不回收会话内存
						continue
					}
				}
			}
			if r.agentRunner != nil {
				_ = r.agentRunner.DeleteSession(ctx, sid)
			}
			if cErr := r.preGenRepo.ClearAgentSessionID(ctx, row.ID); cErr == nil {
				stats.DeletedIdleSessions++
			}
		}
	}

	expireBefore := now.Add(-7 * 24 * time.Hour)
	if n, err := r.preGenRepo.ExpireInactiveDrafts(ctx, expireBefore); err == nil {
		stats.ExpiredDraftSessions = n
	}

	return stats
}

func (r *ResourceReaper) reapSandboxes(ctx context.Context) (reaped int, freed int64, skipped int, err error) {
	// 共享 code-shield codes_dir 模式硬熔断：严禁回收或删除共享代码仓目录
	if r.cfg.SharedCodesMode {
		return 0, 0, 0, nil
	}
	root := strings.TrimSpace(r.cfg.SandboxDir)
	if root == "" {
		return 0, 0, 0, nil
	}
	absRoot, err := filepath.Abs(root)
	if err != nil {
		return 0, 0, 0, err
	}
	entries, readErr := os.ReadDir(absRoot)
	if readErr != nil {
		if os.IsNotExist(readErr) {
			return 0, 0, 0, nil
		}
		return 0, 0, 0, readErr
	}

	var repoLastAccess map[uint]time.Time
	if r.snapRepo != nil {
		var accessErr error
		repoLastAccess, accessErr = r.snapRepo.ListLatestAccessByRepo(ctx)
		if accessErr != nil {
			log.Printf("[%s] 读取仓库快照最近访问时间失败，回退为目录 mtime: %v", config.ServiceName, accessErr)
		}
	}

	type sandboxEntry struct {
		repoID     uint
		path       string
		sizeBytes  int64
		lastAccess time.Time
		active     bool
	}

	var items []sandboxEntry
	var totalBytes int64
	for _, ent := range entries {
		if !ent.IsDir() {
			continue
		}
		dirPath := filepath.Join(absRoot, ent.Name())
		sz, modTime, _ := dirUsageStats(dirPath)
		totalBytes += sz

		repoID := parseRepoIDFromSandboxName(ent.Name())
		lastAccess := modTime
		if repoID > 0 && repoLastAccess != nil {
			if dbAt, ok := repoLastAccess[repoID]; ok && dbAt.After(lastAccess) {
				lastAccess = dbAt
			}
		}

		active := repoID > 0 && r.leaseMgr.IsRepoActive(repoID)
		items = append(items, sandboxEntry{
			repoID:     repoID,
			path:       dirPath,
			sizeBytes:  sz,
			lastAccess: lastAccess,
			active:     active,
		})
	}

	highBytes := int64(float64(r.cfg.SandboxMaxBytes) * r.cfg.HighWatermark)
	lowBytes := int64(float64(r.cfg.SandboxMaxBytes) * r.cfg.LowWatermark)
	if totalBytes <= highBytes {
		return 0, 0, 0, nil
	}

	sort.Slice(items, func(i, j int) bool {
		if !items[i].lastAccess.Equal(items[j].lastAccess) {
			return items[i].lastAccess.Before(items[j].lastAccess)
		}
		return items[i].path < items[j].path
	})

	rootPrefix := absRoot + string(os.PathSeparator)
	for _, it := range items {
		if ctx.Err() != nil {
			break
		}
		if totalBytes <= lowBytes {
			break
		}
		if it.active {
			skipped++
			continue
		}
		// 严格边界校验，防止越界删除
		cleanTarget := filepath.Clean(it.path)
		if !strings.HasPrefix(cleanTarget, rootPrefix) {
			continue
		}
		if rmErr := os.RemoveAll(cleanTarget); rmErr != nil && !os.IsNotExist(rmErr) {
			log.Printf("[%s] 回收沙箱目录 %s 失败: %v", config.ServiceName, cleanTarget, rmErr)
			continue
		}
		reaped++
		freed += it.sizeBytes
		totalBytes -= it.sizeBytes
	}

	return reaped, freed, skipped, nil
}

func (r *ResourceReaper) reapSandboxViews(ctx context.Context) (reaped int, freed int64, skipped int, err error) {
	sandboxRoot := strings.TrimSpace(r.cfg.SandboxDir)
	if sandboxRoot == "" {
		return 0, 0, 0, nil
	}
	viewsRoot := filepath.Join(filepath.Dir(sandboxRoot), "sandbox_views")
	absViews, err := filepath.Abs(viewsRoot)
	if err != nil {
		return 0, 0, 0, err
	}
	entries, readErr := os.ReadDir(absViews)
	if readErr != nil {
		if os.IsNotExist(readErr) {
			return 0, 0, 0, nil
		}
		return 0, 0, 0, readErr
	}
	rootPrefix := absViews + string(os.PathSeparator)
	now := time.Now()
	viewCutoff := now.Add(-draftPriorityAgeWindow)
	tmpCutoff := now.Add(-time.Hour)
	for _, ent := range entries {
		if ctx.Err() != nil {
			break
		}
		if !ent.IsDir() {
			continue
		}
		name := ent.Name()
		var cutoff time.Time
		switch {
		case (strings.HasPrefix(name, ".v2_repo_") || strings.HasPrefix(name, ".repo_")) && strings.Contains(name, ".tmp-"):
			cutoff = tmpCutoff
		case strings.HasPrefix(name, "repo_") && strings.HasSuffix(name, ".tmp"):
			cutoff = tmpCutoff
		case strings.HasPrefix(name, "v2_repo_") || strings.HasPrefix(name, "repo_"):
			cutoff = viewCutoff
		default:
			continue
		}
		dirPath := filepath.Join(absViews, name)
		sz, modTime, _ := dirUsageStats(dirPath)
		repoID := parseRepoIDFromSandboxName(name)
		if repoID > 0 && r.leaseMgr.IsRepoActive(repoID) {
			skipped++
			continue
		}
		if modTime.After(cutoff) {
			continue
		}
		cleanTarget := filepath.Clean(dirPath)
		if !strings.HasPrefix(cleanTarget, rootPrefix) {
			continue
		}
		if rmErr := os.RemoveAll(cleanTarget); rmErr != nil && !os.IsNotExist(rmErr) {
			log.Printf("[%s] 回收子模块只读视图 %s 失败: %v", config.ServiceName, cleanTarget, rmErr)
			continue
		}
		reaped++
		freed += sz
	}
	return reaped, freed, skipped, nil
}

func (r *ResourceReaper) reapRefViews(ctx context.Context) (reaped int, freed int64, err error) {
	sandboxRoot := strings.TrimSpace(r.cfg.SandboxDir)
	if sandboxRoot == "" {
		return 0, 0, nil
	}
	viewsRoot := filepath.Join(filepath.Dir(sandboxRoot), "ref_views")
	absViews, err := filepath.Abs(viewsRoot)
	if err != nil {
		return 0, 0, err
	}
	entries, readErr := os.ReadDir(absViews)
	if readErr != nil {
		if os.IsNotExist(readErr) {
			return 0, 0, nil
		}
		return 0, 0, readErr
	}
	rootPrefix := absViews + string(os.PathSeparator)
	now := time.Now()
	viewCutoff := now.Add(-draftPriorityAgeWindow)
	tmpCutoff := now.Add(-time.Hour)
	for _, ent := range entries {
		if ctx.Err() != nil {
			break
		}
		if !ent.IsDir() {
			continue
		}
		name := ent.Name()
		var cutoff time.Time
		switch {
		case strings.HasPrefix(name, "v1_"):
			cutoff = viewCutoff
		case strings.HasPrefix(name, ".v1_") && strings.Contains(name, ".tmp-"):
			cutoff = tmpCutoff
		default:
			continue
		}
		dirPath := filepath.Join(absViews, name)
		sz, modTime, _ := dirUsageStats(dirPath)
		if modTime.After(cutoff) {
			continue
		}
		cleanTarget := filepath.Clean(dirPath)
		if !strings.HasPrefix(cleanTarget, rootPrefix) {
			continue
		}
		if rmErr := os.RemoveAll(cleanTarget); rmErr != nil && !os.IsNotExist(rmErr) {
			log.Printf("[%s] 回收参考文档只读视图 %s 失败: %v", config.ServiceName, cleanTarget, rmErr)
			continue
		}
		reaped++
		freed += sz
	}
	return reaped, freed, nil
}

// GetStorageStats 汇总 sandbox_dir、publish_dir 与 TaskScheduler 运行态势（ADR-15 已移除 ir_cache）。
func (r *ResourceReaper) GetStorageStats(ctx context.Context) (*StorageStatsVO, error) {
	if ctx == nil {
		ctx = context.Background()
	}

	sbBytes, sbRepos := scanSandboxOverview(r.cfg.SandboxDir)
	pubBytes, pubFiles := scanPublishedFiles(r.cfg.PublishDir)

	var schedStats SchedulerStatsVO
	if r.scheduler != nil {
		schedStats = r.scheduler.Stats()
	}

	return &StorageStatsVO{
		Sandbox: SandboxStorageStatVO{
			UsedMB:       bytesToMB(sbBytes),
			MaxMB:        bytesToMB(r.cfg.SandboxMaxBytes),
			RepoCount:    sbRepos,
			ActiveLeases: r.leaseMgr.ActiveRepoCount(),
		},
		PublishDir: PublishStorageStatVO{
			UsedMB:         bytesToMB(pubBytes),
			PublishedFiles: pubFiles,
		},
		Scheduler: schedStats,
	}, nil
}

func parseRepoIDFromSandboxName(name string) uint {
	trimmed := strings.TrimPrefix(name, ".")
	trimmed = strings.TrimPrefix(trimmed, "v2_")
	if !strings.HasPrefix(trimmed, "repo_") {
		return 0
	}
	rest := strings.TrimPrefix(trimmed, "repo_")
	if idx := strings.IndexAny(rest, "_."); idx >= 0 {
		rest = rest[:idx]
	}
	if rest == "" {
		return 0
	}
	v, err := strconv.ParseUint(rest, 10, 64)
	if err != nil {
		return 0
	}
	return uint(v)
}

func dirUsageStats(dir string) (totalBytes int64, latestMod time.Time, fileCount int) {
	if strings.TrimSpace(dir) == "" {
		return 0, time.Time{}, 0
	}
	_ = filepath.WalkDir(dir, func(_ string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		info, infoErr := d.Info()
		if infoErr != nil {
			return nil
		}
		if info.ModTime().After(latestMod) {
			latestMod = info.ModTime()
		}
		if !d.IsDir() {
			totalBytes += info.Size()
			fileCount++
		}
		return nil
	})
	return totalBytes, latestMod, fileCount
}

func scanSandboxOverview(dir string) (totalBytes int64, repoCount int) {
	if strings.TrimSpace(dir) == "" {
		return 0, 0
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return 0, 0
	}
	for _, ent := range entries {
		if !ent.IsDir() {
			continue
		}
		repoCount++
		sz, _, _ := dirUsageStats(filepath.Join(dir, ent.Name()))
		totalBytes += sz
	}
	return totalBytes, repoCount
}

func scanPublishedFiles(dir string) (totalBytes int64, mdCount int) {
	if strings.TrimSpace(dir) == "" {
		return 0, 0
	}
	_ = filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		name := d.Name()
		if d.IsDir() && strings.HasPrefix(name, ".") {
			return filepath.SkipDir
		}
		if d.IsDir() {
			return nil
		}
		info, infoErr := d.Info()
		if infoErr == nil {
			totalBytes += info.Size()
		}
		if strings.HasSuffix(strings.ToLower(name), ".md") && !strings.EqualFold(name, "README.md") {
			mdCount++
		}
		return nil
	})
	return totalBytes, mdCount
}

func bytesToMB(b int64) int64 {
	if b <= 0 {
		return 0
	}
	const mb = 1024 * 1024
	if b < mb {
		return 1
	}
	return (b + mb/2) / mb
}
