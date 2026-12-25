package models

import (
	"context"
	"errors"
	"strings"
	"time"

	"code-archdoc/config"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// ScopeDocRepoBinding 记录全局/产品/子系统/功能组作用域与 Git 文档仓的绑定策略（第 23 张 archdoc_* 自有表，ADR-12）。
type ScopeDocRepoBinding struct {
	ID               uint       `gorm:"primaryKey" json:"id"`
	ScopeKey         string     `gorm:"size:128;not null;uniqueIndex" json:"scope_key"`              // "system" | "arch:<id>"
	ScopeLevel       string     `gorm:"size:24;not null;index" json:"scope_level"`                   // system | product | subsystem | group
	ArchElementID    *uint      `gorm:"index" json:"arch_element_id"`                                // system 级为 NULL
	RepoID           uint       `gorm:"not null;index" json:"repo_id"`                               // 引用 code-bench 共享台账 repositories.id
	DocRootPath      string     `gorm:"size:512;not null;default:''" json:"doc_root_path"`           // 仓内文档根目录（规范化相对路径，"" 表示仓根）
	Branch           string     `gorm:"size:128;not null;default:''" json:"branch"`                  // 空串表示跟随 repositories.branch
	SyncMode         string     `gorm:"size:24;not null;default:'git_ssot'" json:"sync_mode"`        // git_ssot | platform_mr
	RepoRole         string     `gorm:"size:24;not null;default:'docs_only';index" json:"repo_role"` // docs_only | mixed
	AutoIndex        bool       `gorm:"not null;default:true" json:"auto_index"`                     // 同步时是否联动 ADR-13 索引层
	LastSyncStatus   string     `gorm:"size:20;not null;default:'never'" json:"last_sync_status"`    // never | success | failed
	LastSyncedCommit string     `gorm:"size:64;not null;default:''" json:"last_synced_commit"`
	LastSyncedAt     *time.Time `json:"last_synced_at"`
	LastSyncError    string     `gorm:"type:text;not null;default:''" json:"last_sync_error"`
	LastSyncedCount  int        `gorm:"not null;default:0" json:"last_synced_count"`
	UpdatedBy        *uint      `json:"updated_by"`
	CreatedAt        time.Time  `json:"created_at"`
	UpdatedAt        time.Time  `json:"updated_at"`
}

func (ScopeDocRepoBinding) TableName() string { return config.TablePrefix + "scope_doc_repos" }

// RepoGitAuth 存储仓库级独立 CodeArts 写授权覆盖（第 24 张 archdoc_* 自有表，ADR-12）。
// TokenEnc 仅以 AES-256-GCM 密文落库，严禁出现在任何 JSON 出参或日志中。
type RepoGitAuth struct {
	ID                uint      `gorm:"primaryKey" json:"id"`
	RepoID            uint      `gorm:"not null;uniqueIndex" json:"repo_id"`
	ProviderType      string    `gorm:"column:provider_type;size:24;not null;default:'codearts'" json:"provider_type"`
	BaseURLOverride   string    `gorm:"column:base_url_override;size:512;not null;default:''" json:"base_url_override"`
	ProjectIDOverride string    `gorm:"column:project_id_override;size:128;not null;default:''" json:"project_id_override"`
	TokenEnc          string    `gorm:"column:token_enc;type:text;not null;default:''" json:"-"`
	TokenMasked       string    `gorm:"column:token_masked;size:64;not null;default:''" json:"token_masked"`
	AuthNote          string    `gorm:"size:255;not null;default:''" json:"auth_note"`
	IsEnabled         bool      `gorm:"not null;default:true" json:"is_enabled"`
	UpdatedBy         *uint     `json:"updated_by"`
	CreatedAt         time.Time `json:"created_at"`
	UpdatedAt         time.Time `json:"updated_at"`
}

func (RepoGitAuth) TableName() string { return config.TablePrefix + "repo_git_auths" }

// DocRepoStore 实现 archdoc_scope_doc_repos 与 archdoc_repo_git_auths 的持久化仓储。
type DocRepoStore struct {
	db *gorm.DB
}

func NewDocRepoStore(db *gorm.DB) *DocRepoStore {
	return &DocRepoStore{db: db}
}

func (s *DocRepoStore) GetScopeBinding(ctx context.Context, scopeKey string) (*ScopeDocRepoBinding, error) {
	var b ScopeDocRepoBinding
	err := s.db.WithContext(ctx).Where("scope_key = ?", strings.TrimSpace(scopeKey)).First(&b).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return &b, nil
}

func (s *DocRepoStore) ListScopeBindings(ctx context.Context) ([]ScopeDocRepoBinding, error) {
	var items []ScopeDocRepoBinding
	if err := s.db.WithContext(ctx).Order("scope_level ASC, id ASC").Find(&items).Error; err != nil {
		return nil, err
	}
	return items, nil
}

func (s *DocRepoStore) UpsertScopeBinding(ctx context.Context, b *ScopeDocRepoBinding) error {
	if b == nil {
		return errors.New("ScopeDocRepoBinding 不能为空")
	}
	return s.db.WithContext(ctx).Clauses(clause.OnConflict{
		Columns: []clause.Column{{Name: "scope_key"}},
		DoUpdates: clause.AssignmentColumns([]string{
			"scope_level", "arch_element_id", "repo_id", "doc_root_path", "branch",
			"sync_mode", "repo_role", "auto_index", "updated_by", "updated_at",
		}),
	}).Create(b).Error
}

func (s *DocRepoStore) DeleteScopeBinding(ctx context.Context, scopeKey string) error {
	res := s.db.WithContext(ctx).Where("scope_key = ?", strings.TrimSpace(scopeKey)).Delete(&ScopeDocRepoBinding{})
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected == 0 {
		return ErrNotFound
	}
	return nil
}

func (s *DocRepoStore) UpdateSyncStatus(
	ctx context.Context,
	scopeKey, status, commitSHA string,
	syncedCount int,
	syncErr string,
	syncedAt *time.Time,
) error {
	res := s.db.WithContext(ctx).Model(&ScopeDocRepoBinding{}).
		Where("scope_key = ?", strings.TrimSpace(scopeKey)).
		Updates(map[string]any{
			"last_sync_status":   status,
			"last_synced_commit": commitSHA,
			"last_synced_count":  syncedCount,
			"last_sync_error":    syncErr,
			"last_synced_at":     syncedAt,
			"updated_at":         time.Now(),
		})
	if res.Error != nil {
		return res.Error
	}
	return nil
}

// ListDocsOnlyRepoIDs 返回所有被登记为 repo_role='docs_only' 的纯文档仓 ID 集合（用于从待反推业务源码仓清单中排除）。
func (s *DocRepoStore) ListDocsOnlyRepoIDs(ctx context.Context) (map[uint]bool, error) {
	var ids []uint
	if err := s.db.WithContext(ctx).
		Model(&ScopeDocRepoBinding{}).
		Where("repo_role = ?", DocRepoRoleDocsOnly).
		Distinct("repo_id").
		Pluck("repo_id", &ids).Error; err != nil {
		return nil, err
	}
	out := make(map[uint]bool, len(ids))
	for _, id := range ids {
		if id > 0 {
			out[id] = true
		}
	}
	return out, nil
}

func (s *DocRepoStore) GetRepoGitAuth(ctx context.Context, repoID uint) (*RepoGitAuth, error) {
	var auth RepoGitAuth
	err := s.db.WithContext(ctx).Where("repo_id = ?", repoID).First(&auth).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return &auth, nil
}

func (s *DocRepoStore) ListRepoGitAuths(ctx context.Context) ([]RepoGitAuth, error) {
	var items []RepoGitAuth
	if err := s.db.WithContext(ctx).Order("repo_id ASC").Find(&items).Error; err != nil {
		return nil, err
	}
	return items, nil
}

func (s *DocRepoStore) UpsertRepoGitAuth(ctx context.Context, auth *RepoGitAuth) error {
	if auth == nil {
		return errors.New("RepoGitAuth 不能为空")
	}
	return s.db.WithContext(ctx).Clauses(clause.OnConflict{
		Columns: []clause.Column{{Name: "repo_id"}},
		DoUpdates: clause.AssignmentColumns([]string{
			"provider_type", "base_url_override", "project_id_override",
			"token_enc", "token_masked", "auth_note", "is_enabled", "updated_by", "updated_at",
		}),
	}).Create(auth).Error
}

func (s *DocRepoStore) DeleteRepoGitAuth(ctx context.Context, repoID uint) error {
	res := s.db.WithContext(ctx).Where("repo_id = ?", repoID).Delete(&RepoGitAuth{})
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected == 0 {
		return ErrNotFound
	}
	return nil
}
