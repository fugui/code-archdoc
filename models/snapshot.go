package models

import (
	"time"

	"code-archdoc/config"

	"gorm.io/datatypes"
)

// RepoSnapshot 代码仓特定范围与提交的轻量元数据快照（ADR-15：零 CodeIR 分片表、零术语表文件）
type RepoSnapshot struct {
	ID              uint           `gorm:"primaryKey" json:"id"`
	RepoID          uint           `gorm:"not null;uniqueIndex:idx_archdoc_snapshot_key,priority:1;index" json:"repo_id"`
	Subdirectory    string         `gorm:"size:512;not null;default:'';uniqueIndex:idx_archdoc_snapshot_key,priority:2" json:"subdirectory"`
	RefName         string         `gorm:"size:128;not null;default:'master';uniqueIndex:idx_archdoc_snapshot_key,priority:3" json:"ref_name"`
	CommitSHA       string         `gorm:"size:40;not null;uniqueIndex:idx_archdoc_snapshot_key,priority:4" json:"commit_sha"`
	IRSchemaVersion string         `gorm:"size:16;not null;default:'2.0';uniqueIndex:idx_archdoc_snapshot_key,priority:5" json:"ir_schema_version"`
	Status          string         `gorm:"size:20;not null;default:'ready'" json:"status"`
	EffectiveFiles  int            `gorm:"default:0;not null" json:"effective_files"`
	SkippedFiles    int            `gorm:"default:0;not null" json:"skipped_files"`
	TotalLOC        int            `gorm:"default:0;not null" json:"total_loc"`
	StatsJSON       datatypes.JSON `gorm:"type:jsonb;not null;default:'{}'" json:"stats"`
	LastAccessedAt  time.Time      `gorm:"index;not null" json:"last_accessed_at"`
	CreatedAt       time.Time      `json:"created_at"`
	UpdatedAt       time.Time      `json:"updated_at"`
}

func (RepoSnapshot) TableName() string { return config.TablePrefix + "repo_snapshots" }
