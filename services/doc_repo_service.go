package services

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"code-archdoc/config"
	"code-archdoc/models"
	"code-archdoc/pkg/frontmatter"
	"code-archdoc/pkg/gitprovider"
	"code-archdoc/pkg/indexer"
	"code-archdoc/pkg/refdoc"
	"code-archdoc/pkg/sandbox"
	"code-archdoc/pkg/security"
	"code-common/backend/gitsync"
	commonModels "code-common/backend/models"

	"gorm.io/datatypes"
)

const (
	defaultDocRepoMaxSyncFiles = 1000
)

var (
	ErrInvalidDocRepoParam = errors.New("文档仓配置参数非法")
	ErrDocRepoForbidden    = errors.New("无权操作目标架构作用域的文档仓或仓库授权")
	reBranchUnsafeChars    = regexp.MustCompile(`[^A-Za-z0-9._-]+`)
	reFileSlugUnsafeChars  = regexp.MustCompile(`[^A-Za-z0-9\p{Han}._-]+`)
)

// DocRepoProviderFactory 构造 CodeArts 客户端工厂（便于单元测试注入 mock provider）。
type DocRepoProviderFactory func(cfg gitprovider.CodeArtsConfig) (gitprovider.Provider, error)

// ScopeDocRepoBindingVO 作用域文档仓绑定视图对象。
type ScopeDocRepoBindingVO struct {
	ID               uint       `json:"id"`
	ScopeKey         string     `json:"scope_key"`
	ScopeLevel       string     `json:"scope_level"`
	ScopeLabel       string     `json:"scope_label"`
	ArchElementID    *uint      `json:"arch_element_id,omitempty"`
	RepoID           uint       `json:"repo_id"`
	RepoName         string     `json:"repo_name"`
	RepoURL          string     `json:"repo_url"`
	RepoHTTPURL      string     `json:"repo_http_url"`
	RepoProjectID    string     `json:"repo_project_id"`
	DocRootPath      string     `json:"doc_root_path"`
	Branch           string     `json:"branch"`
	EffectiveBranch  string     `json:"effective_branch"`
	SyncMode         string     `json:"sync_mode"`
	RepoRole         string     `json:"repo_role"`
	AutoIndex        bool       `json:"auto_index"`
	LastSyncStatus   string     `json:"last_sync_status"`
	LastSyncedCommit string     `json:"last_synced_commit"`
	LastSyncedAt     *time.Time `json:"last_synced_at,omitempty"`
	LastSyncError    string     `json:"last_sync_error,omitempty"`
	LastSyncedCount  int        `json:"last_synced_count"`
	AuthSource       string     `json:"auth_source"` // repo_override | platform_default | none
	CanEdit          bool       `json:"can_edit"`
	UpdatedAt        time.Time  `json:"updated_at"`
}

// EffectiveDocRepoVO 指定作用域解析出的生效文档仓（含向上继承与推荐默认子目录）。
type EffectiveDocRepoVO struct {
	Configured         bool       `json:"configured"`
	IsInherited        bool       `json:"is_inherited"`
	ScopeKey           string     `json:"scope_key"`
	ScopeLevel         string     `json:"scope_level"`
	ScopeLabel         string     `json:"scope_label"`
	SourceScopeKey     string     `json:"source_scope_key,omitempty"`
	SourceScopeLevel   string     `json:"source_scope_level,omitempty"`
	SourceScopeLabel   string     `json:"source_scope_label,omitempty"`
	RepoID             uint       `json:"repo_id,omitempty"`
	RepoName           string     `json:"repo_name,omitempty"`
	RepoURL            string     `json:"repo_url,omitempty"`
	RepoHTTPURL        string     `json:"repo_http_url,omitempty"`
	ProjectID          string     `json:"project_id,omitempty"`
	DocRootPath        string     `json:"doc_root_path"`
	EffectiveRootPath  string     `json:"effective_root_path"`
	Branch             string     `json:"branch,omitempty"`
	EffectiveBranch    string     `json:"effective_branch,omitempty"`
	SyncMode           string     `json:"sync_mode,omitempty"`
	RepoRole           string     `json:"repo_role,omitempty"`
	AutoIndex          bool       `json:"auto_index"`
	LastSyncStatus     string     `json:"last_sync_status,omitempty"`
	LastSyncedCommit   string     `json:"last_synced_commit,omitempty"`
	LastSyncedAt       *time.Time `json:"last_synced_at,omitempty"`
	LastSyncError      string     `json:"last_sync_error,omitempty"`
	LastSyncedCount    int        `json:"last_synced_count"`
	AuthSource         string     `json:"auth_source"` // repo_override | platform_default | none
	WriteAuthReady     bool       `json:"write_auth_ready"`
	CanConfigure       bool       `json:"can_configure"`
	CanSync            bool       `json:"can_sync"`
	HasExplicitBinding bool       `json:"has_explicit_binding"`
}

// UpsertScopeDocRepoRequest 创建或更新作用域文档仓绑定请求。
type UpsertScopeDocRepoRequest struct {
	ScopeLevel    string `json:"scope_level"`
	ArchElementID *uint  `json:"arch_element_id"`
	RepoID        uint   `json:"repo_id"`
	DocRootPath   string `json:"doc_root_path"`
	Branch        string `json:"branch"`
	SyncMode      string `json:"sync_mode"`
	RepoRole      string `json:"repo_role"`
	AutoIndex     *bool  `json:"auto_index"`
}

// CandidateDocRepoVO 候选文档仓列表视图对象。
type CandidateDocRepoVO struct {
	ID            uint   `json:"id"`
	Name          string `json:"name"`
	ProjectID     string `json:"project_id"`
	URL           string `json:"url"`
	HTTPURL       string `json:"http_url"`
	Branch        string `json:"branch"`
	HasRepoAuth   bool   `json:"has_repo_auth"`
	AuthSource    string `json:"auth_source"` // repo_override | platform_default | none
	IsDocsOnly    bool   `json:"is_docs_only"`
	CanManageAuth bool   `json:"can_manage_auth"`
}

// RepoGitAuthVO 仓库级 CodeArts 写授权脱敏视图（绝不含明文 Token）。
type RepoGitAuthVO struct {
	ID                uint      `json:"id"`
	RepoID            uint      `json:"repo_id"`
	RepoName          string    `json:"repo_name"`
	ProjectID         string    `json:"project_id"`
	ProviderType      string    `json:"provider_type"`
	BaseURLOverride   string    `json:"base_url_override"`
	ProjectIDOverride string    `json:"project_id_override"`
	TokenMasked       string    `json:"token_masked"`
	HasToken          bool      `json:"has_token"`
	AuthNote          string    `json:"auth_note"`
	IsEnabled         bool      `json:"is_enabled"`
	UpdatedAt         time.Time `json:"updated_at"`
}

// GitAuthOverviewVO 平台默认 + 仓库级覆盖的写授权总览。
type GitAuthOverviewVO struct {
	PlatformConfigured  bool            `json:"platform_configured"`
	PlatformBaseURL     string          `json:"platform_base_url"`
	PlatformTokenMasked string          `json:"platform_token_masked"`
	HasPlatformToken    bool            `json:"has_platform_token"`
	RepoOverrides       []RepoGitAuthVO `json:"repo_overrides"`
}

// UpsertRepoGitAuthRequest 创建/更新仓库级 CodeArts 写授权请求。
type UpsertRepoGitAuthRequest struct {
	BaseURLOverride   string `json:"base_url_override"`
	ProjectIDOverride string `json:"project_id_override"`
	Token             string `json:"token"`
	ClearToken        bool   `json:"clear_token"`
	AuthNote          string `json:"auth_note"`
	IsEnabled         *bool  `json:"is_enabled"`
}

// GitAuthTestResultVO 连通性与写授权探测结果。
type GitAuthTestResultVO struct {
	RepoID       uint   `json:"repo_id"`
	Reachable    bool   `json:"reachable"`
	AuthSource   string `json:"auth_source"`
	BaseURL      string `json:"base_url"`
	ProjectID    string `json:"project_id"`
	ErrorMessage string `json:"error_message,omitempty"`
}

// DocRepoSkippedFileVO 同步时因格式、体积或安全门禁被跳过的文件信息。
type DocRepoSkippedFileVO struct {
	Path   string `json:"path"`
	Reason string `json:"reason"`
	Code   string `json:"code,omitempty"`
}

// DocRepoSyncResultVO 单向拉取同步文档仓结果。
type DocRepoSyncResultVO struct {
	ScopeKey       string                 `json:"scope_key"`
	SourceScopeKey string                 `json:"source_scope_key"`
	RepoID         uint                   `json:"repo_id"`
	RepoName       string                 `json:"repo_name"`
	Branch         string                 `json:"branch"`
	RootPath       string                 `json:"root_path"`
	CommitSHA      string                 `json:"commit_sha"`
	CreatedCount   int                    `json:"created_count"`
	UpdatedCount   int                    `json:"updated_count"`
	UnchangedCount int                    `json:"unchanged_count"`
	ArchivedCount  int                    `json:"archived_count"`
	SkippedFiles   []DocRepoSkippedFileVO `json:"skipped_files"`
	IndexedDocs    int                    `json:"indexed_docs"`
	IndexWarning   string                 `json:"index_warning,omitempty"`
	SyncedAt       time.Time              `json:"synced_at"`
}

// SubmitRefDocMRRequest 将 RefDoc Studio 精修内容一键提 MR 至对应文档仓。
type SubmitRefDocMRRequest struct {
	ContentMD      *string `json:"content_md"`
	TargetPath     string  `json:"target_path"`
	TargetBranch   string  `json:"target_branch"`
	CommitMessage  string  `json:"commit_message"`
	MRTitle        string  `json:"mr_title"`
	MRDescription  string  `json:"mr_description"`
	FileAction     string  `json:"file_action"` // auto | create | update
	RedactAndSave  bool    `json:"redact_and_save"`
	SaveLocalDraft bool    `json:"save_local_draft"`
}

// SubmitRefDocMRResultVO 一键提 MR 结果。
type SubmitRefDocMRResultVO struct {
	DocID        uint   `json:"doc_id"`
	RepoID       uint   `json:"repo_id"`
	RepoName     string `json:"repo_name"`
	SourceBranch string `json:"source_branch"`
	TargetBranch string `json:"target_branch"`
	TargetPath   string `json:"target_path"`
	CommitID     string `json:"commit_id"`
	MRIID        int64  `json:"mr_iid"`
	MRURL        string `json:"mr_url"`
	MRCreated    bool   `json:"mr_created"`
	AuthSource   string `json:"auth_source"`
	Redacted     bool   `json:"redacted"`
	LocalVersion int    `json:"local_version,omitempty"`
}

// DocRepoAuditSnapshot 文档仓绑定与凭据脱敏审计快照。
type DocRepoAuditSnapshot struct {
	ScopeKey     string `json:"scope_key,omitempty"`
	ScopeLevel   string `json:"scope_level,omitempty"`
	RepoID       uint   `json:"repo_id"`
	DocRootPath  string `json:"doc_root_path,omitempty"`
	Branch       string `json:"branch,omitempty"`
	SyncMode     string `json:"sync_mode,omitempty"`
	RepoRole     string `json:"repo_role,omitempty"`
	AutoIndex    bool   `json:"auto_index,omitempty"`
	TokenMasked  string `json:"token_masked,omitempty"`
	TokenChanged bool   `json:"token_changed,omitempty"`
	IsEnabled    bool   `json:"is_enabled,omitempty"`
	TargetPath   string `json:"target_path,omitempty"`
	MRURL        string `json:"mr_url,omitempty"`
	MRIID        int64  `json:"mr_iid,omitempty"`
	SourceBranch string `json:"source_branch,omitempty"`
	TargetBranch string `json:"target_branch,omitempty"`
	SyncedCount  int    `json:"synced_count,omitempty"`
	SyncedCommit string `json:"synced_commit,omitempty"`
}

// DocRepoService 编排多产品四级树作用域文档仓绑定、双轨 CodeArts 写凭据、Git 单向拉取同步与 RefDoc Studio 提 MR 闭环（ADR-12 Phase 1）。
type DocRepoService struct {
	docRepoStore      DocRepoBindingRepo
	refDocStore       ReferenceDocRepo
	refDocSvc         *RefDocService
	masterRepo        SharedMasterRepo
	rbacSvc           *RBACService
	gitSyncer         GitSyncer
	worktreeLocker    *RepoWorktreeLocker
	sandboxDir        string
	maxDocBytes       int64
	maxSyncFiles      int
	codeartsCfgGetter func() config.CodeArtsSection
	encKeyGetter      func() []byte
	providerFactory   DocRepoProviderFactory
	indexStore        *models.IndexStore
}

// NewDocRepoService 构造作用域文档仓与双轨凭据编排服务。
func NewDocRepoService(
	docRepoStore DocRepoBindingRepo,
	refDocStore ReferenceDocRepo,
	refDocSvc *RefDocService,
	masterRepo SharedMasterRepo,
	rbacSvc *RBACService,
	sandboxDir string,
) *DocRepoService {
	return &DocRepoService{
		docRepoStore:   docRepoStore,
		refDocStore:    refDocStore,
		refDocSvc:      refDocSvc,
		masterRepo:     masterRepo,
		rbacSvc:        rbacSvc,
		gitSyncer:      DefaultGitSyncer{},
		worktreeLocker: NewRepoWorktreeLocker(),
		sandboxDir:     strings.TrimSpace(sandboxDir),
		maxDocBytes:    refdoc.DefaultMaxDocBytes,
		maxSyncFiles:   defaultDocRepoMaxSyncFiles,
		codeartsCfgGetter: func() config.CodeArtsSection {
			return config.AppConfig.CodeArts
		},
		encKeyGetter: func() []byte {
			secret := config.AppConfig.CodeArts.EffectiveTokenEncryptionSecret(config.AppConfig.Auth.JWTSecret)
			return security.DeriveAES256Key(secret)
		},
		providerFactory: func(cfg gitprovider.CodeArtsConfig) (gitprovider.Provider, error) {
			return gitprovider.NewCodeArtsClient(cfg)
		},
	}
}

func (s *DocRepoService) WithGitSyncer(syncer GitSyncer) *DocRepoService {
	if syncer != nil {
		s.gitSyncer = syncer
	}
	return s
}

func (s *DocRepoService) WithWorktreeLocker(locker *RepoWorktreeLocker) *DocRepoService {
	if locker != nil {
		s.worktreeLocker = locker
	}
	return s
}

func (s *DocRepoService) WithCodeArtsConfigGetter(fn func() config.CodeArtsSection) *DocRepoService {
	if fn != nil {
		s.codeartsCfgGetter = fn
	}
	return s
}

func (s *DocRepoService) WithEncryptionKeyGetter(fn func() []byte) *DocRepoService {
	if fn != nil {
		s.encKeyGetter = fn
	}
	return s
}

func (s *DocRepoService) WithProviderFactory(fn DocRepoProviderFactory) *DocRepoService {
	if fn != nil {
		s.providerFactory = fn
	}
	return s
}

func (s *DocRepoService) WithIndexStore(store *models.IndexStore) *DocRepoService {
	s.indexStore = store
	return s
}

func (s *DocRepoService) WithMaxDocBytes(maxBytes int64) *DocRepoService {
	if maxBytes > 0 {
		s.maxDocBytes = maxBytes
	}
	return s
}

// WithMaxSyncFiles 设置单次文档仓同步允许处理的 Markdown 文件数量上限。
func (s *DocRepoService) WithMaxSyncFiles(limit int) *DocRepoService {
	if limit > 0 {
		s.maxSyncFiles = limit
	}
	return s
}

func (s *DocRepoService) effectiveMaxSyncFiles() int {
	if s.maxSyncFiles > 0 {
		return s.maxSyncFiles
	}
	return defaultDocRepoMaxSyncFiles
}

// ListScopeDocRepos 返回全部显式作用域文档仓绑定。
func (s *DocRepoService) ListScopeDocRepos(ctx context.Context, user *commonModels.User) ([]ScopeDocRepoBindingVO, error) {
	bindings, err := s.docRepoStore.ListScopeBindings(ctx)
	if err != nil {
		return nil, err
	}
	if len(bindings) == 0 {
		return []ScopeDocRepoBindingVO{}, nil
	}

	repoIDs := make([]uint, 0, len(bindings))
	for _, b := range bindings {
		repoIDs = append(repoIDs, b.RepoID)
	}
	repoMap, err := s.masterRepo.GetRepositoriesByIDs(ctx, repoIDs)
	if err != nil {
		return nil, err
	}
	authMap, _ := s.loadAuthMap(ctx)
	labels, _ := s.refDocSvc.buildScopeLabelResolver(ctx)

	out := make([]ScopeDocRepoBindingVO, 0, len(bindings))
	for _, b := range bindings {
		repo := repoMap[b.RepoID]
		effBranch := models.ResolveEffectiveBranch(repo.Branch, b.Branch)
		authSrc, _ := s.resolveAuthSource(repo, authMap[b.RepoID])
		canEdit, _ := s.checkDocRepoScopeWrite(ctx, user, b.ScopeLevel, b.ArchElementID)
		label := b.ScopeKey
		if labels != nil {
			label = labels.resolve(b.ScopeLevel, b.ArchElementID, nil, "")
		}
		out = append(out, ScopeDocRepoBindingVO{
			ID:               b.ID,
			ScopeKey:         b.ScopeKey,
			ScopeLevel:       b.ScopeLevel,
			ScopeLabel:       label,
			ArchElementID:    b.ArchElementID,
			RepoID:           b.RepoID,
			RepoName:         repo.Name,
			RepoURL:          repo.URL,
			RepoHTTPURL:      repo.HTTPURL,
			RepoProjectID:    repo.ProjectID,
			DocRootPath:      b.DocRootPath,
			Branch:           b.Branch,
			EffectiveBranch:  effBranch,
			SyncMode:         b.SyncMode,
			RepoRole:         b.RepoRole,
			AutoIndex:        b.AutoIndex,
			LastSyncStatus:   b.LastSyncStatus,
			LastSyncedCommit: b.LastSyncedCommit,
			LastSyncedAt:     b.LastSyncedAt,
			LastSyncError:    b.LastSyncError,
			LastSyncedCount:  b.LastSyncedCount,
			AuthSource:       authSrc,
			CanEdit:          canEdit,
			UpdatedAt:        b.UpdatedAt,
		})
	}
	return out, nil
}

// ListCandidateRepos 列出平台活跃仓库供文档仓绑定选择。
func (s *DocRepoService) ListCandidateRepos(ctx context.Context, user *commonModels.User, search string) ([]CandidateDocRepoVO, error) {
	repos, err := s.masterRepo.ListAllActiveRepositories(ctx, nil)
	if err != nil {
		return nil, err
	}
	authMap, _ := s.loadAuthMap(ctx)
	docsOnly, _ := s.docRepoStore.ListDocsOnlyRepoIDs(ctx)
	searchLower := strings.ToLower(strings.TrimSpace(search))

	out := make([]CandidateDocRepoVO, 0, len(repos))
	for _, r := range repos {
		if searchLower != "" {
			if !strings.Contains(strings.ToLower(r.Name), searchLower) &&
				!strings.Contains(strings.ToLower(r.URL), searchLower) &&
				!strings.Contains(strings.ToLower(r.ProjectID), searchLower) {
				continue
			}
		}
		auth := authMap[r.ID]
		hasRepoAuth := auth != nil && auth.IsEnabled && strings.TrimSpace(auth.TokenEnc) != ""
		authSrc, _ := s.resolveAuthSource(r, auth)
		canManageAuth, _ := s.checkRepoAuthWrite(ctx, user, r.ID)
		out = append(out, CandidateDocRepoVO{
			ID:            r.ID,
			Name:          r.Name,
			ProjectID:     r.ProjectID,
			URL:           r.URL,
			HTTPURL:       r.HTTPURL,
			Branch:        models.NormalizeRepoDefaultBranch(r.Branch),
			HasRepoAuth:   hasRepoAuth,
			AuthSource:    authSrc,
			IsDocsOnly:    docsOnly[r.ID],
			CanManageAuth: canManageAuth,
		})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].IsDocsOnly != out[j].IsDocsOnly {
			return out[i].IsDocsOnly
		}
		return strings.ToLower(out[i].Name) < strings.ToLower(out[j].Name)
	})
	return out, nil
}

// ResolveEffectiveDocRepo 按四级架构树解析指定作用域最终生效的文档仓（本节点优先，否则向上继承并拼接约定子目录）。
func (s *DocRepoService) ResolveEffectiveDocRepo(
	ctx context.Context,
	user *commonModels.User,
	scopeLevel string,
	archElementID *uint,
) (*EffectiveDocRepoVO, error) {
	normLevel := strings.ToLower(strings.TrimSpace(scopeLevel))
	if normLevel == "" {
		if archElementID != nil && *archElementID > 0 {
			elem, err := s.masterRepo.GetArchElement(ctx, *archElementID)
			if err != nil {
				return nil, err
			}
			normLevel = elem.Type
		} else {
			normLevel = models.RefDocScopeSystem
		}
	}

	if normLevel != models.RefDocScopeSystem && (archElementID == nil || *archElementID == 0) {
		return nil, fmt.Errorf("%w: 非 system 作用域必须指定 arch_element_id", ErrInvalidDocRepoParam)
	}

	allElems, err := s.masterRepo.ListAllArchElements(ctx)
	if err != nil {
		return nil, err
	}
	elemByID := make(map[uint]models.ArchitectureElement, len(allElems))
	for _, el := range allElems {
		elemByID[el.ID] = el
	}

	bindings, err := s.docRepoStore.ListScopeBindings(ctx)
	if err != nil {
		return nil, err
	}
	bindingByKey := make(map[string]models.ScopeDocRepoBinding, len(bindings))
	for _, b := range bindings {
		bindingByKey[b.ScopeKey] = b
	}

	targetScopeKey := "system"
	var targetElem *models.ArchitectureElement
	if normLevel != models.RefDocScopeSystem {
		el, ok := elemByID[*archElementID]
		if !ok {
			return nil, models.ErrNotFound
		}
		targetElem = &el
		normLevel = el.Type
		targetScopeKey = fmt.Sprintf("arch:%d", el.ID)
	}

	labels, _ := s.refDocSvc.buildScopeLabelResolver(ctx)
	targetLabel := "全系统"
	if labels != nil {
		targetLabel = labels.resolve(normLevel, archElementID, nil, "")
	}

	canConfigure, _ := s.checkDocRepoScopeWrite(ctx, user, normLevel, archElementID)
	_, hasExplicit := bindingByKey[targetScopeKey]

	vo := &EffectiveDocRepoVO{
		Configured:         false,
		ScopeKey:           targetScopeKey,
		ScopeLevel:         normLevel,
		ScopeLabel:         targetLabel,
		AuthSource:         "none",
		CanConfigure:       canConfigure && normLevel != models.RefDocScopeModule,
		HasExplicitBinding: hasExplicit,
	}

	// 按 本节点 -> 祖先链 -> system 顺序查找最近绑定
	var matched *models.ScopeDocRepoBinding
	var chainSegments []string // 自顶向下收集继承节点的默认子目录段
	if normLevel == models.RefDocScopeSystem {
		if b, ok := bindingByKey["system"]; ok {
			bc := b
			matched = &bc
		}
	} else if targetElem != nil {
		cur := targetElem
		visited := make(map[uint]bool)
		var walked []models.ArchitectureElement
		for cur != nil && len(walked) <= maxArchAncestorDepth {
			if visited[cur.ID] {
				break
			}
			visited[cur.ID] = true
			walked = append(walked, *cur)
			key := fmt.Sprintf("arch:%d", cur.ID)
			if b, ok := bindingByKey[key]; ok {
				bc := b
				matched = &bc
				break
			}
			if cur.ParentID == nil || *cur.ParentID == 0 {
				break
			}
			parent, ok := elemByID[*cur.ParentID]
			if !ok {
				break
			}
			cur = &parent
		}
		if matched == nil {
			if b, ok := bindingByKey["system"]; ok {
				bc := b
				matched = &bc
			}
		} else {
			// walked 最后一个元素是命中绑定的节点，其前面的元素（倒序）为需要拼接的默认目录段
			for i := len(walked) - 2; i >= 0; i-- {
				chainSegments = append(chainSegments, defaultScopeSubdirSegment(walked[i]))
			}
		}
		if matched != nil && matched.ScopeKey == "system" {
			// 若最终继承自 system，则 walked 全部元素按自顶向下拼接默认目录段
			chainSegments = chainSegments[:0]
			for i := len(walked) - 1; i >= 0; i-- {
				chainSegments = append(chainSegments, defaultScopeSubdirSegment(walked[i]))
			}
		}
	}

	if matched == nil {
		return vo, nil
	}

	repo, err := s.masterRepo.GetRepository(ctx, matched.RepoID)
	if err != nil {
		if errors.Is(err, models.ErrNotFound) {
			return vo, nil
		}
		return nil, err
	}
	auth, _ := s.docRepoStore.GetRepoGitAuth(ctx, repo.ID)
	if auth != nil && errors.Is(err, models.ErrNotFound) {
		auth = nil
	}

	effRoot := matched.DocRootPath
	isInherited := matched.ScopeKey != targetScopeKey
	if isInherited && len(chainSegments) > 0 {
		parts := make([]string, 0, len(chainSegments)+1)
		if strings.TrimSpace(matched.DocRootPath) != "" {
			parts = append(parts, strings.Trim(matched.DocRootPath, "/"))
		}
		for _, seg := range chainSegments {
			if seg != "" {
				parts = append(parts, seg)
			}
		}
		effRoot = strings.Join(parts, "/")
	}

	srcLabel := matched.ScopeKey
	if labels != nil {
		srcLabel = labels.resolve(matched.ScopeLevel, matched.ArchElementID, nil, "")
	}
	authSrc, writeReady := s.resolveAuthSource(*repo, auth)
	effBranch := models.ResolveEffectiveBranch(repo.Branch, matched.Branch)
	projectID := strings.TrimSpace(repo.ProjectID)
	if auth != nil && auth.IsEnabled && strings.TrimSpace(auth.ProjectIDOverride) != "" {
		projectID = strings.TrimSpace(auth.ProjectIDOverride)
	}

	vo.Configured = true
	vo.IsInherited = isInherited
	vo.SourceScopeKey = matched.ScopeKey
	vo.SourceScopeLevel = matched.ScopeLevel
	vo.SourceScopeLabel = srcLabel
	vo.RepoID = repo.ID
	vo.RepoName = repo.Name
	vo.RepoURL = repo.URL
	vo.RepoHTTPURL = repo.HTTPURL
	vo.ProjectID = projectID
	vo.DocRootPath = matched.DocRootPath
	vo.EffectiveRootPath = effRoot
	vo.Branch = matched.Branch
	vo.EffectiveBranch = effBranch
	vo.SyncMode = matched.SyncMode
	vo.RepoRole = matched.RepoRole
	vo.AutoIndex = matched.AutoIndex
	vo.LastSyncStatus = matched.LastSyncStatus
	vo.LastSyncedCommit = matched.LastSyncedCommit
	vo.LastSyncedAt = matched.LastSyncedAt
	vo.LastSyncError = matched.LastSyncError
	vo.LastSyncedCount = matched.LastSyncedCount
	vo.AuthSource = authSrc
	vo.WriteAuthReady = writeReady && projectID != ""
	vo.CanSync = canConfigure
	return vo, nil
}

// UpsertScopeDocRepo 创建或更新某作用域的显式文档仓绑定。
func (s *DocRepoService) UpsertScopeDocRepo(
	ctx context.Context,
	user *commonModels.User,
	req UpsertScopeDocRepoRequest,
) (*ScopeDocRepoBindingVO, *DocRepoAuditSnapshot, error) {
	level := strings.ToLower(strings.TrimSpace(req.ScopeLevel))
	if !models.IsValidDocRepoScopeLevel(level) {
		return nil, nil, fmt.Errorf("%w: scope_level 仅支持 system/product/subsystem/group", ErrInvalidDocRepoParam)
	}
	if req.RepoID == 0 {
		return nil, nil, fmt.Errorf("%w: 必须选择有效的目标 Git 仓库", ErrInvalidDocRepoParam)
	}

	scopeKey := "system"
	var archID *uint
	if level == models.RefDocScopeSystem {
		archID = nil
	} else {
		if req.ArchElementID == nil || *req.ArchElementID == 0 {
			return nil, nil, fmt.Errorf("%w: 非 system 作用域必须指定 arch_element_id", ErrInvalidDocRepoParam)
		}
		el, err := s.masterRepo.GetArchElement(ctx, *req.ArchElementID)
		if err != nil {
			return nil, nil, err
		}
		if !models.IsValidDocRepoScopeLevel(el.Type) {
			return nil, nil, fmt.Errorf("%w: 功能模块请直接关联业务代码仓，不支持单独绑定上位文档仓", ErrInvalidDocRepoParam)
		}
		level = el.Type
		idCopy := el.ID
		archID = &idCopy
		scopeKey = fmt.Sprintf("arch:%d", el.ID)
	}

	allowed, err := s.checkDocRepoScopeWrite(ctx, user, level, archID)
	if err != nil {
		return nil, nil, err
	}
	if !allowed {
		return nil, nil, ErrDocRepoForbidden
	}

	normRoot, err := normalizeOptionalRelPath(req.DocRootPath)
	if err != nil {
		return nil, nil, fmt.Errorf("%w: doc_root_path 非法 (%v)", ErrInvalidDocRepoParam, err)
	}

	syncMode := strings.ToLower(strings.TrimSpace(req.SyncMode))
	if syncMode == "" {
		syncMode = models.DocRepoSyncModeGitSSOT
	}
	if !models.IsValidDocRepoSyncMode(syncMode) {
		return nil, nil, fmt.Errorf("%w: sync_mode 仅支持 git_ssot 或 platform_mr", ErrInvalidDocRepoParam)
	}

	repoRole := strings.ToLower(strings.TrimSpace(req.RepoRole))
	if repoRole == "" {
		repoRole = models.DocRepoRoleDocsOnly
	}
	if !models.IsValidDocRepoRole(repoRole) {
		return nil, nil, fmt.Errorf("%w: repo_role 仅支持 docs_only 或 mixed", ErrInvalidDocRepoParam)
	}

	repo, err := s.masterRepo.GetRepository(ctx, req.RepoID)
	if err != nil {
		return nil, nil, err
	}

	autoIndex := true
	if req.AutoIndex != nil {
		autoIndex = *req.AutoIndex
	}
	var updatedBy *uint
	if user != nil {
		id := user.ID
		updatedBy = &id
	}

	model := &models.ScopeDocRepoBinding{
		ScopeKey:       scopeKey,
		ScopeLevel:     level,
		ArchElementID:  archID,
		RepoID:         repo.ID,
		DocRootPath:    normRoot,
		Branch:         strings.TrimSpace(req.Branch),
		SyncMode:       syncMode,
		RepoRole:       repoRole,
		AutoIndex:      autoIndex,
		LastSyncStatus: models.DocRepoSyncStatusNever,
		UpdatedBy:      updatedBy,
	}
	if err := s.docRepoStore.UpsertScopeBinding(ctx, model); err != nil {
		return nil, nil, err
	}
	saved, err := s.docRepoStore.GetScopeBinding(ctx, scopeKey)
	if err != nil {
		return nil, nil, err
	}
	auth, _ := s.docRepoStore.GetRepoGitAuth(ctx, repo.ID)
	authSrc, _ := s.resolveAuthSource(*repo, auth)
	labels, _ := s.refDocSvc.buildScopeLabelResolver(ctx)
	label := scopeKey
	if labels != nil {
		label = labels.resolve(saved.ScopeLevel, saved.ArchElementID, nil, "")
	}

	vo := &ScopeDocRepoBindingVO{
		ID:               saved.ID,
		ScopeKey:         saved.ScopeKey,
		ScopeLevel:       saved.ScopeLevel,
		ScopeLabel:       label,
		ArchElementID:    saved.ArchElementID,
		RepoID:           saved.RepoID,
		RepoName:         repo.Name,
		RepoURL:          repo.URL,
		RepoHTTPURL:      repo.HTTPURL,
		RepoProjectID:    repo.ProjectID,
		DocRootPath:      saved.DocRootPath,
		Branch:           saved.Branch,
		EffectiveBranch:  models.ResolveEffectiveBranch(repo.Branch, saved.Branch),
		SyncMode:         saved.SyncMode,
		RepoRole:         saved.RepoRole,
		AutoIndex:        saved.AutoIndex,
		LastSyncStatus:   saved.LastSyncStatus,
		LastSyncedCommit: saved.LastSyncedCommit,
		LastSyncedAt:     saved.LastSyncedAt,
		LastSyncError:    saved.LastSyncError,
		LastSyncedCount:  saved.LastSyncedCount,
		AuthSource:       authSrc,
		CanEdit:          true,
		UpdatedAt:        saved.UpdatedAt,
	}
	snap := &DocRepoAuditSnapshot{
		ScopeKey:    saved.ScopeKey,
		ScopeLevel:  saved.ScopeLevel,
		RepoID:      saved.RepoID,
		DocRootPath: saved.DocRootPath,
		Branch:      saved.Branch,
		SyncMode:    saved.SyncMode,
		RepoRole:    saved.RepoRole,
		AutoIndex:   saved.AutoIndex,
	}
	return vo, snap, nil
}

// DeleteScopeDocRepo 删除某作用域的显式文档仓绑定（删除后自动回退继承上级节点）。
func (s *DocRepoService) DeleteScopeDocRepo(
	ctx context.Context,
	user *commonModels.User,
	scopeLevel string,
	archElementID *uint,
) (*DocRepoAuditSnapshot, error) {
	scopeKey, normLevel, resolvedID, err := s.normalizeDocRepoScopeKey(ctx, scopeLevel, archElementID)
	if err != nil {
		return nil, err
	}
	allowed, err := s.checkDocRepoScopeWrite(ctx, user, normLevel, resolvedID)
	if err != nil {
		return nil, err
	}
	if !allowed {
		return nil, ErrDocRepoForbidden
	}
	existing, err := s.docRepoStore.GetScopeBinding(ctx, scopeKey)
	if err != nil {
		return nil, err
	}
	if err := s.docRepoStore.DeleteScopeBinding(ctx, scopeKey); err != nil {
		return nil, err
	}
	return &DocRepoAuditSnapshot{
		ScopeKey:    existing.ScopeKey,
		ScopeLevel:  existing.ScopeLevel,
		RepoID:      existing.RepoID,
		DocRootPath: existing.DocRootPath,
		Branch:      existing.Branch,
		SyncMode:    existing.SyncMode,
		RepoRole:    existing.RepoRole,
	}, nil
}

// GetGitAuthOverview 返回平台默认 CodeArts 配置状态与当前用户有权查看的仓库级授权列表（全脱敏）。
func (s *DocRepoService) GetGitAuthOverview(ctx context.Context, user *commonModels.User) (*GitAuthOverviewVO, error) {
	cfg := s.codeartsCfgGetter()
	platformTok := strings.TrimSpace(cfg.Token)
	platformBase := strings.TrimSpace(cfg.BaseURL)

	auths, err := s.docRepoStore.ListRepoGitAuths(ctx)
	if err != nil {
		return nil, err
	}
	repoIDs := make([]uint, 0, len(auths))
	for _, a := range auths {
		repoIDs = append(repoIDs, a.RepoID)
	}
	repoMap, err := s.masterRepo.GetRepositoriesByIDs(ctx, repoIDs)
	if err != nil {
		return nil, err
	}

	items := make([]RepoGitAuthVO, 0, len(auths))
	for _, a := range auths {
		allowed, _ := s.checkRepoAuthWrite(ctx, user, a.RepoID)
		if !allowed {
			continue
		}
		repo := repoMap[a.RepoID]
		items = append(items, RepoGitAuthVO{
			ID:                a.ID,
			RepoID:            a.RepoID,
			RepoName:          repo.Name,
			ProjectID:         repo.ProjectID,
			ProviderType:      a.ProviderType,
			BaseURLOverride:   a.BaseURLOverride,
			ProjectIDOverride: a.ProjectIDOverride,
			TokenMasked:       a.TokenMasked,
			HasToken:          strings.TrimSpace(a.TokenEnc) != "",
			AuthNote:          a.AuthNote,
			IsEnabled:         a.IsEnabled,
			UpdatedAt:         a.UpdatedAt,
		})
	}

	return &GitAuthOverviewVO{
		PlatformConfigured:  platformBase != "" && platformTok != "",
		PlatformBaseURL:     platformBase,
		PlatformTokenMasked: security.MaskAPIKey(platformTok),
		HasPlatformToken:    platformTok != "",
		RepoOverrides:       items,
	}, nil
}

// UpsertRepoGitAuth 创建或更新仓库级独立 CodeArts 写授权（Token 使用 AES-256-GCM 密文落库）。
func (s *DocRepoService) UpsertRepoGitAuth(
	ctx context.Context,
	user *commonModels.User,
	repoID uint,
	req UpsertRepoGitAuthRequest,
) (*RepoGitAuthVO, *DocRepoAuditSnapshot, error) {
	if repoID == 0 {
		return nil, nil, fmt.Errorf("%w: repo_id 非法", ErrInvalidDocRepoParam)
	}
	allowed, err := s.checkRepoAuthWrite(ctx, user, repoID)
	if err != nil {
		return nil, nil, err
	}
	if !allowed {
		return nil, nil, ErrDocRepoForbidden
	}
	repo, err := s.masterRepo.GetRepository(ctx, repoID)
	if err != nil {
		return nil, nil, err
	}

	existing, err := s.docRepoStore.GetRepoGitAuth(ctx, repoID)
	if err != nil && !errors.Is(err, models.ErrNotFound) {
		return nil, nil, err
	}

	tokenEnc := ""
	tokenMasked := ""
	tokenChanged := false
	if existing != nil {
		tokenEnc = existing.TokenEnc
		tokenMasked = existing.TokenMasked
	}
	if req.ClearToken {
		tokenEnc = ""
		tokenMasked = ""
		tokenChanged = true
	} else if rawTok := strings.TrimSpace(req.Token); rawTok != "" {
		enc, encErr := security.EncryptAESGCM(rawTok, s.encKeyGetter())
		if encErr != nil {
			return nil, nil, fmt.Errorf("加密仓库授权令牌失败: %w", encErr)
		}
		tokenEnc = enc
		tokenMasked = security.MaskAPIKey(rawTok)
		tokenChanged = true
	}

	isEnabled := true
	if req.IsEnabled != nil {
		isEnabled = *req.IsEnabled
	}
	var updatedBy *uint
	if user != nil {
		id := user.ID
		updatedBy = &id
	}

	row := &models.RepoGitAuth{
		RepoID:            repoID,
		ProviderType:      models.GitProviderCodeArts,
		BaseURLOverride:   strings.TrimSpace(req.BaseURLOverride),
		ProjectIDOverride: strings.TrimSpace(req.ProjectIDOverride),
		TokenEnc:          tokenEnc,
		TokenMasked:       tokenMasked,
		AuthNote:          strings.TrimSpace(req.AuthNote),
		IsEnabled:         isEnabled,
		UpdatedBy:         updatedBy,
	}
	if err := s.docRepoStore.UpsertRepoGitAuth(ctx, row); err != nil {
		return nil, nil, err
	}
	saved, err := s.docRepoStore.GetRepoGitAuth(ctx, repoID)
	if err != nil {
		return nil, nil, err
	}

	vo := &RepoGitAuthVO{
		ID:                saved.ID,
		RepoID:            saved.RepoID,
		RepoName:          repo.Name,
		ProjectID:         repo.ProjectID,
		ProviderType:      saved.ProviderType,
		BaseURLOverride:   saved.BaseURLOverride,
		ProjectIDOverride: saved.ProjectIDOverride,
		TokenMasked:       saved.TokenMasked,
		HasToken:          strings.TrimSpace(saved.TokenEnc) != "",
		AuthNote:          saved.AuthNote,
		IsEnabled:         saved.IsEnabled,
		UpdatedAt:         saved.UpdatedAt,
	}
	snap := &DocRepoAuditSnapshot{
		RepoID:       saved.RepoID,
		TokenMasked:  saved.TokenMasked,
		TokenChanged: tokenChanged,
		IsEnabled:    saved.IsEnabled,
	}
	return vo, snap, nil
}

// DeleteRepoGitAuth 移除仓库级独立授权（回退使用平台统一 CodeArts Token）。
func (s *DocRepoService) DeleteRepoGitAuth(ctx context.Context, user *commonModels.User, repoID uint) (*DocRepoAuditSnapshot, error) {
	allowed, err := s.checkRepoAuthWrite(ctx, user, repoID)
	if err != nil {
		return nil, err
	}
	if !allowed {
		return nil, ErrDocRepoForbidden
	}
	existing, err := s.docRepoStore.GetRepoGitAuth(ctx, repoID)
	if err != nil {
		return nil, err
	}
	if err := s.docRepoStore.DeleteRepoGitAuth(ctx, repoID); err != nil {
		return nil, err
	}
	return &DocRepoAuditSnapshot{
		RepoID:      existing.RepoID,
		TokenMasked: existing.TokenMasked,
		IsEnabled:   false,
	}, nil
}

// ResolveCodeArtsClient 按“仓库独立启用授权 > 平台统一默认配置”双轨规则解析 CodeArts 客户端。
func (s *DocRepoService) ResolveCodeArtsClient(ctx context.Context, repo *commonModels.Repository) (gitprovider.Provider, string, string, string, error) {
	if repo == nil {
		return nil, "", "", "", models.ErrNotFound
	}
	platformCfg := s.codeartsCfgGetter()
	baseURL := strings.TrimSpace(platformCfg.BaseURL)
	token := strings.TrimSpace(platformCfg.Token)
	projectID := strings.TrimSpace(repo.ProjectID)
	authSource := "none"
	if token != "" && baseURL != "" {
		authSource = "platform_default"
	}

	repoAuth, err := s.docRepoStore.GetRepoGitAuth(ctx, repo.ID)
	if err != nil && !errors.Is(err, models.ErrNotFound) {
		return nil, "", "", "", err
	}
	if repoAuth != nil && repoAuth.IsEnabled {
		if b := strings.TrimSpace(repoAuth.BaseURLOverride); b != "" {
			baseURL = b
		}
		if p := strings.TrimSpace(repoAuth.ProjectIDOverride); p != "" {
			projectID = p
		}
		if strings.TrimSpace(repoAuth.TokenEnc) != "" {
			dec, decErr := security.DecryptAESGCM(repoAuth.TokenEnc, s.encKeyGetter())
			if decErr != nil {
				return nil, "", "", "", fmt.Errorf("解密仓库 #%d 的 Git 授权令牌失败，请重新配置: %w", repo.ID, decErr)
			}
			token = strings.TrimSpace(dec)
			authSource = "repo_override"
		}
	}

	if baseURL == "" || token == "" {
		return nil, authSource, baseURL, projectID, fmt.Errorf("%w: 请先在服务端配置 CODEARTS_BASE_URL/CODEARTS_TOKEN，或在运维页为仓库 %q 绑定独立授权", models.ErrGitAuthNotConfigured, repo.Name)
	}
	if projectID == "" {
		return nil, authSource, baseURL, projectID, fmt.Errorf("%w: 仓库 %q 缺少 CodeArts project_id，请在仓库台账或独立授权中填写 project_id_override", models.ErrGitAuthNotConfigured, repo.Name)
	}

	timeout := time.Duration(platformCfg.TimeoutSeconds) * time.Second
	if timeout <= 0 {
		timeout = 30 * time.Second
	}
	provider, err := s.providerFactory(gitprovider.CodeArtsConfig{
		BaseURL: baseURL,
		Token:   token,
		Timeout: timeout,
	})
	if err != nil {
		return nil, authSource, baseURL, projectID, err
	}
	return provider, authSource, baseURL, projectID, nil
}

// TestRepoGitAuth 验证仓库当前生效 CodeArts 凭据的连通性与读权限。
func (s *DocRepoService) TestRepoGitAuth(ctx context.Context, user *commonModels.User, repoID uint) (*GitAuthTestResultVO, error) {
	allowed, err := s.checkRepoAuthWrite(ctx, user, repoID)
	if err != nil {
		return nil, err
	}
	if !allowed {
		return nil, ErrDocRepoForbidden
	}
	repo, err := s.masterRepo.GetRepository(ctx, repoID)
	if err != nil {
		return nil, err
	}
	provider, authSrc, baseURL, projectID, err := s.ResolveCodeArtsClient(ctx, repo)
	if err != nil {
		return &GitAuthTestResultVO{
			RepoID:       repo.ID,
			Reachable:    false,
			AuthSource:   authSrc,
			BaseURL:      baseURL,
			ProjectID:    projectID,
			ErrorMessage: err.Error(),
		}, nil
	}
	_, callErr := provider.ListOpenMergeRequests(ctx, projectID, "", "")
	if callErr != nil {
		msg := callErr.Error()
		if gitprovider.IsAuthDenied(callErr) {
			msg = "鉴权被拒绝（401/403 或 CH.00401008）：请确认 Token 有效且对该仓库具备写权限"
		}
		return &GitAuthTestResultVO{
			RepoID:       repo.ID,
			Reachable:    false,
			AuthSource:   authSrc,
			BaseURL:      baseURL,
			ProjectID:    projectID,
			ErrorMessage: msg,
		}, nil
	}
	return &GitAuthTestResultVO{
		RepoID:     repo.ID,
		Reachable:  true,
		AuthSource: authSrc,
		BaseURL:    baseURL,
		ProjectID:  projectID,
	}, nil
}

// SyncScopeDocRepo 单向拉取指定作用域绑定（或继承）的 Git 文档仓 Markdown 到 ReferenceDoc（origin=git_synced），并可选触发 ADR-13 索引。
func (s *DocRepoService) SyncScopeDocRepo(
	ctx context.Context,
	user *commonModels.User,
	scopeLevel string,
	archElementID *uint,
) (*DocRepoSyncResultVO, *DocRepoAuditSnapshot, error) {
	scopeKey, normLevel, resolvedID, err := s.normalizeDocRepoScopeKey(ctx, scopeLevel, archElementID)
	if err != nil {
		return nil, nil, err
	}
	allowed, err := s.checkDocRepoScopeWrite(ctx, user, normLevel, resolvedID)
	if err != nil {
		return nil, nil, err
	}
	if !allowed {
		return nil, nil, ErrDocRepoForbidden
	}

	eff, err := s.ResolveEffectiveDocRepo(ctx, user, normLevel, resolvedID)
	if err != nil {
		return nil, nil, err
	}
	if !eff.Configured {
		return nil, nil, models.ErrDocRepoNotConfigured
	}
	repo, err := s.masterRepo.GetRepository(ctx, eff.RepoID)
	if err != nil {
		return nil, nil, err
	}

	now := time.Now()
	commitSHA, syncRes, err := s.pullAndSyncMarkdownDocs(ctx, user, scopeKey, normLevel, resolvedID, eff, repo, now)
	if eff.HasExplicitBinding {
		status := models.DocRepoSyncStatusSuccess
		errMsg := ""
		totalActive := 0
		if syncRes != nil {
			totalActive = syncRes.CreatedCount + syncRes.UpdatedCount + syncRes.UnchangedCount
		}
		if err != nil {
			status = models.DocRepoSyncStatusFailed
			errMsg = err.Error()
		}
		_ = s.docRepoStore.UpdateSyncStatus(ctx, scopeKey, status, commitSHA, totalActive, errMsg, &now)
	}
	if err != nil {
		return nil, nil, err
	}

	snap := &DocRepoAuditSnapshot{
		ScopeKey:     scopeKey,
		ScopeLevel:   normLevel,
		RepoID:       repo.ID,
		DocRootPath:  eff.EffectiveRootPath,
		Branch:       eff.EffectiveBranch,
		SyncedCount:  syncRes.CreatedCount + syncRes.UpdatedCount + syncRes.UnchangedCount,
		SyncedCommit: commitSHA,
	}
	return syncRes, snap, nil
}

func (s *DocRepoService) pullAndSyncMarkdownDocs(
	ctx context.Context,
	user *commonModels.User,
	scopeKey, scopeLevel string,
	archElementID *uint,
	eff *EffectiveDocRepoVO,
	repo *commonModels.Repository,
	now time.Time,
) (string, *DocRepoSyncResultVO, error) {
	rw := s.worktreeLocker.Get(repo.ID)
	rw.Lock()
	defer rw.Unlock()

	if s.sandboxDir != "" {
		if err := os.MkdirAll(s.sandboxDir, 0o750); err != nil {
			return "", nil, fmt.Errorf("初始化沙箱根目录失败: %w", err)
		}
	}
	localDir, err := sandbox.SafeJoin(s.sandboxDir, fmt.Sprintf("repo_%d", repo.ID))
	if err != nil {
		return "", nil, err
	}
	syncOut, err := s.gitSyncer.Sync(ctx, gitsync.SyncOptions{
		RepoURL:   repo.URL,
		Branch:    eff.EffectiveBranch,
		LocalPath: localDir,
		CodesRoot: s.sandboxDir,
	})
	if err != nil {
		return "", nil, fmt.Errorf("拉取文档仓 %q 分支 %q 失败: %w", repo.Name, eff.EffectiveBranch, err)
	}
	commitSHA := ""
	if syncOut != nil {
		commitSHA = strings.TrimSpace(syncOut.CommitSHA)
	}

	scanRoot := localDir
	if strings.TrimSpace(eff.EffectiveRootPath) != "" {
		scanRoot, err = sandbox.SafeJoin(localDir, eff.EffectiveRootPath)
		if err != nil {
			return commitSHA, nil, err
		}
	}
	info, statErr := os.Stat(scanRoot)
	if statErr != nil || !info.IsDir() {
		return commitSHA, nil, fmt.Errorf("文档仓 %q 中未找到目录 %q（分支 %s）", repo.Name, eff.EffectiveRootPath, eff.EffectiveBranch)
	}

	result := &DocRepoSyncResultVO{
		ScopeKey:       scopeKey,
		SourceScopeKey: eff.SourceScopeKey,
		RepoID:         repo.ID,
		RepoName:       repo.Name,
		Branch:         eff.EffectiveBranch,
		RootPath:       eff.EffectiveRootPath,
		CommitSHA:      commitSHA,
		SkippedFiles:   []DocRepoSkippedFileVO{},
		SyncedAt:       now,
	}

	type scannedFile struct {
		relPath string
		absPath string
	}
	var mdFiles []scannedFile
	walkErr := filepath.WalkDir(scanRoot, func(path string, d fs.DirEntry, wErr error) error {
		if wErr != nil {
			return wErr
		}
		if d.IsDir() {
			name := d.Name()
			if name == ".git" || name == "node_modules" || name == "vendor" {
				return filepath.SkipDir
			}
			return nil
		}
		ext := strings.ToLower(filepath.Ext(d.Name()))
		if ext != ".md" && ext != ".markdown" {
			return nil
		}
		relToRepo, rErr := filepath.Rel(localDir, path)
		if rErr != nil {
			return rErr
		}
		mdFiles = append(mdFiles, scannedFile{
			relPath: filepath.ToSlash(relToRepo),
			absPath: path,
		})
		return nil
	})
	if walkErr != nil {
		return commitSHA, nil, fmt.Errorf("扫描文档仓目录失败: %w", walkErr)
	}
	sort.Slice(mdFiles, func(i, j int) bool { return mdFiles[i].relPath < mdFiles[j].relPath })
	maxFiles := s.effectiveMaxSyncFiles()
	if len(mdFiles) > maxFiles {
		result.SkippedFiles = append(result.SkippedFiles, DocRepoSkippedFileVO{
			Path:   eff.EffectiveRootPath,
			Reason: fmt.Sprintf("目录内 Markdown 数量 %d 超出单次同步上限 %d，仅处理前 %d 篇", len(mdFiles), maxFiles, maxFiles),
			Code:   "SYNC_LIMIT_REACHED",
		})
		mdFiles = mdFiles[:maxFiles]
	}

	var operatorID uint
	if user != nil {
		operatorID = user.ID
	}

	seenPaths := make(map[string]bool, len(mdFiles))
	for _, f := range mdFiles {
		seenPaths[f.relPath] = true
		raw, rErr := os.ReadFile(f.absPath)
		if rErr != nil {
			result.SkippedFiles = append(result.SkippedFiles, DocRepoSkippedFileVO{Path: f.relPath, Reason: rErr.Error(), Code: "READ_ERROR"})
			continue
		}
		if !utf8.Valid(raw) {
			result.SkippedFiles = append(result.SkippedFiles, DocRepoSkippedFileVO{Path: f.relPath, Reason: "非合法 UTF-8 文本", Code: "INVALID_UTF8"})
			continue
		}
		content := string(raw)
		docKind := models.RefDocKindArchDesign
		title := deriveDocTitleFromPath(f.relPath)
		if fm, body, hasFM, fmErr := frontmatter.Parse(content); fmErr == nil && hasFM && fm != nil {
			if t := strings.TrimSpace(fm.Title); t != "" {
				title = t
			} else if h1 := extractFirstH1Title(body); h1 != "" {
				title = h1
			}
			if mapped := mapFrontmatterDocKind(fm.DocKind); mapped != "" {
				docKind = mapped
			}
		} else if h1 := extractFirstH1Title(content); h1 != "" {
			title = h1
		}

		parsed, gateFail, pErr := refdoc.ValidateAndParse(content, s.maxDocBytes, false, docKind, nil)
		if gateFail != nil {
			result.SkippedFiles = append(result.SkippedFiles, DocRepoSkippedFileVO{
				Path:   f.relPath,
				Reason: gateFail.Message,
				Code:   gateFail.Code,
			})
			continue
		}
		if pErr != nil {
			result.SkippedFiles = append(result.SkippedFiles, DocRepoSkippedFileVO{Path: f.relPath, Reason: pErr.Error(), Code: "PARSE_ERROR"})
			continue
		}

		tocJSON, _ := json.Marshal(parsed.TOC)
		termsJSON, _ := json.Marshal(parsed.DeclaredTerms)
		summaryMD := refdoc.BuildFallbackSummary(parsed.Markdown, parsed.TOC, 280)

		existing, findErr := s.refDocStore.FindByGitSource(ctx, repo.ID, f.relPath)
		if findErr != nil && !errors.Is(findErr, models.ErrNotFound) {
			return commitSHA, nil, findErr
		}

		if existing == nil {
			repoIDCopy := repo.ID
			syncTime := now
			doc := &models.ReferenceDoc{
				Title:              truncateRunes(title, 200),
				DocKind:            docKind,
				Description:        fmt.Sprintf("自 %s (%s) 同步：%s", repo.Name, eff.EffectiveBranch, f.relPath),
				Visibility:         models.RefDocVisibilityPublic,
				OwnerScopeKey:      scopeKey,
				OwnerScopeLevel:    scopeLevel,
				OwnerArchElementID: archElementID,
				SummaryMD:          summaryMD,
				SummarySource:      models.RefDocSummarySourceFallback,
				SummaryStatus:      models.RefDocSummaryStatusReady,
				SummaryForVersion:  1,
				TOCJSON:            datatypes.JSON(tocJSON),
				DeclaredTerms:      datatypes.JSON(termsJSON),
				CurrentVersion:     1,
				ContentSHA256:      parsed.ContentSHA256,
				ByteSize:           parsed.ByteSize,
				RuneCount:          parsed.RuneCount,
				EstimatedTokens:    parsed.EstimatedTokens,
				LineCount:          parsed.LineCount,
				Status:             models.RefDocStatusActive,
				Origin:             models.RefDocOriginGitSynced,
				SourceRepoID:       &repoIDCopy,
				SourceRef:          eff.EffectiveBranch,
				SourcePath:         f.relPath,
				SourceCommitSHA:    commitSHA,
				LastSyncedAt:       &syncTime,
				CreatedBy:          operatorID,
				UpdatedBy:          operatorID,
			}
			home := &models.ReferenceDocBinding{
				ScopeKey:          scopeKey,
				ScopeLevel:        scopeLevel,
				ArchElementID:     archElementID,
				InheritToChildren: true,
				DocTypeSlugsJSON:  datatypes.JSON("[]"),
				CreatedBy:         operatorID,
			}
			if err := s.refDocStore.CreateWithHomeBinding(ctx, doc, home); err != nil {
				return commitSHA, nil, err
			}
			relFile, _, wErr := s.refDocSvc.writeVersionFileAtomic(doc.ID, 1, parsed.Markdown)
			if wErr != nil {
				_ = s.refDocStore.PurgeDoc(ctx, doc.ID)
				return commitSHA, nil, wErr
			}
			_, _ = s.refDocStore.UpdateDocWithVersion(ctx, doc.ID, 1, map[string]any{
				"storage_rel_path": relFile,
			})
			result.CreatedCount++
			continue
		}

		// 已存在记录：判断正文哈希是否变更
		if existing.ContentSHA256 == parsed.ContentSHA256 {
			updates := map[string]any{
				"source_ref":        eff.EffectiveBranch,
				"source_commit_sha": commitSHA,
				"last_synced_at":    now,
				"status":            models.RefDocStatusActive,
			}
			if existing.OwnerScopeKey != scopeKey {
				updates["owner_scope_key"] = scopeKey
				updates["owner_scope_level"] = scopeLevel
				updates["owner_arch_element_id"] = archElementID
			}
			if _, uErr := s.refDocStore.UpdateDocWithVersion(ctx, existing.ID, existing.CurrentVersion, updates); uErr != nil {
				return commitSHA, nil, uErr
			}
			result.UnchangedCount++
			continue
		}

		nextVer := existing.CurrentVersion + 1
		relFile, absFile, wErr := s.refDocSvc.writeVersionFileAtomic(existing.ID, nextVer, parsed.Markdown)
		if wErr != nil {
			return commitSHA, nil, wErr
		}
		updates := map[string]any{
			"title":             truncateRunes(title, 200),
			"doc_kind":          docKind,
			"current_version":   nextVer,
			"storage_rel_path":  relFile,
			"content_sha256":    parsed.ContentSHA256,
			"byte_size":         parsed.ByteSize,
			"rune_count":        parsed.RuneCount,
			"estimated_tokens":  parsed.EstimatedTokens,
			"line_count":        parsed.LineCount,
			"toc_json":          datatypes.JSON(tocJSON),
			"declared_terms":    datatypes.JSON(termsJSON),
			"status":            models.RefDocStatusActive,
			"origin":            models.RefDocOriginGitSynced,
			"source_ref":        eff.EffectiveBranch,
			"source_commit_sha": commitSHA,
			"last_synced_at":    now,
			"updated_by":        operatorID,
		}
		if existing.SummarySource != models.RefDocSummarySourceManual {
			updates["summary_md"] = summaryMD
			updates["summary_source"] = models.RefDocSummarySourceFallback
			updates["summary_status"] = models.RefDocSummaryStatusReady
			updates["summary_for_version"] = nextVer
		}
		if _, uErr := s.refDocStore.UpdateDocWithVersion(ctx, existing.ID, existing.CurrentVersion, updates); uErr != nil {
			_ = os.Remove(absFile)
			return commitSHA, nil, uErr
		}
		result.UpdatedCount++
	}

	// 将本作用域下此前由此仓同步、但在本轮目录扫描中已消失的 git_synced 文档标记为 archived
	prevSynced, err := s.refDocStore.ListGitSyncedByScope(ctx, scopeKey, repo.ID)
	if err == nil {
		for _, prev := range prevSynced {
			if prev.Status == models.RefDocStatusArchived || seenPaths[prev.SourcePath] {
				continue
			}
			// 仅归档当前有效根路径前缀内的消失文档，避免影响同仓其他目录
			if eff.EffectiveRootPath != "" && !strings.HasPrefix(prev.SourcePath, strings.Trim(eff.EffectiveRootPath, "/")+"/") {
				continue
			}
			if _, aErr := s.refDocStore.UpdateDocWithVersion(ctx, prev.ID, prev.CurrentVersion, map[string]any{
				"status":     models.RefDocStatusArchived,
				"updated_by": operatorID,
			}); aErr == nil {
				result.ArchivedCount++
			}
		}
	}

	// 可选联动 ADR-13 索引层（失败仅告警，不阻断主流程）
	if eff.AutoIndex && s.indexStore != nil && commitSHA != "" {
		idxSnap, idxErr := indexer.ExtractRepo(ctx, localDir, indexer.ExtractOptions{
			RepoSlug:     repo.Name,
			CommitSHA:    commitSHA,
			MaxFileBytes: s.maxDocBytes,
		})
		if idxErr != nil {
			log.Printf("[DocRepoService] 文档检索索引自动抽取失败 (repo=%s): %v", repo.Name, idxErr)
			result.IndexWarning = "自动抽取索引失败：" + idxErr.Error()
		} else {
			docs, chunks, nodes, edges := convertIndexSnapshotToModels(idxSnap)
			if repErr := s.indexStore.ReplaceRepoSnapshot(ctx, repo.Name, commitSHA, docs, chunks, nodes, edges); repErr != nil {
				log.Printf("[DocRepoService] 文档检索索引入库失败 (repo=%s): %v", repo.Name, repErr)
				result.IndexWarning = "索引写入失败：" + repErr.Error()
			} else {
				result.IndexedDocs = len(docs)
			}
		}
	}

	return commitSHA, result, nil
}

// SubmitRefDocMR 将 RefDoc Studio 精修后的 Markdown 一键提交 MR 至对应文档仓。
func (s *DocRepoService) SubmitRefDocMR(
	ctx context.Context,
	user *commonModels.User,
	docID uint,
	req SubmitRefDocMRRequest,
) (*SubmitRefDocMRResultVO, *DocRepoAuditSnapshot, error) {
	doc, err := s.refDocStore.GetByID(ctx, docID)
	if err != nil {
		return nil, nil, err
	}
	allowed, err := s.refDocSvc.checkDocOwnerWritePermission(ctx, user, doc)
	if err != nil {
		return nil, nil, err
	}
	if !allowed {
		return nil, nil, ErrRefDocForbidden
	}

	rawContent := ""
	if req.ContentMD != nil {
		rawContent = *req.ContentMD
	} else {
		rawContent, err = s.refDocSvc.ReadVersionContent(doc.ID, doc.CurrentVersion)
		if err != nil {
			return nil, nil, err
		}
	}

	// 强制安全与体积门禁：明文私钥/Token 硬阻断，禁止进入 Git 历史
	cleanMD, redacted, gateFail := refdoc.ValidateGate(rawContent, s.maxDocBytes, req.RedactAndSave)
	if gateFail != nil {
		return nil, nil, &RefDocGateError{Failure: gateFail}
	}

	// 解析目标文档仓
	var repo *commonModels.Repository
	var effRootPath string
	var defaultBranch string
	if doc.SourceRepoID != nil && *doc.SourceRepoID > 0 {
		repo, err = s.masterRepo.GetRepository(ctx, *doc.SourceRepoID)
		if err != nil {
			return nil, nil, err
		}
		defaultBranch = models.ResolveEffectiveBranch(repo.Branch, doc.SourceRef)
		if eff, eErr := s.ResolveEffectiveDocRepo(ctx, user, doc.OwnerScopeLevel, doc.OwnerArchElementID); eErr == nil && eff.Configured {
			effRootPath = eff.EffectiveRootPath
		}
	} else {
		eff, eErr := s.ResolveEffectiveDocRepo(ctx, user, doc.OwnerScopeLevel, doc.OwnerArchElementID)
		if eErr != nil {
			return nil, nil, eErr
		}
		if !eff.Configured {
			return nil, nil, models.ErrDocRepoNotConfigured
		}
		repo, err = s.masterRepo.GetRepository(ctx, eff.RepoID)
		if err != nil {
			return nil, nil, err
		}
		effRootPath = eff.EffectiveRootPath
		defaultBranch = eff.EffectiveBranch
	}

	targetBranch := strings.TrimSpace(req.TargetBranch)
	if targetBranch == "" {
		targetBranch = defaultBranch
	}
	if targetBranch == "" {
		targetBranch = models.NormalizeRepoDefaultBranch(repo.Branch)
	}

	targetPath := strings.TrimSpace(req.TargetPath)
	if targetPath == "" {
		if strings.TrimSpace(doc.SourcePath) != "" {
			targetPath = strings.TrimSpace(doc.SourcePath)
		} else {
			fileName := fmt.Sprintf("%s-%d.md", sanitizeFileSlug(doc.Title), doc.ID)
			if effRootPath != "" {
				targetPath = strings.Trim(effRootPath, "/") + "/" + fileName
			} else {
				targetPath = fileName
			}
		}
	}
	normTargetPath, pErr := sandbox.NormalizeSubdir(targetPath)
	if pErr != nil || normTargetPath == "" {
		return nil, nil, fmt.Errorf("%w: target_path 非法（禁止路径穿越或为空）", ErrInvalidDocRepoParam)
	}
	ext := strings.ToLower(filepath.Ext(normTargetPath))
	if ext != ".md" && ext != ".markdown" {
		return nil, nil, fmt.Errorf("%w: target_path 必须为 .md 或 .markdown 文件", ErrInvalidDocRepoParam)
	}

	fileAction := strings.ToLower(strings.TrimSpace(req.FileAction))
	if fileAction == "" || fileAction == "auto" {
		if doc.Origin == models.RefDocOriginGitSynced && doc.SourcePath == normTargetPath {
			fileAction = "update"
		} else if s.localRepoFileExists(repo.ID, normTargetPath) {
			fileAction = "update"
		} else {
			fileAction = "create"
		}
	}
	if fileAction != "create" && fileAction != "update" {
		return nil, nil, fmt.Errorf("%w: file_action 仅支持 auto/create/update", ErrInvalidDocRepoParam)
	}

	provider, authSrc, _, projectID, err := s.ResolveCodeArtsClient(ctx, repo)
	if err != nil {
		return nil, nil, err
	}

	sourceBranch := buildRefDocMRBranch(doc.ID, targetBranch)
	commitMsg := strings.TrimSpace(req.CommitMessage)
	if commitMsg == "" {
		commitMsg = fmt.Sprintf("docs(refdoc): 更新《%s》[refdoc#%d]", doc.Title, doc.ID)
	}
	mrTitle := strings.TrimSpace(req.MRTitle)
	if mrTitle == "" {
		mrTitle = fmt.Sprintf("docs: 更新参考文档《%s》", doc.Title)
	}
	mrDesc := strings.TrimSpace(req.MRDescription)
	if mrDesc == "" {
		mrDesc = fmt.Sprintf("由 Code-Archdoc RefDoc Studio 提交。\n\n- 文档 ID：`#%d`（当前版本 `v%d`）\n- 目标路径：`%s`\n- 目标分支：`%s`",
			doc.ID, doc.CurrentVersion, normTargetPath, targetBranch)
	}

	if err := provider.EnsureBranch(ctx, projectID, sourceBranch, targetBranch); err != nil {
		return nil, nil, fmt.Errorf("%w: 创建/检查分支 %q 失败: %v", models.ErrGitProviderFailed, sourceBranch, err)
	}
	commitRes, err := provider.CommitFiles(ctx, projectID, gitprovider.CommitRequest{
		Branch:        sourceBranch,
		CommitMessage: commitMsg,
		Actions: []gitprovider.CommitAction{
			{
				Action:   fileAction,
				FilePath: normTargetPath,
				Content:  cleanMD,
			},
		},
	})
	if err != nil {
		return nil, nil, fmt.Errorf("%w: 提交文件至分支 %q 失败: %v", models.ErrGitProviderFailed, sourceBranch, err)
	}
	mr, created, err := provider.CreateOrUpdateMergeRequest(ctx, projectID, gitprovider.UpsertMRRequest{
		SourceBranch:       sourceBranch,
		TargetBranch:       targetBranch,
		Title:              mrTitle,
		Description:        mrDesc,
		RemoveSourceBranch: true,
	})
	if err != nil {
		return nil, nil, fmt.Errorf("%w: 创建/更新 Merge Request 失败: %v", models.ErrGitProviderFailed, err)
	}

	var mrIID int64
	mrURL := ""
	if mr != nil {
		mrIID = mr.IID
		mrURL = mr.WebURL
	}
	_ = s.refDocStore.UpdateMRInfo(ctx, doc.ID, mrURL, mrIID, sourceBranch)

	localVer := doc.CurrentVersion
	if req.SaveLocalDraft {
		updated, _, _, uErr := s.refDocSvc.UpdateRefDoc(ctx, doc.ID, UpdateRefDocRequest{
			ExpectedVersion: doc.CurrentVersion,
			ContentMD:       &cleanMD,
			RedactAndSave:   req.RedactAndSave,
		}, user)
		if uErr == nil && updated != nil {
			localVer = updated.CurrentVersion
		}
	}

	commitID := ""
	if commitRes != nil {
		commitID = commitRes.ID
	}

	vo := &SubmitRefDocMRResultVO{
		DocID:        doc.ID,
		RepoID:       repo.ID,
		RepoName:     repo.Name,
		SourceBranch: sourceBranch,
		TargetBranch: targetBranch,
		TargetPath:   normTargetPath,
		CommitID:     commitID,
		MRIID:        mrIID,
		MRURL:        mrURL,
		MRCreated:    created,
		AuthSource:   authSrc,
		Redacted:     redacted,
		LocalVersion: localVer,
	}
	snap := &DocRepoAuditSnapshot{
		ScopeKey:     doc.OwnerScopeKey,
		ScopeLevel:   doc.OwnerScopeLevel,
		RepoID:       repo.ID,
		TargetPath:   normTargetPath,
		SourceBranch: sourceBranch,
		TargetBranch: targetBranch,
		MRURL:        mrURL,
		MRIID:        mrIID,
	}
	return vo, snap, nil
}

// ---------- 内部辅助方法 ----------

func (s *DocRepoService) normalizeDocRepoScopeKey(ctx context.Context, scopeLevel string, archElementID *uint) (string, string, *uint, error) {
	level := strings.ToLower(strings.TrimSpace(scopeLevel))
	if level == "" {
		if archElementID != nil && *archElementID > 0 {
			el, err := s.masterRepo.GetArchElement(ctx, *archElementID)
			if err != nil {
				return "", "", nil, err
			}
			level = el.Type
		} else {
			level = models.RefDocScopeSystem
		}
	}
	if level == models.RefDocScopeSystem {
		return "system", models.RefDocScopeSystem, nil, nil
	}
	if archElementID == nil || *archElementID == 0 {
		return "", "", nil, fmt.Errorf("%w: 非 system 作用域必须指定 arch_element_id", ErrInvalidDocRepoParam)
	}
	el, err := s.masterRepo.GetArchElement(ctx, *archElementID)
	if err != nil {
		return "", "", nil, err
	}
	idCopy := el.ID
	return fmt.Sprintf("arch:%d", el.ID), el.Type, &idCopy, nil
}

func (s *DocRepoService) checkDocRepoScopeWrite(ctx context.Context, user *commonModels.User, scopeLevel string, archElementID *uint) (bool, error) {
	if user == nil {
		return false, nil
	}
	return s.rbacSvc.CheckArchScopeWritePermission(ctx, user, scopeLevel, archElementID, nil, "")
}

func (s *DocRepoService) checkRepoAuthWrite(ctx context.Context, user *commonModels.User, repoID uint) (bool, error) {
	if user == nil {
		return false, nil
	}
	if user.HasRole(config.AdminRole) {
		return true, nil
	}
	return s.rbacSvc.CheckScopeWritePermission(ctx, user, repoID, "")
}

func (s *DocRepoService) loadAuthMap(ctx context.Context) (map[uint]*models.RepoGitAuth, error) {
	auths, err := s.docRepoStore.ListRepoGitAuths(ctx)
	if err != nil {
		return nil, err
	}
	out := make(map[uint]*models.RepoGitAuth, len(auths))
	for i := range auths {
		a := auths[i]
		out[a.RepoID] = &a
	}
	return out, nil
}

func (s *DocRepoService) resolveAuthSource(repo commonModels.Repository, repoAuth *models.RepoGitAuth) (string, bool) {
	platformCfg := s.codeartsCfgGetter()
	baseURL := strings.TrimSpace(platformCfg.BaseURL)
	platformTok := strings.TrimSpace(platformCfg.Token)

	if repoAuth != nil && repoAuth.IsEnabled {
		if b := strings.TrimSpace(repoAuth.BaseURLOverride); b != "" {
			baseURL = b
		}
		if strings.TrimSpace(repoAuth.TokenEnc) != "" && baseURL != "" {
			return "repo_override", true
		}
	}
	if baseURL != "" && platformTok != "" {
		return "platform_default", true
	}
	return "none", false
}

func (s *DocRepoService) localRepoFileExists(repoID uint, relPath string) bool {
	if s.sandboxDir == "" || repoID == 0 {
		return false
	}
	full, err := sandbox.SafeJoin(s.sandboxDir, filepath.Join(fmt.Sprintf("repo_%d", repoID), relPath))
	if err != nil {
		return false
	}
	st, err := os.Stat(full)
	return err == nil && !st.IsDir()
}

func defaultScopeSubdirSegment(el models.ArchitectureElement) string {
	id := strings.TrimSpace(el.Identifier)
	if id == "" {
		id = fmt.Sprintf("%d", el.ID)
	}
	switch el.Type {
	case models.RefDocScopeProduct:
		return "products/" + id
	case models.RefDocScopeSubsystem:
		return "subsystems/" + id
	case models.RefDocScopeGroup:
		return "groups/" + id
	default:
		return ""
	}
}

func normalizeOptionalRelPath(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || trimmed == "." || trimmed == "/" {
		return "", nil
	}
	return sandbox.NormalizeSubdir(trimmed)
}

func buildRefDocMRBranch(docID uint, targetBranch string) string {
	sanitized := strings.Trim(reBranchUnsafeChars.ReplaceAllString(strings.TrimSpace(targetBranch), "-"), "-.")
	if sanitized == "" {
		sanitized = "main"
	}
	if len(sanitized) > 64 {
		sanitized = sanitized[:64]
	}
	return fmt.Sprintf("archdoc/refdoc/doc-%d-%s", docID, sanitized)
}

func sanitizeFileSlug(title string) string {
	cleaned := strings.Trim(reFileSlugUnsafeChars.ReplaceAllString(strings.TrimSpace(title), "-"), "-_.")
	if cleaned == "" {
		return "refdoc"
	}
	return truncateRunes(cleaned, 48)
}

func deriveDocTitleFromPath(relPath string) string {
	base := filepath.Base(relPath)
	ext := filepath.Ext(base)
	return strings.TrimSuffix(base, ext)
}

func extractFirstH1Title(markdown string) string {
	for _, line := range strings.Split(strings.ReplaceAll(markdown, "\r\n", "\n"), "\n") {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "# ") {
			return strings.TrimSpace(strings.TrimPrefix(trimmed, "# "))
		}
	}
	return ""
}

func mapFrontmatterDocKind(fmKind string) string {
	switch strings.ToLower(strings.TrimSpace(fmKind)) {
	case "architecture", "arch_design":
		return models.RefDocKindArchDesign
	case "contract", "interface_spec":
		return models.RefDocKindInterfaceSpec
	case "adr", "adr_constraint":
		return models.RefDocKindADRConstraint
	case "glossary", "domain_glossary":
		return models.RefDocKindDomainGlossary
	case "runbook", "proposal", "other":
		return models.RefDocKindOther
	default:
		return ""
	}
}

func convertIndexSnapshotToModels(snap *indexer.RepoIndexSnapshot) (
	[]models.IndexDocument,
	[]models.IndexChunk,
	[]models.GraphNode,
	[]models.GraphEdge,
) {
	docs := make([]models.IndexDocument, 0, len(snap.Documents))
	for _, d := range snap.Documents {
		fmJSON, _ := json.Marshal(d.Frontmatter)
		cpJSON, _ := json.Marshal(d.CodePaths)
		depJSON, _ := json.Marshal(d.DependsOn)
		if len(fmJSON) == 0 || string(fmJSON) == "null" {
			fmJSON = []byte("{}")
		}
		if len(cpJSON) == 0 || string(cpJSON) == "null" {
			cpJSON = []byte("[]")
		}
		if len(depJSON) == 0 || string(depJSON) == "null" {
			depJSON = []byte("[]")
		}
		docs = append(docs, models.IndexDocument{
			RepoSlug:        d.RepoSlug,
			CommitSHA:       d.CommitSHA,
			LogicalID:       d.LogicalID,
			FilePath:        d.FilePath,
			Layer:           d.Layer,
			Subsystem:       d.Subsystem,
			Service:         d.Service,
			DocKind:         d.DocKind,
			Status:          d.Status,
			Owner:           d.Owner,
			SILLevel:        d.SILLevel,
			Title:           d.Title,
			ContentMD:       d.ContentMD,
			ContentSHA256:   d.ContentSHA256,
			FrontmatterJSON: datatypes.JSON(fmJSON),
			CodePathsJSON:   datatypes.JSON(cpJSON),
			DependsOnJSON:   datatypes.JSON(depJSON),
		})
	}
	chunks := make([]models.IndexChunk, 0, len(snap.Chunks))
	for _, c := range snap.Chunks {
		embJSON, _ := json.Marshal(c.Embedding)
		if len(embJSON) == 0 || string(embJSON) == "null" {
			embJSON = []byte("[]")
		}
		chunks = append(chunks, models.IndexChunk{
			RepoSlug:      c.RepoSlug,
			CommitSHA:     c.CommitSHA,
			LogicalID:     c.LogicalID,
			SectionID:     c.SectionID,
			HeadingPath:   c.HeadingPath,
			ChunkIndex:    c.ChunkIndex,
			Content:       c.Content,
			TokenCount:    c.TokenCount,
			EmbeddingDim:  c.EmbeddingDim,
			EmbeddingJSON: datatypes.JSON(embJSON),
		})
	}
	nodes := make([]models.GraphNode, 0, len(snap.Nodes))
	for _, n := range snap.Nodes {
		metaJSON, _ := json.Marshal(n.Metadata)
		if len(metaJSON) == 0 || string(metaJSON) == "null" {
			metaJSON = []byte("{}")
		}
		nodes = append(nodes, models.GraphNode{
			RepoSlug:     n.RepoSlug,
			CommitSHA:    n.CommitSHA,
			NodeID:       n.NodeID,
			NodeType:     n.NodeType,
			Name:         n.Name,
			Layer:        n.Layer,
			Subsystem:    n.Subsystem,
			SILLevel:     n.SILLevel,
			FilePath:     n.FilePath,
			MetadataJSON: datatypes.JSON(metaJSON),
		})
	}
	edges := make([]models.GraphEdge, 0, len(snap.Edges))
	for _, e := range snap.Edges {
		metaJSON, _ := json.Marshal(e.Metadata)
		if len(metaJSON) == 0 || string(metaJSON) == "null" {
			metaJSON = []byte("{}")
		}
		edges = append(edges, models.GraphEdge{
			RepoSlug:     e.RepoSlug,
			CommitSHA:    e.CommitSHA,
			FromNodeID:   e.FromNodeID,
			ToNodeID:     e.ToNodeID,
			EdgeType:     e.EdgeType,
			MetadataJSON: datatypes.JSON(metaJSON),
		})
	}
	return docs, chunks, nodes, edges
}
