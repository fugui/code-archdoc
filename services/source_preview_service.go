package services

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strings"

	"code-archdoc/models"
	"code-archdoc/pkg/repomap"
	"code-archdoc/pkg/sandbox"
	"code-common/backend/gitsync"
)

const maxSourcePreviewBytes = 512 * 1024 // 512KB 截断阈值

var reCommitSHA = regexp.MustCompile(`^[0-9a-fA-F]{7,40}$`)

// SourcePreviewRequest 对应 GET /api/documents/:id/source-preview 查询参数。
type SourcePreviewRequest struct {
	DocID     uint
	Commit    string
	File      string
	Scope     string // "" (默认 module) | "repo"（跨模块外部引用白名单预览）
	LineStart int
	LineEnd   int
	Symbol    string
	CanWrite  bool
}

// SourcePreviewVO 对应 GET /api/documents/:id/source-preview 响应（01-http-api-contract.md §3.5）。
type SourcePreviewVO struct {
	RepoID            uint   `json:"repo_id"`
	Subdirectory      string `json:"subdirectory"`
	CommitSHA         string `json:"commit_sha"`
	FilePath          string `json:"file_path"`
	Language          string `json:"language"`
	TotalLines        int    `json:"total_lines"`
	HighlightStart    int    `json:"highlight_start"`
	HighlightEnd      int    `json:"highlight_end"`
	RelocatedBySymbol bool   `json:"relocated_by_symbol"`
	Content           string `json:"content"`
}

// SourcePreviewService 负责受控沙箱内只读源码预览、目录穿越/符号链接拦截、缺失沙箱自动重拉与按符号重定位（F-08 / SC-06）。
type SourcePreviewService struct {
	docRepo    DocumentRepo
	masterRepo SharedMasterRepo
	gitSyncer  GitSyncer
	sandboxDir string
	leaseMgr   *ActiveLeaseManager
	snapSvc    *SnapshotService
}

// WithLeaseManager 注入活跃租约管理器，在源码预览读取期间防止沙箱目录被并发回收（F-27）。
func (s *SourcePreviewService) WithLeaseManager(leaseMgr *ActiveLeaseManager) *SourcePreviewService {
	s.leaseMgr = leaseMgr
	return s
}

// WithSnapshotService 注入快照服务以共享按仓库粒度的工作树读写锁与沙箱同步通道（消除 P-5 并发竞态）。
func (s *SourcePreviewService) WithSnapshotService(snapSvc *SnapshotService) *SourcePreviewService {
	s.snapSvc = snapSvc
	return s
}

func NewSourcePreviewService(
	docRepo DocumentRepo,
	masterRepo SharedMasterRepo,
	gitSyncer GitSyncer,
	sandboxDir string,
) *SourcePreviewService {
	if gitSyncer == nil {
		gitSyncer = DefaultGitSyncer{}
	}
	return &SourcePreviewService{
		docRepo:    docRepo,
		masterRepo: masterRepo,
		gitSyncer:  gitSyncer,
		sandboxDir: sandboxDir,
	}
}

// GetSourcePreview 执行权限隔离、SafeJoin 沙箱边界校验、按 commit 读取或自动重拉以及按 symbol 重定位。
func (s *SourcePreviewService) GetSourcePreview(ctx context.Context, req SourcePreviewRequest) (*SourcePreviewVO, error) {
	fileRaw := strings.TrimSpace(req.File)
	if fileRaw == "" {
		return nil, fmt.Errorf("%w: file 参数不能为空", ErrInvalidRevisionParam)
	}

	// 前置词法拦截：即便沙箱尚未拉取，也要立刻以 403 PATH_ESCAPE 阻断目录穿越、空字节、反斜杠与绝对路径（SC-06）
	if isLexicalPathEscape(fileRaw) {
		return nil, sandbox.ErrPathEscape
	}

	commit := strings.TrimSpace(req.Commit)
	if commit != "" && !reCommitSHA.MatchString(commit) {
		return nil, fmt.Errorf("%w: commit 参数必须为 7~40 位十六进制哈希", ErrInvalidRevisionParam)
	}

	doc, err := s.docRepo.GetByID(ctx, req.DocID)
	if err != nil {
		return nil, err
	}

	// 草稿隔离硬边界：普通用户仅允许查看已发布文档的源码证据
	var (
		viewRev    *models.DocumentRevision
		viewSecEvs []models.SectionEvidence
	)
	if !req.CanWrite {
		if doc.Status != models.DocStatusApproved || doc.PublishedRevisionID == nil {
			return nil, ErrDraftAccessDenied
		}
		rev, evs, rErr := s.docRepo.GetRevisionByIDWithSections(ctx, doc.ID, *doc.PublishedRevisionID)
		if rErr != nil {
			return nil, rErr
		}
		viewRev = rev
		viewSecEvs = evs
	} else if doc.CurrentRevisionNo > 0 {
		rev, evs, rErr := s.docRepo.GetRevisionWithSections(ctx, doc.ID, doc.CurrentRevisionNo)
		if rErr == nil {
			viewRev = rev
			viewSecEvs = evs
		}
	}

	cleanRelFile := path.Clean(strings.TrimPrefix(fileRaw, "./"))
	isRepoScope := strings.TrimSpace(req.Scope) == models.AnchorScopeRepo
	if isRepoScope && doc.Subdirectory != "" {
		// 安全红线（ADR-04 D-3 / SC-16）：当子目录文档携带 scope=repo 请求跨模块外部文件预览时，
		// 必须严格校验 cleanRelFile 是否登记在当前可见修订的 scope=repo 证据锚点或关联快照的 module_context 白名单内，否则以 403 PATH_ESCAPE 拦截！
		if !s.isAllowedRepoScopedFile(ctx, viewRev, viewSecEvs, cleanRelFile) {
			return nil, sandbox.ErrPathEscape
		}
	}

	if commit == "" && viewRev != nil {
		commit = viewRev.CommitSHA
	}

	repo, _ := s.masterRepo.GetRepository(ctx, doc.RepoID)

	releaseRepoLease := s.leaseMgr.AcquireRepo(doc.RepoID)
	defer releaseRepoLease()

	var contentBytes []byte
	if s.snapSvc != nil && s.snapSvc.IsSharedCodesMode() {
		if repo == nil || strings.TrimSpace(repo.URL) == "" {
			return nil, models.ErrNotFound
		}
		repoDir, rErr := s.snapSvc.ResolveRepoLocalPath(doc.RepoID, repo.URL)
		if rErr != nil {
			return nil, fmt.Errorf("解析共享代码仓路径失败: %w", rErr)
		}
		_, gitStatErr := os.Stat(filepath.Join(repoDir, ".git"))
		if os.IsNotExist(gitStatErr) || commit == "" {
			syncedPath, syncedSHA, syncErr := s.snapSvc.EnsureSandboxSynced(ctx, repo, doc.RefName)
			if syncErr != nil {
				return nil, fmt.Errorf("同步共享代码仓失败: %w", syncErr)
			}
			if syncedPath != "" {
				repoDir = syncedPath
			}
			if commit == "" {
				commit = syncedSHA
			}
		}
		if commit == "" {
			return nil, models.ErrNotFound
		}

		gitRelPath := cleanRelFile
		if !isRepoScope && doc.Subdirectory != "" {
			gitRelPath = path.Join(doc.Subdirectory, cleanRelFile)
		}
		gitRelPath = path.Clean(strings.TrimPrefix(gitRelPath, "./"))
		if isLexicalPathEscape(gitRelPath) {
			return nil, sandbox.ErrPathEscape
		}

		var readErr error
		showFn := func() error {
			data, sErr := gitsync.ShowFileAtCommit(ctx, repoDir, commit, gitRelPath)
			if sErr != nil {
				return sErr
			}
			contentBytes = data
			return nil
		}
		readErr = s.snapSvc.WithRepoSharedReadLock(ctx, doc.RepoID, repoDir, showFn)
		if readErr != nil && s.snapSvc.IsSharedWriteEnabled() {
			// 先释放读锁再持独占写锁补拉缺失提交对象，严禁锁嵌套死锁
			lock, lockErr := gitsync.AcquireRepoLock(ctx, s.snapSvc.SharedCodesDir(), repoDir, gitsync.LockExclusive)
			if lockErr == nil {
				fetchErr := gitsync.FetchCommitMetadata(ctx, repoDir, repo.URL, commit)
				_ = lock.Release()
				if fetchErr == nil {
					readErr = s.snapSvc.WithRepoSharedReadLock(ctx, doc.RepoID, repoDir, showFn)
				}
			}
		}
		if readErr != nil {
			// 共享模式下严禁回退读取 code-shield 物理工作树文件
			return nil, models.ErrNotFound
		}
	} else {
		// 独立模式：定位本地沙箱目录；若已被 LRU 回收缺失，则按仓库配置通过 SnapshotService 持写锁自动重新拉取
		repoDir := filepath.Join(s.sandboxDir, fmt.Sprintf("repo_%d", doc.RepoID))
		if _, statErr := os.Stat(repoDir); os.IsNotExist(statErr) {
			if repo != nil && strings.TrimSpace(repo.URL) != "" {
				if s.snapSvc != nil {
					syncedPath, _, syncErr := s.snapSvc.EnsureSandboxSynced(ctx, repo, doc.RefName)
					if syncErr != nil {
						return nil, fmt.Errorf("自动重拉代码沙箱失败: %w", syncErr)
					}
					if syncedPath != "" {
						repoDir = syncedPath
					}
				} else if s.gitSyncer != nil {
					syncRes, syncErr := s.gitSyncer.Sync(ctx, gitsync.SyncOptions{
						RepoURL:        repo.URL,
						LocalPath:      repoDir,
						Branch:         doc.RefName,
						Depth:          1,
						AutoHealCache:  true,
						CleanUntracked: true,
					})
					if syncErr != nil {
						return nil, fmt.Errorf("自动重拉代码沙箱失败: %w", syncErr)
					}
					if syncRes != nil && syncRes.LocalPath != "" {
						repoDir = syncRes.LocalPath
					}
				} else {
					return nil, models.ErrNotFound
				}
			} else {
				return nil, models.ErrNotFound
			}
		}

		readFn := func() error {
			scopeRoot := repoDir
			readSubdir := doc.Subdirectory
			if isRepoScope {
				readSubdir = ""
			} else if doc.Subdirectory != "" {
				joinedScope, sErr := sandbox.SafeJoin(repoDir, doc.Subdirectory)
				if sErr != nil {
					return sandbox.ErrPathEscape
				}
				scopeRoot = joinedScope
			}

			// 强制经 SafeJoin + EvalSymlinks 阻断目录穿越与仓库内指向沙箱外文件的符号链接逃逸（SC-06）
			targetPath, safeErr := sandbox.SafeJoin(scopeRoot, fileRaw)
			if safeErr != nil {
				return sandbox.ErrPathEscape
			}

			data, rErr := s.readSourceBytes(ctx, repoDir, repo, readSubdir, commit, cleanRelFile, targetPath)
			if rErr != nil {
				return rErr
			}
			contentBytes = data
			return nil
		}
		if s.snapSvc != nil {
			err = s.snapSvc.WithRepoReadLock(doc.RepoID, readFn)
		} else {
			err = readFn()
		}
		if err != nil {
			return nil, err
		}
	}

	lang := detectSourceLanguage(cleanRelFile)
	normalizedContent := strings.ReplaceAll(string(contentBytes), "\r\n", "\n")
	allLines := strings.Split(normalizedContent, "\n")
	totalLines := len(allLines)

	hlStart := req.LineStart
	hlEnd := req.LineEnd
	relocated := false

	if symQuery := strings.TrimSpace(req.Symbol); symQuery != "" {
		if sStart, sEnd, found := s.relocateSymbol(ctx, cleanRelFile, lang, contentBytes, allLines, symQuery); found {
			if sStart != hlStart || sEnd != hlEnd {
				relocated = true
			}
			hlStart = sStart
			hlEnd = sEnd
		}
	}

	if hlStart < 0 {
		hlStart = 0
	}
	if hlStart > totalLines {
		hlStart = totalLines
	}
	if hlEnd < hlStart {
		hlEnd = hlStart
	}
	if hlEnd > totalLines {
		hlEnd = totalLines
	}

	displayContent := normalizedContent
	if len(displayContent) > maxSourcePreviewBytes {
		displayContent = truncateAroundWindow(allLines, hlStart, hlEnd)
	}

	return &SourcePreviewVO{
		RepoID:            doc.RepoID,
		Subdirectory:      doc.Subdirectory,
		CommitSHA:         commit,
		FilePath:          cleanRelFile,
		Language:          lang,
		TotalLines:        totalLines,
		HighlightStart:    hlStart,
		HighlightEnd:      hlEnd,
		RelocatedBySymbol: relocated,
		Content:           displayContent,
	}, nil
}

func (s *SourcePreviewService) isAllowedRepoScopedFile(
	ctx context.Context,
	viewRev *models.DocumentRevision,
	viewSecEvs []models.SectionEvidence,
	cleanRelFile string,
) bool {
	if cleanRelFile == "" || cleanRelFile == "." {
		return false
	}
	for _, se := range viewSecEvs {
		var anchors []models.EvidenceAnchor
		_ = json.Unmarshal(se.EvidencesJSON, &anchors)
		for _, a := range anchors {
			if a.Scope == models.AnchorScopeRepo && path.Clean(strings.TrimPrefix(a.FilePath, "./")) == cleanRelFile {
				return true
			}
		}
	}
	return false
}

func (s *SourcePreviewService) readSourceBytes(
	ctx context.Context,
	repoDir string,
	repo *models.Repository,
	subdir string,
	commitSHA string,
	cleanRelFile string,
	safeTargetPath string,
) ([]byte, error) {
	// 若沙箱包含 .git 且指定了 commitSHA，优先按精确提交快照读取（不切换工作区 HEAD）
	if commitSHA != "" {
		if _, gitErr := os.Stat(filepath.Join(repoDir, ".git")); gitErr == nil {
			gitRelPath := cleanRelFile
			if subdir != "" {
				gitRelPath = path.Join(subdir, cleanRelFile)
			}
			if data, err := gitsync.ShowFileAtCommit(ctx, repoDir, commitSHA, gitRelPath); err == nil {
				return data, nil
			}
			// 若浅克隆缺失历史提交，尝试按提交哈希拉取对象后重试
			if repo != nil && strings.TrimSpace(repo.URL) != "" {
				if fetchErr := gitsync.FetchCommitMetadata(ctx, repoDir, repo.URL, commitSHA); fetchErr == nil {
					if data, err := gitsync.ShowFileAtCommit(ctx, repoDir, commitSHA, gitRelPath); err == nil {
						return data, nil
					}
				}
			}
		}
	}

	// 回退读取经 SafeJoin 验证的工作区物理文件（兼容无 .git 的夹具目录与当前 HEAD 文件）
	info, err := os.Stat(safeTargetPath)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, models.ErrNotFound
		}
		return nil, err
	}
	if info.IsDir() {
		return nil, fmt.Errorf("%w: 目标路径为目录而非文件", ErrInvalidRevisionParam)
	}
	return os.ReadFile(safeTargetPath)
}

func (s *SourcePreviewService) relocateSymbol(
	ctx context.Context,
	relPath string,
	lang string,
	content []byte,
	lines []string,
	symbol string,
) (int, int, bool) {
	shortSym := symbol
	if idx := strings.LastIndex(shortSym, "::"); idx >= 0 {
		shortSym = shortSym[idx+2:]
	} else if idx := strings.LastIndex(shortSym, "/"); idx >= 0 {
		shortSym = shortSym[idx+1:]
	} else if idx := strings.LastIndex(shortSym, "."); idx >= 0 {
		shortSym = shortSym[idx+1:]
	}

	// 1. .proto 文件优先使用纯 Go Proto 解析器精确重定位
	if strings.HasSuffix(strings.ToLower(relPath), ".proto") {
		if res, _ := repomap.ParseProtoFile(ctx, relPath, content); res != nil && res.Contract != nil {
			pf := res.Contract
			for _, svc := range pf.Services {
				if svc.FullName == symbol || svc.Name == shortSym {
					if svc.Span.LineStart > 0 {
						return svc.Span.LineStart, max(svc.Span.LineEnd, svc.Span.LineStart), true
					}
				}
				for _, rpc := range svc.RPCs {
					if svc.FullName+"/"+rpc.MethodName == symbol || rpc.MethodName == shortSym {
						if rpc.Span.LineStart > 0 {
							return rpc.Span.LineStart, max(rpc.Span.LineEnd, rpc.Span.LineStart), true
						}
					}
				}
			}
			for _, msg := range pf.Messages {
				if msg.FullName == symbol || msg.Name == shortSym {
					if msg.Span.LineStart > 0 {
						return msg.Span.LineStart, max(msg.Span.LineEnd, msg.Span.LineStart), true
					}
				}
			}
		}
	}

	// 2. 轻量文本重定位（零 CGO）
	for i, line := range lines {
		if strings.Contains(line, symbol) || (shortSym != "" && strings.Contains(line, shortSym)) {
			return i + 1, i + 1, true
		}
	}
	return 0, 0, false
}

func isLexicalPathEscape(raw string) bool {
	if strings.ContainsRune(raw, '\x00') || strings.Contains(raw, `\`) {
		return true
	}
	if strings.HasPrefix(raw, "/") || filepath.IsAbs(raw) {
		return true
	}
	for _, seg := range strings.Split(raw, "/") {
		if seg == ".." {
			return true
		}
	}
	cleaned := path.Clean(raw)
	return cleaned == ".." || strings.HasPrefix(cleaned, "../") || strings.HasPrefix(cleaned, "/")
}

func detectSourceLanguage(relPath string) string {
	ext := strings.ToLower(path.Ext(relPath))
	switch ext {
	case ".cpp", ".cc", ".cxx", ".hpp", ".hh", ".hxx", ".h":
		return "cpp"
	case ".c":
		return "c"
	case ".proto":
		return "protobuf"
	case ".go":
		return "go"
	case ".java":
		return "java"
	case ".py":
		return "python"
	case ".ts", ".tsx":
		return "typescript"
	case ".js", ".jsx":
		return "javascript"
	case ".yaml", ".yml":
		return "yaml"
	case ".json":
		return "json"
	case ".sql":
		return "sql"
	case ".md", ".markdown":
		return "markdown"
	case ".sh", ".bash":
		return "bash"
	case ".toml":
		return "toml"
	case ".ini", ".conf", ".cfg":
		return "ini"
	default:
		base := strings.ToLower(path.Base(relPath))
		if base == "cmakelists.txt" {
			return "cmake"
		}
		if base == "makefile" {
			return "makefile"
		}
		return "plaintext"
	}
}

func truncateAroundWindow(lines []string, hlStart, hlEnd int) string {
	if len(lines) == 0 {
		return ""
	}
	center := hlStart
	if center <= 0 {
		center = 1
	}
	startIdx := center - 200
	if startIdx < 0 {
		startIdx = 0
	}
	endIdx := hlEnd + 200
	if hlEnd <= 0 {
		endIdx = startIdx + 400
	}
	if endIdx > len(lines) {
		endIdx = len(lines)
	}
	var sb strings.Builder
	if startIdx > 0 {
		fmt.Fprintf(&sb, "// ... 已省略前 %d 行（文件超过 512KB 自动截取上下文窗口） ...\n", startIdx)
	}
	sb.WriteString(strings.Join(lines[startIdx:endIdx], "\n"))
	if endIdx < len(lines) {
		fmt.Fprintf(&sb, "\n// ... 已省略后 %d 行 ...", len(lines)-endIdx)
	}
	return sb.String()
}
