import type {
  ArchBindingFilter,
  CoverageViewMode,
  DriftFilterType,
  RepoScopeFilter,
  RepoStatusFilter,
  TaskKindFilter,
  TaskStatusFilter,
} from '../types';

export const ALLOWED_PAGE_SIZES = [15, 25, 50, 100] as const;
export const DEFAULT_ARCHDOC_PAGE_SIZE = 25;

export interface RepoFilterState {
  page: number;
  pageSize: number;
  search: string;
  departmentId: string;
  docType: string;
  status: RepoStatusFilter;
  scopeType: RepoScopeFilter;
  view: CoverageViewMode;
  productId: string;
  subsystemId: string;
  archBinding: ArchBindingFilter;
}

export interface ArchTreeFilterState {
  search: string;
  productId: string;
  subsystemId: string;
  docType: string;
  status: RepoStatusFilter;
}

export interface TaskCenterFilterState {
  page: number;
  pageSize: number;
  repoId: string;
  status: TaskStatusFilter;
  taskKind: TaskKindFilter;
  mine: boolean;
  includeChildren: boolean;
}

export interface DriftFilterState {
  page: number;
  pageSize: number;
  search: string;
  departmentId: string;
  driftType: DriftFilterType;
  docType: string;
}

export interface EvidenceDeepLinkParams {
  commit?: string;
  file?: string;
  symbol?: string;
  lineStart?: number;
  lineEnd?: number;
  scope?: 'module' | 'repo';
}

const VALID_STATUS_SET = new Set<string>(['all', 'approved', 'draft', 'drifted', 'missing']);
const VALID_SCOPE_SET = new Set<string>(['all', 'repo', 'subdir']);
const VALID_ARCH_BINDING_SET = new Set<string>(['all', 'bound', 'unbound', 'unbound_repo']);
const VALID_DRIFT_TYPE_SET = new Set<string>(['all', 'code', 'spec', 'both']);
const VALID_TASK_STATUS_SET = new Set<string>([
  'all',
  'active',
  'pending',
  'extracting',
  'generating',
  'verifying',
  'ready',
  'failed',
  'canceled',
]);
const VALID_TASK_KIND_SET = new Set<string>([
  'all',
  'generate',
  'regenerate',
  'incremental_refresh',
  'batch',
]);
const COMMIT_SHA_RE = /^[0-9a-f]{7,40}$/i;

/**
 * 规范化分页条数，非法值自动回退至默认值 25。
 */
export function normalizePageSize(raw: string | number | null | undefined): number {
  const parsed = typeof raw === 'number' ? raw : Number.parseInt(String(raw ?? ''), 10);
  if (ALLOWED_PAGE_SIZES.includes(parsed as (typeof ALLOWED_PAGE_SIZES)[number])) {
    return parsed;
  }
  return DEFAULT_ARCHDOC_PAGE_SIZE;
}

/**
 * 规范化页码，非正整数回退至 1。
 */
export function normalizePage(raw: string | number | null | undefined): number {
  const parsed = typeof raw === 'number' ? raw : Number.parseInt(String(raw ?? ''), 10);
  if (!Number.isFinite(parsed) || parsed < 1) {
    return 1;
  }
  return Math.floor(parsed);
}

/**
 * 从 URLSearchParams 反序列化仓库覆盖页分页与筛选参数。
 */
export function parseRepoFilterParams(params: URLSearchParams): RepoFilterState {
  const page = normalizePage(params.get('page'));
  const pageSize = normalizePageSize(params.get('pageSize') ?? params.get('page_size'));
  const search = (params.get('search') ?? '').trim();

  const rawDept = (params.get('department_id') ?? '').trim();
  const departmentId = /^\d+$/.test(rawDept) && Number.parseInt(rawDept, 10) >= 0 ? rawDept : '';

  const docType = (params.get('doc_type') ?? '').trim();

  const rawStatus = (params.get('status') ?? '').trim().toLowerCase();
  const status: RepoStatusFilter = VALID_STATUS_SET.has(rawStatus)
    ? (rawStatus as RepoStatusFilter)
    : '';

  const rawScope = (params.get('scope_type') ?? '').trim().toLowerCase();
  const scopeType: RepoScopeFilter = VALID_SCOPE_SET.has(rawScope)
    ? (rawScope as RepoScopeFilter)
    : '';

  const rawView = (params.get('view') ?? '').trim().toLowerCase();
  const view: CoverageViewMode = rawView === 'arch' ? 'arch' : 'repo';

  const rawProd = (params.get('product_id') ?? '').trim();
  const productId =
    /^\d+$/.test(rawProd) && Number.parseInt(rawProd, 10) > 0 ? rawProd : '';

  const rawSubsys = (params.get('subsystem_id') ?? '').trim();
  const subsystemId =
    /^\d+$/.test(rawSubsys) && Number.parseInt(rawSubsys, 10) > 0 ? rawSubsys : '';

  const rawBinding = (params.get('arch_binding') ?? '').trim().toLowerCase();
  const archBinding: ArchBindingFilter = VALID_ARCH_BINDING_SET.has(rawBinding)
    ? (rawBinding as ArchBindingFilter)
    : '';

  return {
    page,
    pageSize,
    search,
    departmentId,
    docType,
    status,
    scopeType,
    view,
    productId,
    subsystemId,
    archBinding,
  };
}

/**
 * 将仓库覆盖页分页与筛选状态序列化回 URLSearchParams（支持浏览器前进/后退同步）。
 */
export function serializeRepoFilterParams(
  patch: Partial<RepoFilterState>,
  prev?: URLSearchParams,
): URLSearchParams {
  const current = parseRepoFilterParams(prev ?? new URLSearchParams());
  const nextState: RepoFilterState = {
    ...current,
    ...patch,
    page: normalizePage(patch.page !== undefined ? patch.page : current.page),
    pageSize: normalizePageSize(patch.pageSize !== undefined ? patch.pageSize : current.pageSize),
  };

  const out = new URLSearchParams();
  out.set('page', String(nextState.page));
  out.set('pageSize', String(nextState.pageSize));
  if (nextState.view === 'arch') {
    out.set('view', 'arch');
  }
  if (nextState.search.trim()) {
    out.set('search', nextState.search.trim());
  }
  if (nextState.departmentId.trim()) {
    out.set('department_id', nextState.departmentId.trim());
  }
  if (nextState.docType.trim()) {
    out.set('doc_type', nextState.docType.trim());
  }
  if (nextState.status && nextState.status !== 'all') {
    out.set('status', nextState.status);
  }
  if (nextState.scopeType && nextState.scopeType !== 'all') {
    out.set('scope_type', nextState.scopeType);
  }
  if (nextState.productId.trim()) {
    out.set('product_id', nextState.productId.trim());
  }
  if (nextState.subsystemId.trim()) {
    out.set('subsystem_id', nextState.subsystemId.trim());
  }
  if (nextState.archBinding && nextState.archBinding !== 'unbound_repo') {
    out.set('arch_binding', nextState.archBinding);
  }
  return out;
}

export interface RepoFilterFlags {
  advancedFilterCount: number;
  hasActiveFilters: boolean;
}

/**
 * 将视图模式（'' / 'all' / 'unbound_repo'）与用户主动筛选解耦，防止默认模式触发高级筛选展开或折叠失效。
 */
export function computeRepoFilterFlags(filter: RepoFilterState): RepoFilterFlags {
  const isExplicitBindingFilter =
    filter.archBinding === 'bound' || filter.archBinding === 'unbound';
  const advancedFilterCount = [
    filter.productId.trim(),
    filter.subsystemId.trim(),
    filter.scopeType && filter.scopeType !== 'all' ? filter.scopeType : '',
    isExplicitBindingFilter ? filter.archBinding : '',
  ].filter(Boolean).length;

  const hasActiveFilters = Boolean(
    filter.search.trim() ||
      filter.departmentId.trim() ||
      filter.docType.trim() ||
      (filter.status && filter.status !== 'all') ||
      advancedFilterCount > 0,
  );

  return {
    advancedFilterCount,
    hasActiveFilters,
  };
}

export interface StudioNavState {
  from?: string;
  fromLabel?: string;
}

export interface SafeStudioBackTarget {
  path: string;
  label: string;
}

const SAFE_STUDIO_BACK_RE = /^(?:\/archdoc)?\/(arch-tree|ref-docs|repos|tasks|drift|overview)(\?[^#]*)?$/;

function defaultLabelForRouteSegment(segment: string): string {
  switch (segment) {
    case 'ref-docs':
      return '参考文档库';
    case 'repos':
      return '未关联代码仓';
    case 'tasks':
      return '反推任务中心';
    case 'drift':
      return '双维漂移雷达';
    case 'overview':
      return '全局概览';
    case 'arch-tree':
    default:
      return '架构文档全景';
  }
}

/**
 * 校验并解析 Canvas Studio 返回目标，拦截外域 URL、协议相对路径与危险协议，缺省或非法时回落至架构文档全景。
 */
export function resolveSafeStudioBackTarget(
  state: unknown,
  isEmbedded: boolean,
): SafeStudioBackTarget {
  const fallbackPath = buildModulePath(isEmbedded, '/arch-tree');
  const fallback: SafeStudioBackTarget = {
    path: fallbackPath,
    label: '架构文档全景',
  };

  if (!state || typeof state !== 'object') {
    return fallback;
  }

  const candidate = state as StudioNavState;
  const rawFrom = typeof candidate.from === 'string' ? candidate.from.trim() : '';
  if (!rawFrom) {
    return fallback;
  }

  const match = SAFE_STUDIO_BACK_RE.exec(rawFrom);
  if (!match) {
    return fallback;
  }

  const routeSegment = match[1];
  const rawLabel = typeof candidate.fromLabel === 'string' ? candidate.fromLabel.trim() : '';
  return {
    path: rawFrom,
    label: rawLabel || defaultLabelForRouteSegment(routeSegment),
  };
}

/**
 * 从 URLSearchParams 反序列化双维漂移雷达页分页与筛选参数。
 */
export function parseDriftFilterParams(params: URLSearchParams): DriftFilterState {
  const page = normalizePage(params.get('page'));
  const pageSize = normalizePageSize(params.get('pageSize') ?? params.get('page_size'));
  const search = (params.get('search') ?? '').trim();

  const rawDept = (params.get('department_id') ?? '').trim();
  const departmentId = /^\d+$/.test(rawDept) && Number.parseInt(rawDept, 10) >= 0 ? rawDept : '';

  const docType = (params.get('doc_type') ?? '').trim();

  const rawType = (params.get('drift_type') ?? '').trim().toLowerCase();
  const driftType: DriftFilterType = VALID_DRIFT_TYPE_SET.has(rawType)
    ? (rawType as DriftFilterType)
    : 'all';

  return {
    page,
    pageSize,
    search,
    departmentId,
    driftType,
    docType,
  };
}

/**
 * 将双维漂移雷达页分页与筛选参数序列化回 URLSearchParams（支持浏览器前进/后退同步）。
 */
export function serializeDriftFilterParams(
  patch: Partial<DriftFilterState>,
  prev?: URLSearchParams,
): URLSearchParams {
  const current = parseDriftFilterParams(prev ?? new URLSearchParams());
  const nextState: DriftFilterState = {
    ...current,
    ...patch,
    page: normalizePage(patch.page !== undefined ? patch.page : current.page),
    pageSize: normalizePageSize(patch.pageSize !== undefined ? patch.pageSize : current.pageSize),
  };

  const out = new URLSearchParams();
  out.set('page', String(nextState.page));
  out.set('pageSize', String(nextState.pageSize));
  if (nextState.search.trim()) {
    out.set('search', nextState.search.trim());
  }
  if (nextState.departmentId.trim()) {
    out.set('department_id', nextState.departmentId.trim());
  }
  if (nextState.driftType && nextState.driftType !== 'all') {
    out.set('drift_type', nextState.driftType);
  }
  if (nextState.docType.trim()) {
    out.set('doc_type', nextState.docType.trim());
  }
  return out;
}

/**
 * 从 URLSearchParams 反序列化「架构文档全景」(/arch-tree) 筛选参数。
 */
export function parseArchTreeFilterParams(params: URLSearchParams): ArchTreeFilterState {
  const search = (params.get('search') ?? '').trim();
  const rawProd = (params.get('product_id') ?? '').trim();
  const productId =
    /^\d+$/.test(rawProd) && Number.parseInt(rawProd, 10) > 0 ? rawProd : '';
  const rawSubsys = (params.get('subsystem_id') ?? '').trim();
  const subsystemId =
    /^\d+$/.test(rawSubsys) && Number.parseInt(rawSubsys, 10) > 0 ? rawSubsys : '';
  const docType = (params.get('doc_type') ?? '').trim();
  const rawStatus = (params.get('status') ?? '').trim().toLowerCase();
  const status: RepoStatusFilter = VALID_STATUS_SET.has(rawStatus)
    ? (rawStatus as RepoStatusFilter)
    : '';

  return {
    search,
    productId,
    subsystemId,
    docType,
    status,
  };
}

/**
 * 将「架构文档全景」筛选状态序列化回 URLSearchParams。
 */
export function serializeArchTreeFilterParams(
  patch: Partial<ArchTreeFilterState>,
  prev?: URLSearchParams,
): URLSearchParams {
  const current = parseArchTreeFilterParams(prev ?? new URLSearchParams());
  const nextState: ArchTreeFilterState = {
    ...current,
    ...patch,
  };

  const out = new URLSearchParams();
  if (nextState.search.trim()) {
    out.set('search', nextState.search.trim());
  }
  if (nextState.productId.trim()) {
    out.set('product_id', nextState.productId.trim());
  }
  if (nextState.subsystemId.trim()) {
    out.set('subsystem_id', nextState.subsystemId.trim());
  }
  if (nextState.docType.trim()) {
    out.set('doc_type', nextState.docType.trim());
  }
  if (nextState.status && nextState.status !== 'all') {
    out.set('status', nextState.status);
  }
  return out;
}

/**
 * 从 URLSearchParams 反序列化「反推任务中心」(/tasks) 分页与筛选参数。
 */
export function parseTaskFilterParams(params: URLSearchParams): TaskCenterFilterState {
  const page = normalizePage(params.get('page'));
  const pageSize = normalizePageSize(params.get('pageSize') ?? params.get('page_size'));

  const rawRepo = (params.get('repo_id') ?? '').trim();
  const repoId = /^\d+$/.test(rawRepo) && Number.parseInt(rawRepo, 10) > 0 ? rawRepo : '';

  const rawStatus = (params.get('status') ?? '').trim().toLowerCase();
  const status: TaskStatusFilter = VALID_TASK_STATUS_SET.has(rawStatus)
    ? (rawStatus as TaskStatusFilter)
    : '';

  const rawKind = (params.get('task_kind') ?? '').trim().toLowerCase();
  const taskKind: TaskKindFilter = VALID_TASK_KIND_SET.has(rawKind)
    ? (rawKind as TaskKindFilter)
    : '';

  const rawMine = (params.get('mine') ?? '').trim().toLowerCase();
  const mine = rawMine === 'true' || rawMine === '1';

  const rawChildren = (params.get('include_children') ?? '').trim().toLowerCase();
  const includeChildren = rawChildren === 'true' || rawChildren === '1';

  return {
    page,
    pageSize,
    repoId,
    status,
    taskKind,
    mine,
    includeChildren,
  };
}

/**
 * 将「反推任务中心」分页与筛选状态序列化回 URLSearchParams（支持浏览器前进/后退）。
 */
export function serializeTaskFilterParams(
  patch: Partial<TaskCenterFilterState>,
  prev?: URLSearchParams,
): URLSearchParams {
  const current = parseTaskFilterParams(prev ?? new URLSearchParams());
  const nextState: TaskCenterFilterState = {
    ...current,
    ...patch,
    page: normalizePage(patch.page !== undefined ? patch.page : current.page),
    pageSize: normalizePageSize(patch.pageSize !== undefined ? patch.pageSize : current.pageSize),
  };

  const out = new URLSearchParams();
  out.set('page', String(nextState.page));
  out.set('pageSize', String(nextState.pageSize));
  if (nextState.repoId.trim()) {
    out.set('repo_id', nextState.repoId.trim());
  }
  if (nextState.status && nextState.status !== 'all') {
    out.set('status', nextState.status);
  }
  if (nextState.taskKind && nextState.taskKind !== 'all') {
    out.set('task_kind', nextState.taskKind);
  }
  if (nextState.mine) {
    out.set('mine', 'true');
  }
  if (nextState.includeChildren) {
    out.set('include_children', 'true');
  }
  return out;
}

/**
 * 解析 lines="142-188" 或 lines="142" 行号区间，非法/越界/负数安全兜底返回 undefined，反序自动归一化。
 */
export function parseLineRange(raw: string | null | undefined): { lineStart: number; lineEnd: number } | undefined {
  if (!raw) return undefined;
  const cleaned = raw.trim().replace(/^L/i, '');
  if (!cleaned) return undefined;

  const rangeMatch = /^(\d+)(?:\s*-\s*L?(\d+))?$/.exec(cleaned);
  if (!rangeMatch) {
    return undefined;
  }

  const start = Number.parseInt(rangeMatch[1], 10);
  const end = rangeMatch[2] ? Number.parseInt(rangeMatch[2], 10) : start;
  if (!Number.isSafeInteger(start) || !Number.isSafeInteger(end) || start <= 0 || end <= 0) {
    return undefined;
  }
  return start <= end ? { lineStart: start, lineEnd: end } : { lineStart: end, lineEnd: start };
}

/**
 * 解析深链 /docs/:docId/evidence?commit=...&file=...&symbol=...&lines=142-188 参数。
 * 兼容 lines=a-b 与显式 line_start/line_end，对非法参数执行安全兜底。
 */
export function parseEvidenceDeepLinkParams(params: URLSearchParams): EvidenceDeepLinkParams {
  const rawCommit = (params.get('commit') ?? '').trim();
  const commit = COMMIT_SHA_RE.test(rawCommit) ? rawCommit : undefined;

  const rawFile = (params.get('file') ?? '').trim();
  const file = rawFile ? rawFile : undefined;

  const rawSymbol = (params.get('symbol') ?? '').trim();
  const symbol = rawSymbol ? rawSymbol : undefined;

  const parsedLines = parseLineRange(params.get('lines'));
  let lineStart = parsedLines?.lineStart;
  let lineEnd = parsedLines?.lineEnd;

  if (lineStart === undefined) {
    const startParam = parsePositiveInt(params.get('line_start'));
    const endParam = parsePositiveInt(params.get('line_end'));
    if (startParam !== undefined) {
      if (endParam !== undefined) {
        lineStart = Math.min(startParam, endParam);
        lineEnd = Math.max(startParam, endParam);
      } else {
        lineStart = startParam;
        lineEnd = startParam;
      }
    }
  }

  const rawScope = (params.get('scope') ?? '').trim().toLowerCase();
  const scope: 'module' | 'repo' | undefined =
    rawScope === 'repo' ? 'repo' : rawScope === 'module' ? 'module' : undefined;

  return {
    commit,
    file,
    symbol,
    lineStart,
    lineEnd,
    scope,
  };
}

function parsePositiveInt(raw: string | null): number | undefined {
  if (!raw) return undefined;
  const trimmed = raw.trim();
  if (!/^\d+$/.test(trimmed)) return undefined;
  const value = Number.parseInt(trimmed, 10);
  return Number.isSafeInteger(value) && value > 0 ? value : undefined;
}

/**
 * 解析 Markdown 内部的证据深链（如 /archdoc/docs/42/evidence?commit=...&file=...&lines=10-20）
 */
export function parseEvidenceHref(href: string): ({ docId: number } & EvidenceDeepLinkParams) | null {
  const trimmed = href.trim();
  const match = /^(?:\/archdoc)?\/docs\/(\d+)\/evidence(?:\?(.*))?$/.exec(trimmed);
  if (!match) return null;
  const docId = Number.parseInt(match[1], 10);
  if (!Number.isSafeInteger(docId) || docId <= 0) return null;
  const query = new URLSearchParams(match[2] ?? '');
  return {
    docId,
    ...parseEvidenceDeepLinkParams(query),
  };
}

/**
 * 生成兼顾独立态与门户嵌入态的模块子路由路径。
 */
export function buildModulePath(isEmbedded: boolean, path: string): string {
  const normPath = path.startsWith('/') ? path : `/${path}`;
  return isEmbedded ? `/archdoc${normPath}` : normPath;
}

/**
 * 计算覆盖率百分比文本（分母为 0 安全返回 0.0%，上限 100.0%）。
 */
export function formatCoverageRate(covered: number, total: number): string {
  if (!Number.isFinite(covered) || !Number.isFinite(total) || total <= 0 || covered <= 0) {
    return '0.0%';
  }
  const pct = Math.min(100, (covered / total) * 100);
  return `${pct.toFixed(1)}%`;
}

/**
 * 生成全局概览大盘下钻至各业务列表页的路由路径（兼容独立态与嵌入态，并自动携带筛选参数）。
 */
export function buildOverviewDrilldownPath(
  isEmbedded: boolean,
  targetPath: '/repos' | '/arch-tree' | '/tasks' | '/drift',
  query?: Record<string, string>,
): string {
  const base = buildModulePath(isEmbedded, targetPath);
  if (!query) return base;
  const qs = new URLSearchParams();
  for (const [key, value] of Object.entries(query)) {
    const trimmed = value.trim();
    if (trimmed) {
      qs.set(key, trimmed);
    }
  }
  const queryStr = qs.toString();
  return queryStr ? `${base}?${queryStr}` : base;
}

/**
 * 生成兼顾独立态与门户嵌入态的 Canvas Studio 路由路径。
 */
export function buildStudioPath(
  isEmbedded: boolean,
  repoId: number,
  options?: { docId?: number; subdirectory?: string },
): string {
  const base = buildModulePath(
    isEmbedded,
    options?.docId ? `/studio/${repoId}/docs/${options.docId}` : `/studio/${repoId}`,
  );
  const subdir = options?.subdirectory?.trim();
  if (subdir) {
    const qs = new URLSearchParams({ subdir });
    return `${base}?${qs.toString()}`;
  }
  return base;
}

/**
 * 生成兼顾独立态与门户嵌入态的参考文档精修工作台路由路径。
 */
export function buildRefDocStudioPath(isEmbedded: boolean, docId: number): string {
  return buildModulePath(isEmbedded, `/ref-docs/${docId}/studio`);
}

export interface RefDocLibraryPathOptions {
  scope?: 'system' | 'arch';
  archElementId?: number;
  tab?: 'direct' | 'inherited';
  docId?: number;
  dir?: string;
}

/**
 * 生成兼顾独立态与门户嵌入态的独立全屏参考文档库 (/ref-docs) 路由路径。
 */
export function buildRefDocLibraryPath(
  isEmbedded: boolean,
  options?: RefDocLibraryPathOptions,
): string {
  const base = buildModulePath(isEmbedded, '/ref-docs');
  if (!options) return base;
  const qs = new URLSearchParams();
  if (options.scope) {
    qs.set('scope', options.scope);
  }
  if (options.scope !== 'system' && options.archElementId && options.archElementId > 0) {
    qs.set('arch_element_id', String(options.archElementId));
  }
  if (options.tab) {
    qs.set('tab', options.tab);
  }
  if (options.docId && options.docId > 0) {
    qs.set('doc', String(options.docId));
  }
  if (options.dir && options.dir.trim()) {
    qs.set('dir', options.dir.trim());
  }
  const str = qs.toString();
  return str ? `${base}?${str}` : base;
}

/**
 * 格式化时间字符串（中文 24 小时制）
 */
export function formatDateTime(iso: string | null | undefined): string {
  if (!iso) return '-';
  const dt = new Date(iso);
  if (Number.isNaN(dt.getTime())) return iso;
  return dt.toLocaleString('zh-CN', { hour12: false });
}

/**
 * 截断 Commit SHA 展示短码
 */
export function shortSha(sha: string | null | undefined): string {
  if (!sha) return '-';
  return sha.trim().slice(0, 8);
}
