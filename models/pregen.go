package models

import (
	"context"
	"errors"
	"strings"
	"time"

	"code-archdoc/config"

	"gorm.io/datatypes"
	"gorm.io/gorm"
)

// PreGenSession 状态枚举（ADR-16 D-4.1）
const (
	PreGenStatusDraft           = "draft"
	PreGenStatusAnalyzing       = "analyzing"
	PreGenStatusAwaitingAnswers = "awaiting_answers"
	PreGenStatusSynthesizing    = "synthesizing"
	PreGenStatusBlueprintReady  = "blueprint_ready"
	PreGenStatusConfirmed       = "confirmed"
	PreGenStatusFailed          = "failed"
	PreGenStatusCanceled        = "canceled"
	PreGenStatusExpired         = "expired"
)

// PreGenActiveDraftStatuses 定义所有未确认、可恢复、且参与 7 天过期清理的草稿态（严格排除 confirmed）。
var PreGenActiveDraftStatuses = []string{
	PreGenStatusDraft,
	PreGenStatusAwaitingAnswers,
	PreGenStatusBlueprintReady,
	PreGenStatusFailed,
}

// PreGenRunningStatuses 定义正在主动执行 OpenCode 推理的运行态。
var PreGenRunningStatuses = []string{
	PreGenStatusAnalyzing,
	PreGenStatusSynthesizing,
}

// IsValidPreGenStatus 判断前置对齐会话状态是否合法。
func IsValidPreGenStatus(v string) bool {
	switch v {
	case PreGenStatusDraft, PreGenStatusAnalyzing, PreGenStatusAwaitingAnswers,
		PreGenStatusSynthesizing, PreGenStatusBlueprintReady, PreGenStatusConfirmed,
		PreGenStatusFailed, PreGenStatusCanceled, PreGenStatusExpired:
		return true
	default:
		return false
	}
}

// PreGenSession 文档生成前置交互对齐会话（ADR-16，第 24 张 archdoc_* 自有表）。
type PreGenSession struct {
	ID                   uint           `gorm:"primaryKey" json:"id"`
	RepoID               uint           `gorm:"not null;index:idx_archdoc_pregen_scope,priority:1" json:"repo_id"`
	Subdirectory         string         `gorm:"size:512;not null;default:'';index:idx_archdoc_pregen_scope,priority:2" json:"subdirectory"`
	RefName              string         `gorm:"size:128;not null;default:'master';index:idx_archdoc_pregen_scope,priority:3" json:"ref_name"`
	DocTypeSlug          string         `gorm:"size:64;not null;index:idx_archdoc_pregen_scope,priority:4" json:"doc_type_slug"`
	DocKey               string         `gorm:"size:128;not null;default:''" json:"doc_key,omitempty"`
	ArchElementID        *uint          `gorm:"index" json:"arch_element_id,omitempty"`
	Mode                 string         `gorm:"size:16;not null;default:'generate'" json:"mode"`
	IntentKind           string         `gorm:"size:32;not null;default:'reverse_focus'" json:"intent_kind"`
	Status               string         `gorm:"size:24;not null;default:'draft';index" json:"status"`
	RoundCount           int            `gorm:"not null;default:0" json:"round_count"`
	MaxRounds            int            `gorm:"not null;default:2" json:"max_rounds"`
	CommitSHA            string         `gorm:"size:40;default:''" json:"commit_sha"`
	WorkDirSnapshot      string         `gorm:"size:512;default:''" json:"-"`
	RefDocsDigest        string         `gorm:"size:64;default:''" json:"ref_docs_digest"`
	ExcludeRefDocIDsJSON datatypes.JSON `gorm:"type:jsonb;not null;default:'[]'" json:"exclude_ref_doc_ids"`
	RefDocSnapshotsJSON  datatypes.JSON `gorm:"type:jsonb;not null;default:'[]'" json:"ref_doc_snapshots"`
	ModelOverride        string         `gorm:"size:128;not null;default:''" json:"model_override,omitempty"`
	InstanceGen          int64          `gorm:"not null;default:0" json:"instance_gen"`
	AgentSessionID       string         `gorm:"size:128;default:'';index" json:"agent_session_id"`
	RunAttemptID         string         `gorm:"size:64;default:''" json:"run_attempt_id,omitempty"`
	LastPromptMsgID      string         `gorm:"size:128;default:''" json:"last_prompt_msg_id,omitempty"`
	UserBriefJSON        datatypes.JSON `gorm:"type:jsonb;not null;default:'{}'" json:"user_brief"`
	FindingsJSON         datatypes.JSON `gorm:"type:jsonb;not null;default:'{}'" json:"findings"`
	RoundsJSON           datatypes.JSON `gorm:"type:jsonb;not null;default:'[]'" json:"rounds"`
	FrozenBlueprintJSON  datatypes.JSON `gorm:"type:jsonb;not null;default:'{}'" json:"frozen_blueprint"`
	GeneratedTaskID      *uint          `gorm:"index" json:"generated_task_id,omitempty"`
	LastError            string         `gorm:"type:text;default:''" json:"last_error,omitempty"`
	CreatedBy            uint           `gorm:"not null;index:idx_archdoc_pregen_user_status,priority:1" json:"created_by"`
	LastActivityAt       time.Time      `gorm:"index" json:"last_activity_at"`
	ExpiresAt            time.Time      `gorm:"index" json:"expires_at"`
	CreatedAt            time.Time      `json:"created_at"`
	UpdatedAt            time.Time      `json:"updated_at"`
}

func (PreGenSession) TableName() string { return config.TablePrefix + "pregen_sessions" }

// PreGenSessionStore 实现 PreGenSession 的 GORM 持久化与数据库条件乐观锁跃迁。
type PreGenSessionStore struct {
	db *gorm.DB
}

func NewPreGenSessionStore(db *gorm.DB) *PreGenSessionStore {
	return &PreGenSessionStore{db: db}
}

func (s *PreGenSessionStore) Create(ctx context.Context, sess *PreGenSession) error {
	now := time.Now()
	if sess.LastActivityAt.IsZero() {
		sess.LastActivityAt = now
	}
	if sess.ExpiresAt.IsZero() {
		sess.ExpiresAt = now.Add(7 * 24 * time.Hour)
	}
	if len(sess.ExcludeRefDocIDsJSON) == 0 {
		sess.ExcludeRefDocIDsJSON = datatypes.JSON("[]")
	}
	if len(sess.RefDocSnapshotsJSON) == 0 {
		sess.RefDocSnapshotsJSON = datatypes.JSON("[]")
	}
	if len(sess.UserBriefJSON) == 0 {
		sess.UserBriefJSON = datatypes.JSON("{}")
	}
	if len(sess.FindingsJSON) == 0 {
		sess.FindingsJSON = datatypes.JSON("{}")
	}
	if len(sess.RoundsJSON) == 0 {
		sess.RoundsJSON = datatypes.JSON("[]")
	}
	if len(sess.FrozenBlueprintJSON) == 0 {
		sess.FrozenBlueprintJSON = datatypes.JSON("{}")
	}
	return s.db.WithContext(ctx).Create(sess).Error
}

func (s *PreGenSessionStore) GetByID(ctx context.Context, id uint) (*PreGenSession, error) {
	var row PreGenSession
	if err := s.db.WithContext(ctx).First(&row, id).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	return &row, nil
}

func (s *PreGenSessionStore) FindLatestActiveByScope(
	ctx context.Context,
	userID, repoID uint,
	subdir, refName, docTypeSlug string,
) (*PreGenSession, error) {
	q := s.db.WithContext(ctx).
		Where("created_by = ? AND repo_id = ? AND subdirectory = ? AND status IN ?",
			userID, repoID, subdir, PreGenActiveDraftStatuses)
	if strings.TrimSpace(refName) != "" {
		q = q.Where("ref_name = ?", strings.TrimSpace(refName))
	}
	if strings.TrimSpace(docTypeSlug) != "" {
		q = q.Where("doc_type_slug = ?", strings.TrimSpace(docTypeSlug))
	}
	var row PreGenSession
	if err := q.Order("last_activity_at DESC, id DESC").First(&row).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	return &row, nil
}

// ArchiveStaleDraftsInScope 将同用户同四元组下未推进的旧 draft 草稿自动归档为 canceled（ADR-16 D-6.2）。
func (s *PreGenSessionStore) ArchiveStaleDraftsInScope(
	ctx context.Context,
	userID, repoID uint,
	subdir, refName, docTypeSlug string,
	excludeID uint,
) error {
	q := s.db.WithContext(ctx).Model(&PreGenSession{}).
		Where("created_by = ? AND repo_id = ? AND subdirectory = ? AND ref_name = ? AND doc_type_slug = ? AND status = ?",
			userID, repoID, subdir, refName, docTypeSlug, PreGenStatusDraft)
	if excludeID > 0 {
		q = q.Where("id <> ?", excludeID)
	}
	return q.Updates(map[string]any{
		"status":     PreGenStatusCanceled,
		"updated_at": time.Now(),
	}).Error
}

// TrimExcessActiveDrafts 单用户全局未完成会话超过 maxActive 条时自动淘汰最久未活动的 draft 草稿。
func (s *PreGenSessionStore) TrimExcessActiveDrafts(ctx context.Context, userID uint, maxActive int) error {
	if maxActive <= 0 {
		maxActive = 20
	}
	var total int64
	if err := s.db.WithContext(ctx).Model(&PreGenSession{}).
		Where("created_by = ? AND status IN ?", userID, PreGenActiveDraftStatuses).
		Count(&total).Error; err != nil {
		return err
	}
	excess := int(total) - maxActive
	if excess <= 0 {
		return nil
	}
	var oldestDraftIDs []uint
	if err := s.db.WithContext(ctx).Model(&PreGenSession{}).
		Where("created_by = ? AND status = ?", userID, PreGenStatusDraft).
		Order("last_activity_at ASC, id ASC").
		Limit(excess).
		Pluck("id", &oldestDraftIDs).Error; err != nil {
		return err
	}
	if len(oldestDraftIDs) == 0 {
		return nil
	}
	return s.db.WithContext(ctx).Model(&PreGenSession{}).
		Where("id IN ? AND status = ?", oldestDraftIDs, PreGenStatusDraft).
		Updates(map[string]any{
			"status":     PreGenStatusCanceled,
			"updated_at": time.Now(),
		}).Error
}

// UpdateDraftFields 在允许的预期状态下原子更新草稿字段并刷新活跃时间。
func (s *PreGenSessionStore) UpdateDraftFields(
	ctx context.Context,
	id uint,
	expectedStatuses []string,
	updates map[string]any,
) (bool, error) {
	if len(expectedStatuses) == 0 {
		return false, nil
	}
	now := time.Now()
	payload := make(map[string]any, len(updates)+3)
	for k, v := range updates {
		payload[k] = v
	}
	payload["last_activity_at"] = now
	payload["expires_at"] = now.Add(7 * 24 * time.Hour)
	payload["updated_at"] = now

	tx := s.db.WithContext(ctx).Model(&PreGenSession{}).
		Where("id = ? AND status IN ?", id, expectedStatuses).
		Updates(payload)
	if tx.Error != nil {
		return false, tx.Error
	}
	return tx.RowsAffected == 1, nil
}

// TransitionPreGenStatus 基于数据库条件乐观锁原子切换状态（WHERE id = ? AND status IN (?)，RowsAffected == 1），防并发双击重入。
func (s *PreGenSessionStore) TransitionPreGenStatus(
	ctx context.Context,
	id uint,
	expectedStatuses []string,
	nextStatus string,
	updates map[string]any,
) (bool, error) {
	if len(expectedStatuses) == 0 || !IsValidPreGenStatus(nextStatus) {
		return false, ErrInvalidStateTransition
	}
	now := time.Now()
	payload := make(map[string]any, len(updates)+4)
	for k, v := range updates {
		payload[k] = v
	}
	payload["status"] = nextStatus
	payload["last_activity_at"] = now
	payload["updated_at"] = now
	if nextStatus != PreGenStatusConfirmed && nextStatus != PreGenStatusCanceled && nextStatus != PreGenStatusExpired {
		payload["expires_at"] = now.Add(7 * 24 * time.Hour)
	}

	tx := s.db.WithContext(ctx).Model(&PreGenSession{}).
		Where("id = ? AND status IN ?", id, expectedStatuses).
		Updates(payload)
	if tx.Error != nil {
		return false, tx.Error
	}
	return tx.RowsAffected == 1, nil
}

// ListStuckRunning 扫描超过超时阈值仍停留在 analyzing/synthesizing 的崩溃僵尸轮次。
func (s *PreGenSessionStore) ListStuckRunning(ctx context.Context, before time.Time) ([]PreGenSession, error) {
	var rows []PreGenSession
	if err := s.db.WithContext(ctx).
		Where("status IN ? AND last_activity_at < ?", PreGenRunningStatuses, before).
		Order("last_activity_at ASC").
		Limit(200).
		Find(&rows).Error; err != nil {
		return nil, err
	}
	return rows, nil
}

// ListIdleWithAgentSession 扫描处于非运行态且空闲超过阈值的携带 agent_session_id 会话，供回收内存。
func (s *PreGenSessionStore) ListIdleWithAgentSession(ctx context.Context, before time.Time) ([]PreGenSession, error) {
	var rows []PreGenSession
	if err := s.db.WithContext(ctx).
		Where("agent_session_id <> '' AND status NOT IN ? AND last_activity_at < ?", PreGenRunningStatuses, before).
		Order("last_activity_at ASC").
		Limit(200).
		Find(&rows).Error; err != nil {
		return nil, err
	}
	return rows, nil
}

// ClearAgentSessionID 仅清空 agent_session_id 释放 OpenCode 内存引用，永久保留全部 DB 业务字段。
func (s *PreGenSessionStore) ClearAgentSessionID(ctx context.Context, id uint) error {
	return s.db.WithContext(ctx).Model(&PreGenSession{}).
		Where("id = ?", id).
		Updates(map[string]any{
			"agent_session_id": "",
			"updated_at":       time.Now(),
		}).Error
}

// ExpireInactiveDrafts 将超过 7 天未活动的未确认草稿标记为 expired（严格限定 status IN PreGenActiveDraftStatuses，严禁触碰 confirmed）。
func (s *PreGenSessionStore) ExpireInactiveDrafts(ctx context.Context, before time.Time) (int64, error) {
	tx := s.db.WithContext(ctx).Model(&PreGenSession{}).
		Where("status IN ? AND last_activity_at < ?", PreGenActiveDraftStatuses, before).
		Updates(map[string]any{
			"status":     PreGenStatusExpired,
			"updated_at": time.Now(),
		})
	if tx.Error != nil {
		return 0, tx.Error
	}
	return tx.RowsAffected, nil
}
