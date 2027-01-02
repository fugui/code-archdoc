import type {
  ArchBindingFilter,
  ChatIntentMode,
  ChatScopeType,
  DriftFilterType,
  FrozenBlueprint,
  IntentKind,
  InteractionMode,
  ModuleDigestSourceConfig,
  ModuleDiscoveryStrategy,
  PreGenAnswer,
  RefDocRefineMode,
  RefDocRefinePresetAction,
  RefDocRefineScopeType,
  RepoScopeFilter,
  RepoStatusFilter,
  ReviewCategory,
  ReviewCommentAnchor,
  ReviewCommentStatus,
  ReviewScopeType,
  ScopeProfileConfig,
  SectionOwnership,
  SlotDefinition,
  TaskKindFilter,
  TaskStatusFilter,
  UserBriefPayload,
  VerifyPolicyConfig,
} from './domain';

export type ArchdocErrorCode =
  | 'INVALID_PARAM'
  | 'INVALID_SUBDIR'
  | 'INVALID_SLUG'
  | 'DOC_TYPE_INACTIVE'
  | 'ENGINE_UNAVAILABLE'
  | 'UNAUTHORIZED'
  | 'FORBIDDEN'
  | 'DRAFT_ACCESS_DENIED'
  | 'PATH_ESCAPE'
  | 'NOT_FOUND'
  | 'CONFLICT'
  | 'MIGRATION_CONFLICT'
  | 'DOC_TYPE_IN_USE'
  | 'OPTIMISTIC_LOCK_CONFLICT'
  | 'VERIFIER_BLOCKED'
  | 'QUEUE_FULL'
  | 'REMOTE_BRANCH_FETCH_FAILED'
  | 'HOME_BINDING_PROTECTED'
  | 'VERSION_CONFLICT'
  | 'ALREADY_BOUND'
  | 'PAYLOAD_TOO_LARGE'
  | 'INLINE_BASE64_IMAGE'
  | 'SECRET_DETECTED'
  | 'SECRET_CONFIRM_REQUIRED'
  | 'INVALID_TASK_PARAM'
  | 'INVALID_PREGEN_PARAM'
  | 'PREGEN_SECRET_BLOCKED'
  | 'PREGEN_BUSY_CONFLICT'
  | 'PREGEN_MAX_ROUNDS_EXCEEDED'
  | 'INTERNAL_ERROR';

export interface SwitchRepoBranchPayload {
  branch: string;
}

export interface RepoListQuery {
  page: number;
  pageSize: number;
  search?: string;
  departmentId?: string;
  docType?: string;
  status?: RepoStatusFilter;
  scopeType?: RepoScopeFilter;
  productId?: string;
  subsystemId?: string;
  archBinding?: ArchBindingFilter;
}

export interface ArchTreeQuery {
  search?: string;
  departmentId?: string;
  docType?: string;
  status?: RepoStatusFilter;
  scopeType?: RepoScopeFilter;
  productId?: string;
  subsystemId?: string;
  archBinding?: Exclude<ArchBindingFilter, 'unbound_repo'>;
}

export interface GenerateTaskPayload {
  repo_id: number;
  subdirectory: string;
  ref_name?: string;
  doc_type?: string;
  doc_types: string[];
  mode?: 'generate' | 'regenerate';
  model?: string;
  arch_element_id?: number;
  exclude_ref_doc_ids?: number[];
  user_brief?: UserBriefPayload;
  intent_kind?: IntentKind;
}

export interface BatchGenerateTaskPayload {
  repo_id: number;
  ref_name?: string;
  subdirectories?: string[];
  all_modules?: boolean;
  include_repo_scope?: boolean;
  doc_types: string[];
  mode?: 'generate' | 'regenerate';
  model?: string;
  exclude_ref_doc_ids?: number[];
  user_brief?: UserBriefPayload;
}

export interface ActivePreGenQuery {
  repo_id: number;
  subdirectory?: string;
  ref_name?: string;
  doc_type_slug?: string;
}

export interface CreatePreGenSessionPayload {
  repo_id: number;
  subdirectory: string;
  ref_name?: string;
  doc_type_slug: string;
  doc_key?: string;
  arch_element_id?: number;
  mode?: 'generate' | 'regenerate';
  intent_kind?: IntentKind;
  model?: string;
  exclude_ref_doc_ids?: number[];
  user_brief?: UserBriefPayload;
}

export interface UpdatePreGenDraftPayload {
  mode?: 'generate' | 'regenerate';
  intent_kind?: IntentKind;
  model?: string;
  exclude_ref_doc_ids?: number[];
  user_brief?: UserBriefPayload;
  draft_answers?: PreGenAnswer[];
  frozen_blueprint?: FrozenBlueprint;
}

export interface AnalyzePreGenPayload {
  user_brief?: UserBriefPayload;
  intent_kind?: IntentKind;
  mode?: 'generate' | 'regenerate';
  model?: string;
  exclude_ref_doc_ids?: number[];
  prior_answers?: PreGenAnswer[];
  follow_up_hint?: string;
}

export interface SynthesizePreGenPayload {
  answers: PreGenAnswer[];
}

export interface ConfirmPreGenPayload {
  frozen_blueprint?: FrozenBlueprint;
  mode?: 'generate' | 'regenerate';
  model?: string;
}

export interface RetryTaskPayload {
  mode?: 'generate' | 'regenerate';
  only_failed?: boolean;
}

export interface UpdateRepoModulePolicyPayload {
  strategy: ModuleDiscoveryStrategy;
  exclude_globs: string[];
  min_effective_files: number;
}

export interface UpdateRepoModuleStatusPayload {
  status: 'active' | 'ignored';
}

export interface MigrateRepoModulePayload {
  from_subdir: string;
  to_subdir: string;
}

export interface TaskListQuery {
  page?: number;
  pageSize?: number;
  repoId?: number;
  subdirectory?: string;
  status?: TaskStatusFilter;
  taskKind?: TaskKindFilter;
  mine?: boolean;
  topLevelOnly?: boolean;
}

export interface UpdateSectionPayload {
  base_revision_no: number;
  markdown: string;
  ownership?: SectionOwnership;
  change_summary?: string;
}

export interface UpdateOwnershipPayload {
  ownership: SectionOwnership;
  clear_drift_review?: boolean;
}

export type OrphanResolveAction = 'keep_locked' | 'merge_into' | 'delete';

export interface ResolveOrphanPayload {
  base_revision_no: number;
  action: OrphanResolveAction;
  target_slot_id?: string;
}

export interface RollbackDocumentPayload {
  base_revision_no: number;
  target_revision_no: number;
  change_summary?: string;
}

export interface SourcePreviewQuery {
  commit?: string;
  file: string;
  lineStart?: number;
  lineEnd?: number;
  symbol?: string;
  scope?: 'module' | 'repo';
}

export interface PublishDocumentPayload {
  revision_no?: number;
}

export interface ExportZipPayload {
  repo_ids?: number[];
  document_ids?: number[];
  include_index?: boolean;
}

export interface UpsertLLMConfigPayload {
  name: string;
  base_url: string;
  model_name: string;
  opencode_model?: string;
  api_key: string;
  clear_api_key?: boolean;
  timeout_seconds: number;
  max_retries: number;
  is_active?: boolean;
  is_default?: boolean;
}

export interface ProbeLLMConfigPayload {
  base_url?: string;
  model_name?: string;
  api_key?: string;
}

export interface CreateDocTypePayload {
  slug: string;
  display_name: string;
  short_name?: string;
  category?: string;
  description: string;
  is_active?: boolean;
  default_intent_kind?: IntentKind;
  default_interaction_mode?: InteractionMode;
  exclude_from_baseline_coverage?: boolean;
  preferred_model?: string;
  timeout_seconds: number;
  max_output_tokens?: number;
  scope_profile?: ScopeProfileConfig;
  module_digest_source?: ModuleDigestSourceConfig;
  verify_policy?: VerifyPolicyConfig;
  slots: SlotDefinition[];
  template_md: string;
  generation_prompt_md: string;
  refine_prompt_md: string;
}

export interface CloneDocTypePayload {
  new_slug: string;
  display_name: string;
}

export interface UpdateDocTypePayload {
  meta: Record<string, unknown>;
  template_md: string;
  generation_prompt_md: string;
  refine_prompt_md: string;
}

export interface ToggleDocTypeStatusPayload {
  is_active: boolean;
}

export interface ChatRefinePayload {
  session_id?: number;
  mode?: ChatIntentMode;
  scope_type?: ChatScopeType;
  target_slot_id?: string;
  base_revision_no: number;
  prompt: string;
  comment_ids?: number[];
  inline_anchor?: ReviewCommentAnchor;
}

export interface AcceptChatProposalPayload {
  base_revision_no: number;
}

export interface ApplyProposalItemSelection {
  item_id?: number;
  slot_id?: string;
  override_markdown?: string;
}

export interface ApplyChatProposalPayload {
  base_revision_no: number;
  change_summary?: string;
  items?: ApplyProposalItemSelection[];
}

export interface RejectProposalItemResultVO {
  item_id: number;
  message_id: number;
  item_status: 'rejected';
  message_proposal_status: string;
}

export interface CreateReviewCommentPayload {
  base_revision_no?: number;
  scope_type: ReviewScopeType;
  slot_id?: string;
  anchor?: ReviewCommentAnchor;
  category: ReviewCategory;
  content: string;
  persist_for_regen?: boolean;
}

export interface UpdateReviewCommentPayload {
  content?: string;
  category?: ReviewCategory;
  persist_for_regen?: boolean;
  status?: Extract<ReviewCommentStatus, 'open' | 'resolved' | 'dismissed'>;
  scope_type?: ReviewScopeType;
  slot_id?: string;
}

export interface ReviewCommentFilterQuery {
  status?: ReviewCommentStatus;
  scope_type?: ReviewScopeType;
  slot_id?: string;
  persist_for_regen?: boolean;
}

export interface DriftListQuery {
  page: number;
  pageSize: number;
  search?: string;
  departmentId?: string;
  driftType?: DriftFilterType;
  docType?: string;
}

export interface IncrementalRefreshPayload {
  slot_ids?: string[];
  exclude_ref_doc_ids?: number[];
}

// ─── ADR-10: 架构参考文档与上下文注入 ───

export interface RefDocBindingPayload {
  scope_level: 'system' | 'product' | 'subsystem' | 'group' | 'module' | 'repo';
  arch_element_id?: number;
  repo_id?: number;
  subdirectory?: string;
  inherit_to_children?: boolean;
  doc_type_slugs?: string[];
  sort_order?: number;
}

export interface CreateRefDocPayload {
  title: string;
  doc_kind?: 'arch_design' | 'domain_glossary' | 'interface_spec' | 'adr_constraint' | 'other';
  description?: string;
  summary_md?: string;
  content_md?: string;
  declared_terms?: string[];
  redact_and_save?: boolean;
  initial_binding: RefDocBindingPayload;
}

export interface UpdateRefDocPayload {
  expected_version: number;
  title?: string;
  doc_kind?: 'arch_design' | 'domain_glossary' | 'interface_spec' | 'adr_constraint' | 'other';
  description?: string;
  summary_md?: string;
  content_md?: string;
  declared_terms?: string[];
  status?: 'active' | 'archived';
  redact_and_save?: boolean;
  new_home_binding?: RefDocBindingPayload;
}

export interface UpdateRefDocBindingPayload {
  inherit_to_children?: boolean;
  doc_type_slugs?: string[];
  sort_order?: number;
}

export interface RefDocListQuery {
  page?: number;
  pageSize?: number;
  search?: string;
  doc_kind?: string;
  scope_level?: string;
  arch_element_id?: number;
  status?: 'active' | 'archived' | 'all';
  all?: boolean;
}

export interface EffectiveRefDocsQuery {
  arch_element_id?: number;
  repo_id?: number;
  subdirectory?: string;
  doc_type_slug?: string;
}

export interface RefineRefDocSelectionPayload {
  start_line: number;
  end_line: number;
  quote_text?: string;
}

export interface RefineRefDocPayload {
  scope_type: RefDocRefineScopeType;
  mode: RefDocRefineMode;
  preset_action?: RefDocRefinePresetAction;
  prompt: string;
  section_id?: string;
  selection?: RefineRefDocSelectionPayload;
  draft_content_md?: string;
}

export interface MetricsOverviewQuery {
  days?: number;
  docType?: string;
  docTypeRevisionId?: number;
}

export interface RevisionsCompareQuery {
  docType: string;
  days?: number;
}

export interface SlotHeatmapQuery {
  docType: string;
  docTypeRevisionId?: number;
  days?: number;
}

export interface ItemsResponse<T> {
  items: T[];
}
