import type {
  EffectiveRefDocVO,
  RefDocKind,
  RefDocOrigin,
  RefDocScopeLevel,
  RefDocStatus,
  ReferenceDocSummaryVO,
} from '../types/domain.ts';

export const REF_DOC_ROOT_FILES_KEY = '__root_files__';
export const REF_DOC_MANUAL_KEY = '__manual__';

export type RefDocSortMode = 'path' | 'updated' | 'tokens' | 'title';

export interface RefDocBrowserItem {
  id: number;
  bindingId?: number;
  title: string;
  docKind: RefDocKind;
  summaryMd: string;
  summaryStale: boolean;
  currentVersion: number;
  estimatedTokens: number;
  status: RefDocStatus;
  origin: RefDocOrigin;
  sourceRepoId?: number | null;
  sourceRepoName: string;
  sourceRef: string;
  sourcePath: string;
  sourceCommitSha: string;
  lastMrUrl: string;
  lastMrIid: number;
  ownerScopeLabel: string;
  effectiveScopeLevel: RefDocScopeLevel;
  sourceScopeLabel: string;
  isInherited: boolean;
  isHome: boolean;
  canEdit: boolean;
  canUnbind: boolean;
  updatedAt: string;
}

export interface ParsedRelativeDocPath {
  relativePath: string;
  dirPath: string;
  fileName: string;
  isManual: boolean;
}

export interface RefDocDirNode {
  key: string;
  name: string;
  depth: number;
  directCount: number;
  totalCount: number;
  totalTokens: number;
  isVirtual?: boolean;
  children: RefDocDirNode[];
}

export interface RefDocFilterOptions {
  effectiveRootPath?: string;
  selectedDir?: string;
  search?: string;
  docKind?: string;
  origin?: string;
  status?: string;
  inheritedScopeLevel?: string;
  sortBy?: RefDocSortMode;
}

export function normalizeSystemRefDoc(doc: ReferenceDocSummaryVO): RefDocBrowserItem {
  return {
    id: doc.id,
    title: doc.title,
    docKind: doc.doc_kind,
    summaryMd: doc.summary_md || '',
    summaryStale: Boolean(doc.summary_stale),
    currentVersion: doc.current_version,
    estimatedTokens: doc.estimated_tokens || 0,
    status: doc.status,
    origin: doc.origin || 'manual',
    sourceRepoId: doc.source_repo_id,
    sourceRepoName: doc.source_repo_name || '',
    sourceRef: doc.source_ref || '',
    sourcePath: doc.source_path || '',
    sourceCommitSha: doc.source_commit_sha || '',
    lastMrUrl: doc.last_mr_url || '',
    lastMrIid: doc.last_mr_iid || 0,
    ownerScopeLabel: doc.owner_scope_label || '全系统',
    effectiveScopeLevel: doc.owner_scope_level,
    sourceScopeLabel: doc.owner_scope_label || '全系统',
    isInherited: false,
    isHome: true,
    canEdit: doc.can_edit,
    canUnbind: false,
    updatedAt: doc.updated_at || '',
  };
}

export function normalizeEffectiveRefDoc(doc: EffectiveRefDocVO): RefDocBrowserItem {
  return {
    id: doc.doc_id,
    bindingId: doc.binding_id,
    title: doc.title,
    docKind: doc.doc_kind,
    summaryMd: doc.summary_md || '',
    summaryStale: Boolean(doc.summary_stale),
    currentVersion: doc.current_version,
    estimatedTokens: doc.estimated_tokens || 0,
    status: 'active',
    origin: doc.origin || 'manual',
    sourceRepoId: doc.source_repo_id,
    sourceRepoName: doc.source_repo_name || '',
    sourceRef: doc.source_ref || '',
    sourcePath: doc.source_path || '',
    sourceCommitSha: doc.source_commit_sha || '',
    lastMrUrl: doc.last_mr_url || '',
    lastMrIid: doc.last_mr_iid || 0,
    ownerScopeLabel: doc.source_scope_label || '',
    effectiveScopeLevel: doc.effective_scope_level,
    sourceScopeLabel: doc.source_scope_label || '',
    isInherited: doc.is_inherited,
    isHome: doc.is_home,
    canEdit: doc.can_edit,
    canUnbind: doc.can_unbind,
    updatedAt: doc.last_synced_at || '',
  };
}

function normalizeSlashPath(raw: string | undefined | null): string {
  if (!raw) return '';
  return raw
    .trim()
    .replace(/\\/g, '/')
    .replace(/\/+/g, '/')
    .replace(/^\.\/+/, '')
    .replace(/^\/+|\/+$/g, '');
}

/**
 * 规范化 Git 源路径并剥离当前作用域 effectiveRootPath 前缀，拆分出目录与文件名。
 * 无 sourcePath 时标记为手工录入虚拟节点。
 */
export function computeRelativeDocPath(
  sourcePath: string | undefined | null,
  effectiveRootPath?: string | null,
): ParsedRelativeDocPath {
  const normSource = normalizeSlashPath(sourcePath);
  if (!normSource) {
    return {
      relativePath: '',
      dirPath: REF_DOC_MANUAL_KEY,
      fileName: '',
      isManual: true,
    };
  }

  let rel = normSource;
  const normRoot = normalizeSlashPath(effectiveRootPath);
  if (normRoot) {
    const rootLower = normRoot.toLowerCase();
    const srcLower = normSource.toLowerCase();
    if (srcLower.startsWith(`${rootLower}/`)) {
      rel = normSource.slice(normRoot.length + 1);
    }
  }

  const slashIdx = rel.lastIndexOf('/');
  if (slashIdx === -1) {
    return {
      relativePath: rel,
      dirPath: REF_DOC_ROOT_FILES_KEY,
      fileName: rel,
      isManual: false,
    };
  }

  return {
    relativePath: rel,
    dirPath: rel.slice(0, slashIdx),
    fileName: rel.slice(slashIdx + 1),
    isManual: false,
  };
}

interface MutableDirNode {
  key: string;
  name: string;
  depth: number;
  directCount: number;
  totalCount: number;
  totalTokens: number;
  isVirtual: boolean;
  childrenMap: Map<string, MutableDirNode>;
}

function sortDirNodes(nodes: RefDocDirNode[]): RefDocDirNode[] {
  return nodes.sort((a, b) => {
    if (Boolean(a.isVirtual) !== Boolean(b.isVirtual)) {
      return a.isVirtual ? 1 : -1;
    }
    return a.name.localeCompare(b.name, 'zh-CN', { numeric: true, sensitivity: 'base' });
  });
}

function finalizeDirNode(m: MutableDirNode): RefDocDirNode {
  const children = sortDirNodes(Array.from(m.childrenMap.values()).map(finalizeDirNode));
  let totalCount = m.directCount;
  let totalTokens = m.totalTokens;
  for (const child of children) {
    totalCount += child.totalCount;
    totalTokens += child.totalTokens;
  }
  return {
    key: m.key,
    name: m.name,
    depth: m.depth,
    directCount: m.directCount,
    totalCount,
    totalTokens,
    isVirtual: m.isVirtual || undefined,
    children,
  };
}

/**
 * 基于 source_path 递归构建 Git 子目录树；存在子目录且有根文件时生成「根目录文档」，有手工文档时生成「手工录入」。
 */
export function buildRefDocDirTree(
  items: readonly RefDocBrowserItem[],
  effectiveRootPath?: string | null,
): RefDocDirNode[] {
  const rootMap = new Map<string, MutableDirNode>();
  let rootFileCount = 0;
  let rootFileTokens = 0;
  let manualCount = 0;
  let manualTokens = 0;
  let hasRealSubdir = false;

  for (const item of items) {
    const tokens = Math.max(0, item.estimatedTokens || 0);
    const parsed = computeRelativeDocPath(item.sourcePath, effectiveRootPath);
    if (parsed.isManual) {
      manualCount += 1;
      manualTokens += tokens;
      continue;
    }
    if (parsed.dirPath === REF_DOC_ROOT_FILES_KEY) {
      rootFileCount += 1;
      rootFileTokens += tokens;
      continue;
    }

    hasRealSubdir = true;
    const segments = parsed.dirPath.split('/').filter(Boolean);
    let currentMap = rootMap;
    let currentPath = '';
    for (let i = 0; i < segments.length; i += 1) {
      const seg = segments[i];
      currentPath = currentPath ? `${currentPath}/${seg}` : seg;
      let node = currentMap.get(seg);
      if (!node) {
        node = {
          key: currentPath,
          name: seg,
          depth: i,
          directCount: 0,
          totalCount: 0,
          totalTokens: 0,
          isVirtual: false,
          childrenMap: new Map(),
        };
        currentMap.set(seg, node);
      }
      if (i === segments.length - 1) {
        node.directCount += 1;
        node.totalTokens += tokens;
      }
      currentMap = node.childrenMap;
    }
  }

  const result: RefDocDirNode[] = Array.from(rootMap.values()).map(finalizeDirNode);
  sortDirNodes(result);

  if (rootFileCount > 0 && hasRealSubdir) {
    result.push({
      key: REF_DOC_ROOT_FILES_KEY,
      name: '根目录文档',
      depth: 0,
      directCount: rootFileCount,
      totalCount: rootFileCount,
      totalTokens: rootFileTokens,
      isVirtual: true,
      children: [],
    });
  }

  if (manualCount > 0) {
    result.push({
      key: REF_DOC_MANUAL_KEY,
      name: '手工录入',
      depth: 0,
      directCount: manualCount,
      totalCount: manualCount,
      totalTokens: manualTokens,
      isVirtual: true,
      children: [],
    });
  }

  return result;
}

export function collectAllDirKeys(nodes: readonly RefDocDirNode[]): string[] {
  const keys: string[] = [];
  const walk = (list: readonly RefDocDirNode[]) => {
    for (const node of list) {
      keys.push(node.key);
      if (node.children.length > 0) {
        walk(node.children);
      }
    }
  };
  walk(nodes);
  return keys;
}

/**
 * 默认仅展开一级目录（包含子目录的顶层节点），防止深层目录树一次铺开。
 */
export function computeDefaultExpandedDirKeys(nodes: readonly RefDocDirNode[]): string[] {
  const keys: string[] = [];
  for (const node of nodes) {
    if (!node.isVirtual && node.children.length > 0) {
      keys.push(node.key);
    }
  }
  return keys;
}

export function isItemInDir(
  item: RefDocBrowserItem,
  selectedDir: string,
  effectiveRootPath?: string | null,
): boolean {
  const dir = selectedDir.trim();
  if (!dir) return true;
  const parsed = computeRelativeDocPath(item.sourcePath, effectiveRootPath);
  if (dir === REF_DOC_MANUAL_KEY) {
    return parsed.isManual;
  }
  if (dir === REF_DOC_ROOT_FILES_KEY) {
    return !parsed.isManual && parsed.dirPath === REF_DOC_ROOT_FILES_KEY;
  }
  if (parsed.isManual || parsed.dirPath === REF_DOC_ROOT_FILES_KEY) {
    return false;
  }
  return parsed.dirPath === dir || parsed.dirPath.startsWith(`${dir}/`);
}

function isPinnedIndexFile(fileName: string): boolean {
  const lower = fileName.toLowerCase();
  return lower === 'readme.md' || lower === 'readme.markdown' || lower === 'index.md';
}

export function filterAndSortRefDocs(
  items: readonly RefDocBrowserItem[],
  options: RefDocFilterOptions,
): RefDocBrowserItem[] {
  const {
    effectiveRootPath,
    selectedDir = '',
    search = '',
    docKind = '',
    origin = '',
    status = '',
    inheritedScopeLevel = '',
    sortBy = 'path',
  } = options;

  const q = search.trim().toLowerCase();
  const normKind = docKind.trim();
  const normOrigin = origin.trim();
  const normStatus = status.trim();
  const normInheritedLevel = inheritedScopeLevel.trim();

  const filtered = items.filter((item) => {
    if (normInheritedLevel && item.effectiveScopeLevel !== normInheritedLevel) {
      return false;
    }
    if (normKind && item.docKind !== normKind) {
      return false;
    }
    if (normOrigin && item.origin !== normOrigin) {
      return false;
    }
    if (normStatus && normStatus !== 'all' && item.status !== normStatus) {
      return false;
    }
    if (selectedDir && !isItemInDir(item, selectedDir, effectiveRootPath)) {
      return false;
    }
    if (q) {
      const parsed = computeRelativeDocPath(item.sourcePath, effectiveRootPath);
      const haystack = [
        item.title,
        parsed.relativePath,
        item.sourcePath,
        item.summaryMd,
        item.sourceScopeLabel,
        item.ownerScopeLabel,
      ]
        .join('\n')
        .toLowerCase();
      if (!haystack.includes(q)) {
        return false;
      }
    }
    return true;
  });

  const sorted = [...filtered];
  sorted.sort((a, b) => {
    if (sortBy === 'updated') {
      const cmp = (b.updatedAt || '').localeCompare(a.updatedAt || '');
      return cmp !== 0 ? cmp : a.title.localeCompare(b.title, 'zh-CN', { numeric: true });
    }
    if (sortBy === 'tokens') {
      const diff = (b.estimatedTokens || 0) - (a.estimatedTokens || 0);
      return diff !== 0 ? diff : a.title.localeCompare(b.title, 'zh-CN', { numeric: true });
    }
    if (sortBy === 'title') {
      return a.title.localeCompare(b.title, 'zh-CN', { numeric: true, sensitivity: 'base' });
    }

    // 默认按路径字典序排序，同目录 README.md / index.md 置顶
    const pa = computeRelativeDocPath(a.sourcePath, effectiveRootPath);
    const pb = computeRelativeDocPath(b.sourcePath, effectiveRootPath);
    if (pa.isManual !== pb.isManual) {
      return pa.isManual ? 1 : -1;
    }
    if (pa.isManual && pb.isManual) {
      return a.title.localeCompare(b.title, 'zh-CN', { numeric: true, sensitivity: 'base' });
    }
    const dirA = pa.dirPath === REF_DOC_ROOT_FILES_KEY ? '' : pa.dirPath;
    const dirB = pb.dirPath === REF_DOC_ROOT_FILES_KEY ? '' : pb.dirPath;
    if (dirA !== dirB) {
      if (!dirA) return -1;
      if (!dirB) return 1;
      return dirA.localeCompare(dirB, 'zh-CN', { numeric: true, sensitivity: 'base' });
    }
    const pinA = isPinnedIndexFile(pa.fileName);
    const pinB = isPinnedIndexFile(pb.fileName);
    if (pinA !== pinB) {
      return pinA ? -1 : 1;
    }
    const fileCmp = pa.fileName.localeCompare(pb.fileName, 'zh-CN', {
      numeric: true,
      sensitivity: 'base',
    });
    return fileCmp !== 0 ? fileCmp : a.id - b.id;
  });

  return sorted;
}

/**
 * 收集在给定目录过滤下命中的全部 doc ID（用于目录树三态勾选）。
 */
export function getDocIdsInDir(
  items: readonly RefDocBrowserItem[],
  dirKey: string,
  effectiveRootPath?: string | null,
): number[] {
  const ids: number[] = [];
  for (const item of items) {
    if (isItemInDir(item, dirKey, effectiveRootPath)) {
      ids.push(item.id);
    }
  }
  return ids;
}
