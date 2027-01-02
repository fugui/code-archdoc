package services

import (
	"context"
	"time"

	"code-archdoc/models"
	commonModels "code-common/backend/models"
)

// SharedMasterRepo 只读访问平台共享公共表（users / departments / repositories / architecture_elements）
type SharedMasterRepo interface {
	ListDepartments(ctx context.Context) ([]commonModels.Department, error)
	GetRepository(ctx context.Context, repoID uint) (*commonModels.Repository, error)
	ListActiveRepositories(ctx context.Context, filter models.RepoQueryFilter) ([]commonModels.Repository, int64, error)
	ListAllActiveRepositories(ctx context.Context, departmentID *uint) ([]commonModels.Repository, error)
	ListArchElementsByRepo(ctx context.Context, repoID uint) ([]models.ArchitectureElement, error)
	ListArchElementsByRepos(ctx context.Context, repoIDs []uint) ([]models.ArchitectureElement, error)
	ListAllArchElements(ctx context.Context) ([]models.ArchitectureElement, error)
	GetArchElement(ctx context.Context, id uint) (*models.ArchitectureElement, error)
	GetRepositoriesByIDs(ctx context.Context, ids []uint) (map[uint]commonModels.Repository, error)
	FindArchElementsByRepoAndOwner(ctx context.Context, repoID, ownerID uint) ([]models.ArchitectureElement, error)
	GetUsersByIDs(ctx context.Context, ids []uint) (map[uint]commonModels.User, error)
}

// ReferenceDocRepo 管理 archdoc_reference_docs 与 archdoc_reference_bindings（ADR-10）
type ReferenceDocRepo interface {
	CreateWithHomeBinding(ctx context.Context, doc *models.ReferenceDoc, homeBinding *models.ReferenceDocBinding) error
	GetByID(ctx context.Context, docID uint) (*models.ReferenceDoc, error)
	ListDocs(ctx context.Context, filter models.RefDocListFilter) ([]models.ReferenceDoc, int64, error)
	UpdateDocWithVersion(ctx context.Context, docID uint, expectedVersion int, updates map[string]any) (*models.ReferenceDoc, error)
	UpdateDocAndTransferHomeWithVersion(ctx context.Context, docID uint, expectedVersion int, updates map[string]any, newHome *models.ReferenceDocBinding) (*models.ReferenceDoc, error)
	UpdateLLMSummaryIfCurrent(ctx context.Context, docID uint, versionNo int, summaryMD string) error
	ListBindingsByDocID(ctx context.Context, docID uint) ([]models.ReferenceDocBinding, error)
	ListBindingsByDocIDs(ctx context.Context, docIDs []uint) (map[uint][]models.ReferenceDocBinding, error)
	ListAllActiveDocsAndBindings(ctx context.Context) ([]models.ReferenceDoc, []models.ReferenceDocBinding, error)
	CreateBinding(ctx context.Context, binding *models.ReferenceDocBinding) error
	GetBindingByID(ctx context.Context, docID, bindingID uint) (*models.ReferenceDocBinding, error)
	UpdateBinding(ctx context.Context, docID, bindingID uint, updates map[string]any) (*models.ReferenceDocBinding, error)
	DeleteBinding(ctx context.Context, docID, bindingID uint) error
	PurgeDoc(ctx context.Context, docID uint) error
	FindByGitSource(ctx context.Context, sourceRepoID uint, sourcePath string) (*models.ReferenceDoc, error)
	ListGitSyncedByScope(ctx context.Context, ownerScopeKey string, sourceRepoID uint) ([]models.ReferenceDoc, error)
	UpdateMRInfo(ctx context.Context, docID uint, mrURL string, mrIID int64, mrBranch string) error
}

// DocRepoBindingRepo 管理 archdoc_scope_doc_repos 与 archdoc_repo_git_auths（ADR-12 Phase 1）
type DocRepoBindingRepo interface {
	GetScopeBinding(ctx context.Context, scopeKey string) (*models.ScopeDocRepoBinding, error)
	ListScopeBindings(ctx context.Context) ([]models.ScopeDocRepoBinding, error)
	UpsertScopeBinding(ctx context.Context, b *models.ScopeDocRepoBinding) error
	DeleteScopeBinding(ctx context.Context, scopeKey string) error
	UpdateSyncStatus(ctx context.Context, scopeKey, status, commitSHA string, syncedCount int, syncErr string, syncedAt *time.Time) error
	ListDocsOnlyRepoIDs(ctx context.Context) (map[uint]bool, error)
	GetRepoGitAuth(ctx context.Context, repoID uint) (*models.RepoGitAuth, error)
	ListRepoGitAuths(ctx context.Context) ([]models.RepoGitAuth, error)
	UpsertRepoGitAuth(ctx context.Context, auth *models.RepoGitAuth) error
	DeleteRepoGitAuth(ctx context.Context, repoID uint) error
}

// DocTypeRepo 管理 archdoc_doc_types 与 archdoc_doc_type_revisions
type DocTypeRepo interface {
	List(ctx context.Context, activeOnly bool) ([]models.DocType, error)
	GetBySlug(ctx context.Context, slug string) (*models.DocType, *models.DocTypeRevision, error)
	ListRevisions(ctx context.Context, slug string) ([]models.DocTypeRevision, error)
	GetRevisionByID(ctx context.Context, revID uint) (*models.DocTypeRevision, error)
	UpsertFromDirectorySync(ctx context.Context, dt *models.DocType, newRev *models.DocTypeRevision) (createdRev bool, err error)
	CountApprovedDocumentsBySlug(ctx context.Context, slug string) (int64, error)
	ListByPreferredModel(ctx context.Context, modelName string) ([]models.DocType, error)
	DeleteIfUnused(ctx context.Context, slug string) error
}

// SnapshotRepo 管理 archdoc_repo_snapshots（ADR-15 已移除 archdoc_code_ir_facets）
type SnapshotRepo interface {
	GetByID(ctx context.Context, snapshotID uint) (*models.RepoSnapshot, error)
	FindByKey(ctx context.Context, repoID uint, subdir, refName, commitSHA, irSchemaVer string) (*models.RepoSnapshot, error)
	ListLatestByRepos(ctx context.Context, repoIDs []uint) ([]models.RepoSnapshot, error)
	UpsertSnapshot(ctx context.Context, snap *models.RepoSnapshot) error
	TouchSnapshotAccessed(ctx context.Context, snapshotID uint, accessedAt time.Time) error
	ListPublishedSnapshotIDs(ctx context.Context) (map[uint]bool, error)
	ListLatestAccessByRepo(ctx context.Context) (map[uint]time.Time, error)
}

// PreGenSessionRepo 管理第 24 张自有表 archdoc_pregen_sessions（ADR-16）
type PreGenSessionRepo interface {
	Create(ctx context.Context, sess *models.PreGenSession) error
	GetByID(ctx context.Context, id uint) (*models.PreGenSession, error)
	FindLatestActiveByScope(ctx context.Context, userID, repoID uint, subdir, refName, docTypeSlug string) (*models.PreGenSession, error)
	ArchiveStaleDraftsInScope(ctx context.Context, userID, repoID uint, subdir, refName, docTypeSlug string, excludeID uint) error
	TrimExcessActiveDrafts(ctx context.Context, userID uint, maxActive int) error
	UpdateDraftFields(ctx context.Context, id uint, expectedStatuses []string, updates map[string]any) (bool, error)
	TransitionPreGenStatus(ctx context.Context, id uint, expectedStatuses []string, nextStatus string, updates map[string]any) (bool, error)
	ListStuckRunning(ctx context.Context, before time.Time) ([]models.PreGenSession, error)
	ListIdleWithAgentSession(ctx context.Context, before time.Time) ([]models.PreGenSession, error)
	ClearAgentSessionID(ctx context.Context, id uint) error
	ExpireInactiveDrafts(ctx context.Context, before time.Time) (int64, error)
}

// TaskRepo 管理 archdoc_gen_tasks 与 archdoc_gen_slot_tasks
type TaskRepo interface {
	CreateTask(ctx context.Context, task *models.GenTask) error
	CreateTasksBatch(ctx context.Context, tasks []*models.GenTask) error
	GetTaskWithSlots(ctx context.Context, taskID uint) (*models.GenTask, []models.GenSlotTask, error)
	ListTasks(ctx context.Context, filter models.TaskListFilter) ([]models.GenTask, int64, error)
	CountTaskSummary(ctx context.Context, filter models.TaskListFilter) (*models.TaskSummaryRecord, error)
	ListActiveTasksByRepos(ctx context.Context, repoIDs []uint) ([]models.GenTask, error)
	TransitionTaskStatus(ctx context.Context, taskID uint, from, to string, updates map[string]any) error
	TransitionBatchTaskStatus(ctx context.Context, taskID uint, from, to string, updates map[string]any) error
	RecoverFailedTaskToReady(ctx context.Context, taskID uint, updates map[string]any) error
	UpdateTaskFields(ctx context.Context, taskID uint, updates map[string]any) error
	CreateSlotTasks(ctx context.Context, slots []models.GenSlotTask) error
	UpdateSlotTask(ctx context.Context, slotTask *models.GenSlotTask) error
	GetSlotTask(ctx context.Context, taskID, slotTaskID uint) (*models.GenSlotTask, error)
	ListChildTasks(ctx context.Context, parentTaskID uint) ([]models.GenTask, error)
	HasActiveTasksInSubdirs(ctx context.Context, repoID uint, subdirs []string) (bool, error)
	HasActiveTasksInRepo(ctx context.Context, repoID uint) (bool, error)
	GetLatestEngineByDocumentID(ctx context.Context, docID uint) (string, error)
}

// DocumentRepo 管理 archdoc_documents / archdoc_document_revisions / archdoc_section_evidences
type DocumentRepo interface {
	GetByID(ctx context.Context, docID uint) (*models.Document, error)
	GetOrCreateDocument(ctx context.Context, doc *models.Document) (*models.Document, error)
	GetByScope(ctx context.Context, repoID uint, subdir, refName, docTypeSlug string) (*models.Document, error)
	ListByScope(ctx context.Context, repoID uint, subdir, refName string, approvedOnly bool) ([]models.Document, error)
	ListByRepos(ctx context.Context, repoIDs []uint) ([]models.Document, error)
	ListRevisionsByIDs(ctx context.Context, revIDs []uint) (map[uint]models.DocumentRevision, error)
	ListApprovedDocuments(ctx context.Context) ([]models.Document, error)
	ListApprovedDocumentsByRepo(ctx context.Context, repoID uint) ([]models.Document, error)
	ListByIDs(ctx context.Context, docIDs []uint, approvedOnly bool) ([]models.Document, error)
	GetRevisionWithSections(ctx context.Context, docID uint, revisionNo int) (*models.DocumentRevision, []models.SectionEvidence, error)
	GetRevisionByIDWithSections(ctx context.Context, docID, revID uint) (*models.DocumentRevision, []models.SectionEvidence, error)
	GetFirstAIGenerateRevision(ctx context.Context, docID uint) (*models.DocumentRevision, error)
	ListRevisions(ctx context.Context, docID uint) ([]models.DocumentRevision, error)
	AppendRevisionWithOptimisticLock(ctx context.Context, doc *models.Document, baseRevisionNo int, rev *models.DocumentRevision, sections []models.SectionEvidence) error
	UpdateSectionOwnership(ctx context.Context, docID, revID uint, slotID, ownership string, clearDriftReview bool) error
	MarkPublished(ctx context.Context, docID, revID uint, commitSHA, relPath string, publishedBy uint, publishedAt time.Time) error
	MarkUnpublished(ctx context.Context, docID uint) error
	MigrateScopeDocuments(ctx context.Context, repoID uint, fromSubdir, toSubdir string, titleBuilder func(docTypeSlug, oldTitle string) string) ([]models.Document, error)
	RebindRepoBranch(ctx context.Context, repoID uint, newRefName string) ([]models.Document, error)
}

// ModuleRepo 管理 archdoc_repo_module_policies 与 archdoc_repo_modules（派生模块索引与策略）
type ModuleRepo interface {
	GetPolicy(ctx context.Context, repoID uint) (*models.RepoModulePolicy, error)
	ListPoliciesByRepos(ctx context.Context, repoIDs []uint) ([]models.RepoModulePolicy, error)
	UpsertPolicy(ctx context.Context, policy *models.RepoModulePolicy) error
	UpdateTargetBranch(ctx context.Context, repoID uint, targetBranch string, updatedBy *uint) error
	ListModulesByRepo(ctx context.Context, repoID uint) ([]models.RepoModule, error)
	ListModulesByRepos(ctx context.Context, repoIDs []uint) ([]models.RepoModule, error)
	GetModuleByID(ctx context.Context, repoID, moduleID uint) (*models.RepoModule, error)
	UpsertModules(ctx context.Context, repoID uint, discovered []models.RepoModule, seenAt time.Time) error
	UpdateModuleStatus(ctx context.Context, repoID, moduleID uint, status string) (*models.RepoModule, error)
	UpsertSingleModule(ctx context.Context, mod *models.RepoModule) error
	MarkSubdirMissing(ctx context.Context, repoID uint, subdir string) error
}

// ChatRepo 管理 archdoc_chat_sessions、archdoc_chat_messages 与 archdoc_chat_proposal_items
type ChatRepo interface {
	GetOrCreateSession(ctx context.Context, docID uint, slotID string, userID uint, sessionID *uint) (*models.ChatSession, error)
	GetSession(ctx context.Context, sessionID uint) (*models.ChatSession, error)
	ListMessages(ctx context.Context, sessionID uint) ([]models.ChatMessage, error)
	UpdateSessionFields(ctx context.Context, sessionID uint, updates map[string]any) error
	ListSessionsWithMessages(ctx context.Context, docID uint) ([]models.ChatSession, map[uint][]models.ChatMessage, error)
	CreateMessage(ctx context.Context, msg *models.ChatMessage) error
	UpdateMessage(ctx context.Context, msg *models.ChatMessage) error
	DeleteMessage(ctx context.Context, msgID uint) error
	TouchSession(ctx context.Context, sessionID uint, title string) error
	GetMessage(ctx context.Context, docID, msgID uint) (*models.ChatMessage, error)
	UpdateProposalStatus(ctx context.Context, msgID uint, status string, appliedRevID *uint) error
	SupersedePendingProposals(ctx context.Context, docID uint, slotID string, exceptMsgID uint) error
	CreateProposalItem(ctx context.Context, item *models.ChatProposalItem) error
	ListProposalItemsByMessageIDs(ctx context.Context, msgIDs []uint) (map[uint][]models.ChatProposalItem, error)
	ListProposalItemsByMessage(ctx context.Context, docID, msgID uint) ([]models.ChatProposalItem, error)
	GetProposalItem(ctx context.Context, docID, itemID uint) (*models.ChatProposalItem, error)
	UpdateProposalItem(ctx context.Context, item *models.ChatProposalItem) error
	DeleteProposalItemsByMessage(ctx context.Context, msgID uint) error
	SupersedePendingProposalsBySlots(ctx context.Context, docID uint, slotIDs []string, exceptMsgID uint) ([]uint, error)
}

// ReviewCommentRepo 管理 archdoc_review_comments（第 19 张自有表）
type ReviewCommentRepo interface {
	Create(ctx context.Context, comment *models.ReviewComment) error
	ListByDocument(ctx context.Context, docID uint, filter models.ReviewCommentFilter) ([]models.ReviewComment, error)
	GetByID(ctx context.Context, docID, commentID uint) (*models.ReviewComment, error)
	ListByIDs(ctx context.Context, docID uint, ids []uint) ([]models.ReviewComment, error)
	Update(ctx context.Context, comment *models.ReviewComment) error
	DeleteDraft(ctx context.Context, docID, commentID uint) error
	MarkProposed(ctx context.Context, docID uint, commentIDs []uint, msgID uint) error
	MarkResolved(ctx context.Context, docID uint, commentIDs []uint, revID uint) error
	RevertProposedByMessageID(ctx context.Context, docID, msgID uint) error
	RevertProposedByCommentIDs(ctx context.Context, docID uint, commentIDs []uint) error
	ListPersistentByDocument(ctx context.Context, docID uint) ([]models.ReviewComment, error)
}

// DriftRepo 管理 archdoc_repo_remote_heads 与 archdoc_document_drifts
type DriftRepo interface {
	ListRemoteHeadsByRepos(ctx context.Context, repoIDs []uint) ([]models.RepoRemoteHead, error)
	ListAllRemoteHeads(ctx context.Context) ([]models.RepoRemoteHead, error)
	GetRemoteHead(ctx context.Context, repoID uint, refName string) (*models.RepoRemoteHead, error)
	ListDriftsByDocIDs(ctx context.Context, docIDs []uint) ([]models.DocumentDrift, error)
	UpsertRemoteHead(ctx context.Context, head *models.RepoRemoteHead) error
	ReplaceRepoRemoteHead(ctx context.Context, head *models.RepoRemoteHead) error
	UpsertDocumentDrift(ctx context.Context, drift *models.DocumentDrift) error
	ClearDocumentDrifts(ctx context.Context, docID uint) error
	ListPollableRepos(ctx context.Context) ([]models.PollableRepoRecord, error)
	GetDriftSummary(ctx context.Context) (*models.DriftSummaryRecord, error)
	ListDriftedDocuments(ctx context.Context, filter models.DriftQueryFilter) ([]models.DriftAggregateRecord, int64, error)
}

// GovernanceRepo 管理 archdoc_llm_configs / archdoc_llm_usage_logs / archdoc_quality_metrics
type GovernanceRepo interface {
	ListLLMConfigs(ctx context.Context) ([]models.LLMConfig, error)
	GetLLMConfigByID(ctx context.Context, id uint) (*models.LLMConfig, error)
	GetLLMConfigByName(ctx context.Context, name string) (*models.LLMConfig, error)
	GetDefaultLLMConfig(ctx context.Context) (*models.LLMConfig, error)
	CreateLLMConfig(ctx context.Context, cfg *models.LLMConfig) error
	UpdateLLMConfig(ctx context.Context, cfg *models.LLMConfig) error
	SetDefaultLLMConfig(ctx context.Context, id uint) (*models.LLMConfig, error)
	DeleteLLMConfig(ctx context.Context, id uint) error
	UpdateLLMProbeResult(ctx context.Context, id uint, status string, latencyMs int64, probedAt time.Time) error
	RecordLLMUsage(ctx context.Context, log *models.LLMUsageLog) error
	RecordQualityMetric(ctx context.Context, metric *models.QualityMetric) error
	ListQualityMetrics(ctx context.Context, filter models.MetricsFilter) ([]models.QualityMetric, error)
	ListLLMUsageLogs(ctx context.Context, filter models.MetricsFilter) ([]models.LLMUsageLog, error)
	ListSectionVerifierSummaries(ctx context.Context, docTypeSlug string, docTypeRevID *uint, since time.Time) ([]models.SectionVerifierMetricRow, error)
}
