import React, { useCallback, useEffect, useMemo, useState } from 'react';
import { useLocation, useNavigate, useSearchParams } from 'react-router-dom';
import {
  AlertTriangle,
  Archive,
  ArrowLeft,
  BookOpen,
  ChevronDown,
  ChevronRight,
  Edit3,
  ExternalLink,
  FileText,
  Folder,
  FolderOpen,
  GitBranch,
  Link2,
  Loader2,
  PanelLeftClose,
  PanelLeftOpen,
  Plus,
  RefreshCw,
  RotateCcw,
  Search,
  Trash2,
  Unlink,
} from 'lucide-react';
import { EmptyState, Modal, useConfirm, useToast } from '@code/common';
import { getEffectiveDocRepo, syncScopeDocRepo } from '../api/docRepos';
import {
  deleteRefDocBinding,
  getEffectiveRefDocs,
  getRefDocDetail,
  listRefDocs,
  purgeRefDoc,
  updateRefDoc,
} from '../api/refDocs';
import { getArchTree, listDocTypes } from '../api/repos';
import DocRepoConfigModal from '../components/coverage/DocRepoConfigModal';
import RefDocBindExistingModal from '../components/refdoc/RefDocBindExistingModal';
import RefDocCreateModal, { REF_DOC_KIND_OPTIONS } from '../components/refdoc/RefDocCreateModal';
import SectionMarkdownRenderer from '../components/studio/SectionMarkdownRenderer';
import { useModuleUser } from '../context/ModuleUserContext';
import type {
  ArchTreeNodeVO,
  DocRepoSkippedFileVO,
  DocTypeSummaryVO,
  EffectiveDocRepoVO,
  RefDocKind,
  RefDocScopeLevel,
  ReferenceDocDetailVO,
} from '../types';
import { formatApiError } from '../utils/errorMessages';
import {
  REF_DOC_MANUAL_KEY,
  REF_DOC_ROOT_FILES_KEY,
  buildRefDocDirTree,
  collectAllDirKeys,
  computeDefaultExpandedDirKeys,
  computeRelativeDocPath,
  filterAndSortRefDocs,
  normalizeEffectiveRefDoc,
  normalizeSystemRefDoc,
  type RefDocBrowserItem,
  type RefDocDirNode,
  type RefDocSortMode,
} from '../utils/refDocTreeUtils';
import {
  formatRefDocKindLabel,
  formatRefDocScopeLabel,
  formatRefDocSummaryStaleHint,
  formatRefDocTokenBadge,
} from '../utils/refDocUtils';
import { buildRefDocStudioPath, resolveSafeStudioBackTarget } from '../utils/urlQuery';
import './RefDocLibraryPage.css';

interface FlatScopeOption {
  id: number;
  type: RefDocScopeLevel;
  label: string;
  indentedLabel: string;
  repoId?: number;
  subdirectory: string;
  directCount: number;
  inheritedCount: number;
}

function flattenArchTreeScopeOptions(
  nodes: readonly ArchTreeNodeVO[],
  depth = 0,
  out: FlatScopeOption[] = [],
): FlatScopeOption[] {
  const indent = depth > 0 ? `${'\u3000'.repeat(depth)}└ ` : '';
  for (const node of nodes) {
    const rawName = node.name_cn || node.name_en || node.identifier || `#${node.id}`;
    const typeLabel = formatRefDocScopeLabel(node.type);
    out.push({
      id: node.id,
      type: (node.type as RefDocScopeLevel) || 'module',
      label: rawName,
      indentedLabel: `${indent}[${typeLabel}] ${rawName}`,
      repoId: node.repo_id ?? undefined,
      subdirectory: node.subdirectory || '',
      directCount: node.direct_ref_doc_count ?? 0,
      inheritedCount: node.inherited_ref_doc_count ?? 0,
    });
    if (node.children && node.children.length > 0) {
      flattenArchTreeScopeOptions(node.children, depth + 1, out);
    }
  }
  return out;
}

function formatDirLabel(dirKey: string): string {
  if (!dirKey) return '全部文档';
  if (dirKey === REF_DOC_ROOT_FILES_KEY) return '根目录文档';
  if (dirKey === REF_DOC_MANUAL_KEY) return '手工录入';
  return dirKey;
}

const INHERITED_SCOPE_ORDER: RefDocScopeLevel[] = [
  'system',
  'product',
  'subsystem',
  'group',
  'repo',
  'module',
];

export const RefDocLibraryPage: React.FC = () => {
  const navigate = useNavigate();
  const location = useLocation();
  const [searchParams, setSearchParams] = useSearchParams();
  const { isEmbedded } = useModuleUser();
  const { showToast } = useToast();
  const confirm = useConfirm();

  const backTarget = useMemo(
    () => resolveSafeStudioBackTarget(location.state, isEmbedded),
    [location.state, isEmbedded],
  );

  // URL 同步状态
  const rawScopeParam = (searchParams.get('scope') || '').trim().toLowerCase();
  const rawArchIdParam = Number.parseInt(searchParams.get('arch_element_id') || '', 10);
  const activeArchId =
    rawScopeParam !== 'system' && Number.isFinite(rawArchIdParam) && rawArchIdParam > 0
      ? rawArchIdParam
      : undefined;
  const activeScopeMode: 'system' | 'arch' = activeArchId ? 'arch' : 'system';
  const activeTab: 'direct' | 'inherited' =
    searchParams.get('tab') === 'inherited' ? 'inherited' : 'direct';
  const selectedDir = (searchParams.get('dir') || '').trim();
  const rawDocIdParam = Number.parseInt(searchParams.get('doc') || '', 10);
  const selectedDocId =
    Number.isFinite(rawDocIdParam) && rawDocIdParam > 0 ? rawDocIdParam : null;

  // 基础元数据
  const [docTypes, setDocTypes] = useState<DocTypeSummaryVO[]>([]);
  const [scopeOptions, setScopeOptions] = useState<FlatScopeOption[]>([]);
  const [systemRefCountHint, setSystemRefCountHint] = useState<number>(0);

  // 数据状态
  const [loadingList, setLoadingList] = useState<boolean>(false);
  const [rawItems, setRawItems] = useState<RefDocBrowserItem[]>([]);
  const [totalServerCount, setTotalServerCount] = useState<number>(0);
  const [effectiveDocRepo, setEffectiveDocRepo] = useState<EffectiveDocRepoVO | null>(null);
  const [syncingDocRepo, setSyncingDocRepo] = useState<boolean>(false);
  const [lastSkippedFiles, setLastSkippedFiles] = useState<DocRepoSkippedFileVO[]>([]);
  const [skippedModalOpen, setSkippedModalOpen] = useState<boolean>(false);

  // 过滤器与布局
  const [searchInput, setSearchInput] = useState<string>('');
  const [docKindFilter, setDocKindFilter] = useState<string>('');
  const [originFilter, setOriginFilter] = useState<string>('');
  const [statusFilter, setStatusFilter] = useState<string>('all');
  const [inheritedLevelFilter, setInheritedLevelFilter] = useState<string>('');
  const [sortBy, setSortBy] = useState<RefDocSortMode>('path');
  const [treeCollapsed, setTreeCollapsed] = useState<boolean>(false);
  const [expandedDirs, setExpandedDirs] = useState<Set<string>>(new Set());

  // 弹窗
  const [docRepoModalOpen, setDocRepoModalOpen] = useState<boolean>(false);
  const [createModalOpen, setCreateModalOpen] = useState<boolean>(false);
  const [bindModalOpen, setBindModalOpen] = useState<boolean>(false);

  // 右栏详情与快速编辑
  const [detailDoc, setDetailDoc] = useState<ReferenceDocDetailVO | null>(null);
  const [loadingDetail, setLoadingDetail] = useState<boolean>(false);
  const [selectedSectionId, setSelectedSectionId] = useState<string>('');
  const [editing, setEditing] = useState<boolean>(false);
  const [editTitle, setEditTitle] = useState<string>('');
  const [editKind, setEditKind] = useState<RefDocKind>('arch_design');
  const [editSummary, setEditSummary] = useState<string>('');
  const [editContent, setEditContent] = useState<string>('');
  const [editTermsRaw, setEditTermsRaw] = useState<string>('');
  const [editConfirmRedact, setEditConfirmRedact] = useState<boolean>(false);
  const [submitting, setSubmitting] = useState<boolean>(false);

  const updateQuery = useCallback(
    (patch: Record<string, string | undefined>, replace = true) => {
      setSearchParams(
        (prev) => {
          const next = new URLSearchParams(prev);
          for (const [k, v] of Object.entries(patch)) {
            if (v && v.trim()) {
              next.set(k, v.trim());
            } else {
              next.delete(k);
            }
          }
          return next;
        },
        { replace },
      );
    },
    [setSearchParams],
  );

  // 加载 DocType 与架构树作用域选项
  const loadScopeMetadata = useCallback(async () => {
    try {
      const [dtRes, treeRes] = await Promise.all([listDocTypes(true), getArchTree({})]);
      setDocTypes(dtRes || []);
      setScopeOptions(flattenArchTreeScopeOptions(treeRes.nodes || []));
      setSystemRefCountHint(treeRes.summary?.system_ref_doc_count ?? 0);
    } catch (err: unknown) {
      showToast(formatApiError(err, '加载架构作用域元数据失败').message, 'error');
    }
  }, [showToast]);

  useEffect(() => {
    void loadScopeMetadata();
  }, [loadScopeMetadata]);

  const activeScopeMeta = useMemo(() => {
    if (activeScopeMode === 'system') {
      return {
        scopeLevel: 'system' as RefDocScopeLevel,
        archElementId: undefined,
        repoId: undefined,
        subdirectory: '',
        label: '全系统全局参考文档库',
      };
    }
    const found = scopeOptions.find((opt) => opt.id === activeArchId);
    return {
      scopeLevel: found?.type ?? ('module' as RefDocScopeLevel),
      archElementId: activeArchId,
      repoId: found?.repoId,
      subdirectory: found?.subdirectory ?? '',
      label: found?.label ?? `架构节点 #${activeArchId}`,
    };
  }, [activeScopeMode, activeArchId, scopeOptions]);

  // 加载当前作用域完整文档列表
  const loadDocs = useCallback(async () => {
    setLoadingList(true);
    try {
      if (activeScopeMode === 'system') {
        const res = await listRefDocs({
          scope_level: 'system',
          status: 'all',
          all: true,
        });
        const items = (res.items || []).map(normalizeSystemRefDoc);
        setRawItems(items);
        setTotalServerCount(res.total ?? items.length);
        setSystemRefCountHint(res.total ?? items.length);
      } else if (activeArchId) {
        const eff = await getEffectiveRefDocs({ arch_element_id: activeArchId });
        const items = (eff.items || []).map(normalizeEffectiveRefDoc);
        setRawItems(items);
        setTotalServerCount(eff.total_count ?? items.length);
      }
    } catch (err: unknown) {
      setRawItems([]);
      setTotalServerCount(0);
      showToast(formatApiError(err, '加载参考文档失败').message, 'error');
    } finally {
      setLoadingList(false);
    }
  }, [activeScopeMode, activeArchId, showToast]);

  const loadDocRepo = useCallback(async () => {
    try {
      const effRepo = await getEffectiveDocRepo({
        scope_level: activeScopeMeta.scopeLevel,
        arch_element_id: activeScopeMeta.archElementId,
      });
      setEffectiveDocRepo(effRepo);
    } catch (err: unknown) {
      setEffectiveDocRepo(null);
      showToast(formatApiError(err, '加载文档仓配置失败').message, 'error');
    }
  }, [activeScopeMeta.scopeLevel, activeScopeMeta.archElementId, showToast]);

  useEffect(() => {
    setLastSkippedFiles([]);
    setInheritedLevelFilter('');
    setEditing(false);
    setEditConfirmRedact(false);
    void loadDocs();
    void loadDocRepo();
  }, [loadDocs, loadDocRepo]);

  // 区分本层文档与上级继承
  const directItems = useMemo(
    () => (activeScopeMode === 'system' ? rawItems : rawItems.filter((it) => !it.isInherited)),
    [activeScopeMode, rawItems],
  );
  const inheritedItems = useMemo(
    () => (activeScopeMode === 'system' ? [] : rawItems.filter((it) => it.isInherited)),
    [activeScopeMode, rawItems],
  );

  const tabBaseItems =
    activeScopeMode === 'system' || activeTab === 'direct' ? directItems : inheritedItems;

  const inheritedLevelCounts = useMemo(() => {
    const map = new Map<RefDocScopeLevel, number>();
    for (const it of inheritedItems) {
      map.set(it.effectiveScopeLevel, (map.get(it.effectiveScopeLevel) ?? 0) + 1);
    }
    return INHERITED_SCOPE_ORDER.filter((lvl) => (map.get(lvl) ?? 0) > 0).map((lvl) => ({
      level: lvl,
      label: formatRefDocScopeLabel(lvl),
      count: map.get(lvl) ?? 0,
    }));
  }, [inheritedItems]);

  const effectiveRootPath =
    activeScopeMode === 'arch' && activeTab === 'inherited'
      ? ''
      : effectiveDocRepo?.effective_root_path || '';

  // 非目录维度的前置过滤（驱动目录树动态收缩）
  const facetFilteredItems = useMemo(
    () =>
      filterAndSortRefDocs(tabBaseItems, {
        effectiveRootPath,
        search: searchInput,
        docKind: docKindFilter,
        origin: originFilter,
        status: activeScopeMode === 'system' ? statusFilter : 'all',
        inheritedScopeLevel: activeTab === 'inherited' ? inheritedLevelFilter : '',
        sortBy,
      }),
    [
      tabBaseItems,
      effectiveRootPath,
      searchInput,
      docKindFilter,
      originFilter,
      statusFilter,
      activeScopeMode,
      activeTab,
      inheritedLevelFilter,
      sortBy,
    ],
  );

  const dirTree = useMemo(
    () => buildRefDocDirTree(facetFilteredItems, effectiveRootPath),
    [facetFilteredItems, effectiveRootPath],
  );

  // 搜索时自动展开全部命中目录；常态默认展开一级目录
  useEffect(() => {
    if (searchInput.trim()) {
      setExpandedDirs(new Set(collectAllDirKeys(dirTree)));
    } else {
      setExpandedDirs(new Set(computeDefaultExpandedDirKeys(dirTree)));
    }
  }, [searchInput, activeScopeMode, activeArchId, activeTab, dirTree]);

  // 最终中栏可见文档列表
  const visibleItems = useMemo(
    () =>
      filterAndSortRefDocs(facetFilteredItems, {
        effectiveRootPath,
        selectedDir,
        sortBy,
      }),
    [facetFilteredItems, effectiveRootPath, selectedDir, sortBy],
  );

  const visibleTokensSum = useMemo(
    () => visibleItems.reduce((acc, it) => acc + Math.max(0, it.estimatedTokens || 0), 0),
    [visibleItems],
  );

  // 自动选中当前列表首篇文档
  useEffect(() => {
    if (loadingList) return;
    if (visibleItems.length === 0) {
      if (selectedDocId !== null) {
        setDetailDoc(null);
      }
      return;
    }
    const stillVisible =
      selectedDocId !== null && visibleItems.some((it) => it.id === selectedDocId);
    if (!stillVisible) {
      updateQuery({ doc: String(visibleItems[0].id) }, true);
    }
  }, [loadingList, visibleItems, selectedDocId, updateQuery]);

  // 加载右栏文档详情
  useEffect(() => {
    if (!selectedDocId) {
      setDetailDoc(null);
      return;
    }
    let active = true;
    setLoadingDetail(true);
    setEditing(false);
    setEditConfirmRedact(false);
    setSelectedSectionId('');
    void getRefDocDetail(selectedDocId)
      .then((res) => {
        if (!active) return;
        setDetailDoc(res);
        setEditTitle(res.title);
        setEditKind(res.doc_kind);
        setEditSummary(res.summary_md || '');
        setEditContent(res.content_md || '');
        setEditTermsRaw((res.declared_terms || []).join(', '));
      })
      .catch((err: unknown) => {
        if (!active) return;
        setDetailDoc(null);
        showToast(formatApiError(err, '读取参考文档详情失败').message, 'error');
      })
      .finally(() => {
        if (active) setLoadingDetail(false);
      });
    return () => {
      active = false;
    };
  }, [selectedDocId, showToast]);

  const activeBrowserItem = useMemo(
    () => visibleItems.find((it) => it.id === selectedDocId) ?? null,
    [visibleItems, selectedDocId],
  );

  const hasActiveFilters = Boolean(
    searchInput.trim() ||
      docKindFilter ||
      originFilter ||
      (activeScopeMode === 'system' && statusFilter !== 'all') ||
      inheritedLevelFilter ||
      selectedDir,
  );

  const handleResetFilters = () => {
    setSearchInput('');
    setDocKindFilter('');
    setOriginFilter('');
    setStatusFilter('all');
    setInheritedLevelFilter('');
    updateQuery({ dir: undefined }, true);
  };

  const handleScopeChange = (rawVal: string) => {
    if (rawVal === 'system') {
      updateQuery(
        { scope: 'system', arch_element_id: undefined, tab: undefined, dir: undefined, doc: undefined },
        false,
      );
      return;
    }
    updateQuery(
      { scope: 'arch', arch_element_id: rawVal, tab: 'direct', dir: undefined, doc: undefined },
      false,
    );
  };

  const handleSyncFromGit = async () => {
    setSyncingDocRepo(true);
    try {
      const res = await syncScopeDocRepo({
        scope_level: activeScopeMeta.scopeLevel,
        arch_element_id: activeScopeMeta.archElementId,
      });
      setLastSkippedFiles(res.skipped_files || []);
      const skipNote =
        res.skipped_files.length > 0 ? `，跳过 ${res.skipped_files.length} 个文件` : '';
      showToast(
        `Git 同步完成（${res.branch}@${res.commit_sha.slice(0, 7)}）：新增 ${res.created_count} / 更新 ${res.updated_count} / 不变 ${res.unchanged_count} / 归档 ${res.archived_count}${skipNote}`,
        res.skipped_files.length > 0 ? 'warning' : 'success',
      );
      await Promise.all([loadDocs(), loadDocRepo(), loadScopeMetadata()]);
    } catch (err: unknown) {
      const formatted = formatApiError(err, '从 Git 同步文档失败');
      showToast(`${formatted.title}：${formatted.message}`, 'error');
    } finally {
      setSyncingDocRepo(false);
    }
  };

  const handleSaveEdit = async (redactAndSave: boolean) => {
    if (!detailDoc || submitting) return;
    setSubmitting(true);
    try {
      const terms = editTermsRaw
        .split(/[,，\n]/)
        .map((s) => s.trim())
        .filter(Boolean);
      const updated = await updateRefDoc(detailDoc.id, {
        expected_version: detailDoc.current_version,
        title: editTitle.trim(),
        doc_kind: editKind,
        summary_md: editSummary.trim(),
        content_md: editContent,
        declared_terms: terms,
        redact_and_save: redactAndSave,
      });
      setDetailDoc(updated);
      setEditing(false);
      setEditConfirmRedact(false);
      showToast(`已保存更新至 v${updated.current_version}`, 'success');
      await loadDocs();
    } catch (err: unknown) {
      const formatted = formatApiError(err, '更新参考文档失败');
      if (formatted.code === 'SECRET_CONFIRM_REQUIRED') {
        setEditConfirmRedact(true);
        showToast(formatted.message, 'warning');
      } else {
        showToast(`${formatted.title}：${formatted.message}`, 'error');
      }
    } finally {
      setSubmitting(false);
    }
  };

  const handleToggleStatus = async (doc: ReferenceDocDetailVO) => {
    const nextStatus = doc.status === 'active' ? 'archived' : 'active';
    setSubmitting(true);
    try {
      const updated = await updateRefDoc(doc.id, {
        expected_version: doc.current_version,
        status: nextStatus,
      });
      setDetailDoc(updated);
      showToast(nextStatus === 'archived' ? '参考文档已归档' : '参考文档已恢复活跃', 'success');
      await Promise.all([loadDocs(), loadScopeMetadata()]);
    } catch (err: unknown) {
      showToast(formatApiError(err, '切换状态失败').message, 'error');
    } finally {
      setSubmitting(false);
    }
  };

  const handlePurge = async (doc: ReferenceDocDetailVO) => {
    const ok = await confirm({
      title: '彻底删除已归档参考文档',
      content: `将永久清理「${doc.title}」的元数据与全部历史磁盘版本，不可恢复。确定继续？`,
      confirmText: '确认永久删除',
      cancelText: '取消',
      type: 'danger',
    });
    if (!ok) return;
    setSubmitting(true);
    try {
      await purgeRefDoc(doc.id);
      showToast('已彻底清理参考文档', 'success');
      setDetailDoc(null);
      updateQuery({ doc: undefined }, true);
      await Promise.all([loadDocs(), loadScopeMetadata()]);
    } catch (err: unknown) {
      showToast(formatApiError(err, '删除失败').message, 'error');
    } finally {
      setSubmitting(false);
    }
  };

  const handleUnbind = async (item: RefDocBrowserItem) => {
    if (!item.bindingId) return;
    const ok = await confirm({
      title: '解除消费绑定',
      content: `确定从当前作用域解绑参考文档「${item.title}」吗？（文档本体不会被删除）`,
      confirmText: '确认解绑',
      cancelText: '取消',
      type: 'warning',
    });
    if (!ok) return;
    try {
      await deleteRefDocBinding(item.id, item.bindingId);
      showToast('已解除绑定', 'success');
      updateQuery({ doc: undefined }, true);
      await Promise.all([loadDocs(), loadScopeMetadata()]);
    } catch (err: unknown) {
      const formatted = formatApiError(err, '解除绑定失败');
      showToast(`${formatted.title}：${formatted.message}`, 'error');
    }
  };

  const toggleDirExpand = (key: string) => {
    setExpandedDirs((prev) => {
      const next = new Set(prev);
      if (next.has(key)) {
        next.delete(key);
      } else {
        next.add(key);
      }
      return next;
    });
  };

  const renderDirNodes = (nodes: readonly RefDocDirNode[]) =>
    nodes.map((node) => {
      const hasChildren = node.children.length > 0;
      const isExpanded = expandedDirs.has(node.key);
      const isActive = selectedDir === node.key;
      return (
        <React.Fragment key={node.key}>
          <button
            type="button"
            className={`code-archdoc-reflib-tree-row ${isActive ? 'code-archdoc-reflib-tree-row--active' : ''}`}
            style={{ paddingLeft: `${0.45 + node.depth * 0.85}rem` }}
            onClick={() => {
              updateQuery({ dir: node.key, doc: undefined }, true);
              if (hasChildren && !isExpanded) {
                toggleDirExpand(node.key);
              }
            }}
            title={`${node.key}（${node.totalCount} 篇 · ${formatRefDocTokenBadge(node.totalTokens)}）`}
          >
            <span
              className="code-archdoc-reflib-tree-chevron"
              onClick={(e) => {
                if (!hasChildren) return;
                e.stopPropagation();
                toggleDirExpand(node.key);
              }}
            >
              {hasChildren ? (
                isExpanded ? <ChevronDown size={13} /> : <ChevronRight size={13} />
              ) : null}
            </span>
            {node.isVirtual ? (
              <FileText size={14} className="code-archdoc-reflib-tree-icon" />
            ) : isExpanded && hasChildren ? (
              <FolderOpen size={14} className="code-archdoc-reflib-tree-icon" />
            ) : (
              <Folder size={14} className="code-archdoc-reflib-tree-icon" />
            )}
            <span className="code-archdoc-reflib-tree-name">{node.name}</span>
            <span className="code-archdoc-reflib-tree-count">{node.totalCount}</span>
          </button>
          {hasChildren && isExpanded && renderDirNodes(node.children)}
        </React.Fragment>
      );
    });

  const activeTocNode = detailDoc?.toc?.find((n) => n.section_id === selectedSectionId) ?? null;
  const displayMarkdown = useMemo(() => {
    if (!detailDoc?.content_md) return '';
    if (!activeTocNode) return detailDoc.content_md;
    const lines = detailDoc.content_md.split('\n');
    const startIdx = Math.max(0, activeTocNode.start_line - 1);
    const endIdx = Math.min(lines.length, activeTocNode.end_line);
    if (startIdx >= lines.length || endIdx <= startIdx) {
      return detailDoc.content_md;
    }
    return lines.slice(startIdx, endIdx).join('\n');
  }, [detailDoc, activeTocNode]);

  const currentSelectValue = activeScopeMode === 'system' ? 'system' : String(activeArchId ?? '');

  return (
    <div className={`code-archdoc-reflib ${isEmbedded ? 'code-archdoc-reflib--embedded' : ''}`}>
      {/* 顶部工作栏 */}
      <header className="code-archdoc-reflib-topbar">
        <div className="code-archdoc-reflib-topbar-left">
          <button
            type="button"
            className="btn btn-secondary btn-small"
            onClick={() => navigate(backTarget.path)}
          >
            <ArrowLeft size={14} />
            <span>{backTarget.label}</span>
          </button>

          <span className="code-archdoc-reflib-title-group">
            <BookOpen size={16} />
            <span>参考文档库</span>
          </span>

          <select
            className="code-select code-select--sm code-archdoc-reflib-scope-select"
            value={currentSelectValue}
            onChange={(e) => handleScopeChange(e.target.value)}
            aria-label="切换参考文档作用域"
          >
            <option value="system">全系统全局参考文档库 ({systemRefCountHint})</option>
            {scopeOptions.map((opt) => (
              <option key={opt.id} value={String(opt.id)}>
                {opt.indentedLabel} ({opt.directCount}
                {opt.inheritedCount > 0 ? `+${opt.inheritedCount}` : ''})
              </option>
            ))}
          </select>

          <div
            className="code-archdoc-reflib-repo-pill"
            title={
              effectiveDocRepo?.configured
                ? `${effectiveDocRepo.repo_name} · ${effectiveDocRepo.effective_branch} /${effectiveDocRepo.effective_root_path}`
                : '尚未绑定 Git 文档仓'
            }
          >
            <GitBranch size={13} />
            {effectiveDocRepo?.configured ? (
              <>
                <strong>{effectiveDocRepo.repo_name}</strong>
                <span>· {effectiveDocRepo.effective_branch}</span>
                {effectiveDocRepo.effective_root_path && (
                  <code className="code-archdoc-mono">/{effectiveDocRepo.effective_root_path}</code>
                )}
                {effectiveDocRepo.last_sync_status === 'success' &&
                  effectiveDocRepo.last_synced_commit && (
                    <span className="code-badge code-badge--success">
                      {effectiveDocRepo.last_synced_commit.slice(0, 7)}
                    </span>
                  )}
                {effectiveDocRepo.last_sync_status === 'failed' && (
                  <span
                    className="code-badge code-badge--danger"
                    title={effectiveDocRepo.last_sync_error}
                  >
                    同步失败
                  </span>
                )}
              </>
            ) : (
              <span>未绑定 Git 文档仓</span>
            )}
          </div>

          {lastSkippedFiles.length > 0 && (
            <button
              type="button"
              className="code-archdoc-ghost-btn"
              onClick={() => setSkippedModalOpen(true)}
            >
              <AlertTriangle size={13} />
              <span>跳过明细 ({lastSkippedFiles.length})</span>
            </button>
          )}
        </div>

        <div className="code-archdoc-reflib-topbar-right">
          {effectiveDocRepo?.can_sync && effectiveDocRepo.configured && (
            <button
              type="button"
              className="btn btn-secondary btn-small"
              disabled={syncingDocRepo}
              onClick={() => void handleSyncFromGit()}
            >
              <RefreshCw size={13} className={syncingDocRepo ? 'code-archdoc-spin' : ''} />
              <span>从 Git 同步</span>
            </button>
          )}
          {effectiveDocRepo?.can_configure && (
            <button
              type="button"
              className="btn btn-secondary btn-small"
              onClick={() => setDocRepoModalOpen(true)}
            >
              <span>{effectiveDocRepo.has_explicit_binding ? '管理文档仓' : '配置文档仓'}</span>
            </button>
          )}
          {activeScopeMode === 'arch' && (
            <button
              type="button"
              className="btn btn-secondary btn-small"
              onClick={() => setBindModalOpen(true)}
            >
              <Link2 size={13} />
              <span>关联已有文档</span>
            </button>
          )}
          <button
            type="button"
            className="btn btn-primary btn-small"
            onClick={() => setCreateModalOpen(true)}
          >
            <Plus size={14} />
            <span>新建参考文档</span>
          </button>
        </div>
      </header>

      {/* 次级 Tab 与过滤条 */}
      <div className="code-archdoc-reflib-filterbar">
        <div className="code-archdoc-reflib-filter-left">
          {activeScopeMode === 'arch' && (
            <div className="code-archdoc-reflib-tabs">
              <button
                type="button"
                className={`code-archdoc-reflib-tab ${activeTab === 'direct' ? 'code-archdoc-reflib-tab--active' : ''}`}
                onClick={() => {
                  setInheritedLevelFilter('');
                  updateQuery({ tab: 'direct', dir: undefined, doc: undefined }, true);
                }}
              >
                本层文档 ({directItems.length})
              </button>
              <button
                type="button"
                className={`code-archdoc-reflib-tab ${activeTab === 'inherited' ? 'code-archdoc-reflib-tab--active' : ''}`}
                onClick={() => {
                  updateQuery({ tab: 'inherited', dir: undefined, doc: undefined }, true);
                }}
              >
                上级继承 ({inheritedItems.length})
              </button>
            </div>
          )}

          {activeScopeMode === 'arch' && activeTab === 'inherited' && inheritedLevelCounts.length > 0 && (
            <div className="code-archdoc-reflib-scope-pills">
              <button
                type="button"
                className={`code-archdoc-reflib-scope-pill ${!inheritedLevelFilter ? 'code-archdoc-reflib-scope-pill--active' : ''}`}
                onClick={() => {
                  setInheritedLevelFilter('');
                  updateQuery({ dir: undefined, doc: undefined }, true);
                }}
              >
                全部继承 ({inheritedItems.length})
              </button>
              {inheritedLevelCounts.map((grp) => (
                <button
                  key={grp.level}
                  type="button"
                  className={`code-archdoc-reflib-scope-pill ${inheritedLevelFilter === grp.level ? 'code-archdoc-reflib-scope-pill--active' : ''}`}
                  onClick={() => {
                    setInheritedLevelFilter(grp.level);
                    updateQuery({ dir: undefined, doc: undefined }, true);
                  }}
                >
                  {grp.label} ({grp.count})
                </button>
              ))}
            </div>
          )}

          <div className="code-archdoc-reflib-search-wrap">
            <Search size={14} className="code-archdoc-reflib-search-icon" />
            <input
              type="text"
              className="code-input code-archdoc-reflib-search-input"
              value={searchInput}
              onChange={(e) => setSearchInput(e.target.value)}
              placeholder="搜索标题、目录路径或摘要..."
              aria-label="搜索参考文档"
            />
          </div>
        </div>

        <div className="code-archdoc-reflib-filter-right">
          <select
            className="code-select code-select--sm"
            value={docKindFilter}
            onChange={(e) => setDocKindFilter(e.target.value)}
            aria-label="按分类筛选"
          >
            <option value="">全部分类</option>
            {REF_DOC_KIND_OPTIONS.map((opt) => (
              <option key={opt.value} value={opt.value}>
                {opt.label}
              </option>
            ))}
          </select>

          <select
            className="code-select code-select--sm"
            value={originFilter}
            onChange={(e) => setOriginFilter(e.target.value)}
            aria-label="按来源筛选"
          >
            <option value="">全部来源</option>
            <option value="git_synced">Git 同步</option>
            <option value="manual">手工录入</option>
          </select>

          {activeScopeMode === 'system' && (
            <select
              className="code-select code-select--sm"
              value={statusFilter}
              onChange={(e) => setStatusFilter(e.target.value)}
              aria-label="按状态筛选"
            >
              <option value="all">全部状态</option>
              <option value="active">活跃</option>
              <option value="archived">已归档</option>
            </select>
          )}

          <select
            className="code-select code-select--sm"
            value={sortBy}
            onChange={(e) => setSortBy(e.target.value as RefDocSortMode)}
            aria-label="排序方式"
          >
            <option value="path">按目录路径</option>
            <option value="updated">按最近更新</option>
            <option value="tokens">按 Token 大小</option>
            <option value="title">按标题字典序</option>
          </select>

          {hasActiveFilters && (
            <button
              type="button"
              className="code-archdoc-ghost-btn"
              onClick={handleResetFilters}
            >
              <RotateCcw size={13} />
              <span>重置</span>
            </button>
          )}

          <span className="code-archdoc-reflib-stat">
            共 {visibleItems.length} / {tabBaseItems.length} 篇
            {activeScopeMode === 'system' && totalServerCount > tabBaseItems.length
              ? `（库内总计 ${totalServerCount}）`
              : ''}{' '}
            · 约 {formatRefDocTokenBadge(visibleTokensSum)}
          </span>
        </div>
      </div>

      {/* 三栏主体 */}
      <div
        className={`code-archdoc-reflib-grid ${treeCollapsed ? 'code-archdoc-reflib-grid--tree-collapsed' : ''}`}
      >
        {/* 左栏：目录树 */}
        {!treeCollapsed && (
          <aside className="code-archdoc-reflib-pane">
            <div className="code-archdoc-reflib-pane-head">
              <span>目录导航</span>
              <div className="flex-center gap-xs">
                <button
                  type="button"
                  className="code-archdoc-reflib-icon-action"
                  onClick={() => setExpandedDirs(new Set(collectAllDirKeys(dirTree)))}
                >
                  展开
                </button>
                <button
                  type="button"
                  className="code-archdoc-reflib-icon-action"
                  onClick={() => setExpandedDirs(new Set())}
                >
                  折叠
                </button>
                <button
                  type="button"
                  className="code-archdoc-reflib-icon-action"
                  onClick={() => setTreeCollapsed(true)}
                  title="收起目录栏"
                >
                  <PanelLeftClose size={14} />
                </button>
              </div>
            </div>
            <div className="code-archdoc-reflib-pane-scroll">
              <div className="code-archdoc-reflib-tree">
                <button
                  type="button"
                  className={`code-archdoc-reflib-tree-row ${!selectedDir ? 'code-archdoc-reflib-tree-row--active' : ''}`}
                  onClick={() => updateQuery({ dir: undefined, doc: undefined }, true)}
                >
                  <span className="code-archdoc-reflib-tree-chevron" />
                  <BookOpen size={14} className="code-archdoc-reflib-tree-icon" />
                  <span className="code-archdoc-reflib-tree-name">全部文档</span>
                  <span className="code-archdoc-reflib-tree-count">{facetFilteredItems.length}</span>
                </button>
                {renderDirNodes(dirTree)}
              </div>
            </div>
          </aside>
        )}

        {/* 中栏：紧凑文档列表 */}
        <section className="code-archdoc-reflib-pane">
          <div className="code-archdoc-reflib-pane-head">
            <div className="flex-center gap-xs code-archdoc-reflib-dir-crumb">
              {treeCollapsed && (
                <button
                  type="button"
                  className="code-archdoc-reflib-icon-action"
                  onClick={() => setTreeCollapsed(false)}
                  title="展开目录栏"
                >
                  <PanelLeftOpen size={14} />
                </button>
              )}
              <span title={formatDirLabel(selectedDir)}>{formatDirLabel(selectedDir)}</span>
            </div>
            <span className="code-archdoc-reflib-tree-count">{visibleItems.length}</span>
          </div>

          <div className="code-archdoc-reflib-pane-scroll">
            {loadingList ? (
              <div className="code-archdoc-loading">
                <Loader2 size={16} className="code-archdoc-spin" />
                <span>正在加载参考文档...</span>
              </div>
            ) : visibleItems.length === 0 ? (
              <EmptyState
                type="data"
                title="当前筛选下无参考文档"
                description={
                  hasActiveFilters
                    ? '可清空关键词或切换其他目录与分类筛选。'
                    : '点击右上角「新建参考文档」或绑定 Git 文档仓执行同步。'
                }
              />
            ) : (
              <div className="code-archdoc-reflib-doclist">
                {visibleItems.map((it) => {
                  const isActive = it.id === selectedDocId;
                  const parsed = computeRelativeDocPath(it.sourcePath, effectiveRootPath);
                  const pathDisplay = parsed.isManual ? '手工录入' : parsed.relativePath;
                  return (
                    <button
                      key={`${it.id}-${it.bindingId ?? 'sys'}`}
                      type="button"
                      className={`code-archdoc-reflib-docrow ${isActive ? 'code-archdoc-reflib-docrow--active' : ''}`}
                      onClick={() => updateQuery({ doc: String(it.id) }, true)}
                      title={it.summaryMd || it.title}
                    >
                      <div className="code-archdoc-reflib-docrow-top">
                        <span className="code-archdoc-reflib-docrow-title">{it.title}</span>
                        <span className="code-archdoc-reflib-docrow-nums">
                          <span className="code-archdoc-mono">v{it.currentVersion}</span>
                          <span>{formatRefDocTokenBadge(it.estimatedTokens)}</span>
                        </span>
                      </div>
                      <div className="code-archdoc-reflib-docrow-bottom">
                        <span className="code-archdoc-reflib-docrow-path">{pathDisplay}</span>
                        <span className="code-badge code-badge--muted">
                          {formatRefDocKindLabel(it.docKind)}
                        </span>
                        {it.isInherited && (
                          <span className="code-badge code-badge--purple">
                            {formatRefDocScopeLabel(it.effectiveScopeLevel)}
                          </span>
                        )}
                        {it.origin === 'git_synced' && (
                          <span className="code-badge code-badge--primary">Git</span>
                        )}
                        {it.status === 'archived' && (
                          <span className="code-badge code-badge--warning">已归档</span>
                        )}
                      </div>
                    </button>
                  );
                })}
              </div>
            )}
          </div>
        </section>

        {/* 右栏：Markdown 实时预览与快捷操作 */}
        <main className="code-archdoc-reflib-pane code-archdoc-reflib-pane--preview">
          {!selectedDocId ? (
            <div className="code-archdoc-reflib-pane-scroll code-archdoc-reflib-pane-scroll--preview">
              <EmptyState
                type="data"
                title="请选择一篇参考文档"
                description="在左侧目录树定位子目录，并从中间列表中点击任意文档查看正文与大纲。"
              />
            </div>
          ) : loadingDetail ? (
            <div className="code-archdoc-loading">
              <Loader2 size={16} className="code-archdoc-spin" />
              <span>正在加载参考文档正文...</span>
            </div>
          ) : detailDoc ? (
            <>
              <div className="code-archdoc-reflib-preview-head">
                <div className="code-archdoc-reflib-preview-title-row">
                  <h2 className="code-archdoc-reflib-preview-title">{detailDoc.title}</h2>
                  <div className="code-archdoc-reflib-preview-badges">
                    <span className="code-badge code-badge--muted">
                      {formatRefDocKindLabel(detailDoc.doc_kind)}
                    </span>
                    <span className="code-archdoc-mono">v{detailDoc.viewing_version}</span>
                    <span className="code-badge code-badge--info">
                      {formatRefDocTokenBadge(detailDoc.estimated_tokens)}
                    </span>
                    {detailDoc.origin === 'git_synced' && (
                      <span className="code-badge code-badge--primary">Git 同步</span>
                    )}
                    {detailDoc.status === 'archived' && (
                      <span className="code-badge code-badge--warning">已归档</span>
                    )}
                  </div>
                </div>

                <div className="code-archdoc-reflib-preview-meta">
                  <span>主归属：{detailDoc.owner_scope_label}</span>
                  <span>· SHA256: {detailDoc.content_sha256.slice(0, 12)}</span>
                  {detailDoc.source_path && (
                    <code className="code-archdoc-mono">
                      {detailDoc.source_repo_name ? `${detailDoc.source_repo_name}:` : ''}
                      {detailDoc.source_path}
                      {detailDoc.source_commit_sha ? `@${detailDoc.source_commit_sha.slice(0, 7)}` : ''}
                    </code>
                  )}
                  {detailDoc.last_mr_url && (
                    <a
                      href={detailDoc.last_mr_url}
                      target="_blank"
                      rel="noreferrer"
                      className="code-archdoc-refdoc-link"
                    >
                      <ExternalLink size={12} /> MR !{detailDoc.last_mr_iid}
                    </a>
                  )}
                </div>

                {detailDoc.summary_stale && (
                  <div className="code-archdoc-alert code-archdoc-alert--warning">
                    <AlertTriangle size={14} />
                    <span>
                      {formatRefDocSummaryStaleHint(
                        detailDoc.summary_for_version,
                        detailDoc.current_version,
                      )}
                    </span>
                  </div>
                )}

                {!editing && (
                  <div className="code-archdoc-reflib-preview-actions">
                    <button
                      type="button"
                      className={
                        detailDoc.can_edit
                          ? 'btn btn-primary btn-small'
                          : 'btn btn-secondary btn-small'
                      }
                      onClick={() =>
                        navigate(buildRefDocStudioPath(isEmbedded, detailDoc.id), {
                          state: {
                            from: `${location.pathname}${location.search}`,
                            fromLabel: '参考文档库',
                          },
                        })
                      }
                    >
                      <ExternalLink size={13} />
                      <span>{detailDoc.can_edit ? '进入工作台精修' : '工作台浏览'}</span>
                    </button>

                    {detailDoc.can_edit && (
                      <>
                        <button
                          type="button"
                          className="btn btn-secondary btn-small"
                          onClick={() => setEditing(true)}
                        >
                          <Edit3 size={13} />
                          <span>快速编辑</span>
                        </button>
                        <button
                          type="button"
                          className="btn btn-secondary btn-small"
                          disabled={submitting}
                          onClick={() => void handleToggleStatus(detailDoc)}
                        >
                          {detailDoc.status === 'active' ? (
                            <Archive size={13} />
                          ) : (
                            <RotateCcw size={13} />
                          )}
                          <span>{detailDoc.status === 'active' ? '归档' : '恢复活跃'}</span>
                        </button>
                        {detailDoc.status === 'archived' && (
                          <button
                            type="button"
                            className="code-archdoc-ghost-btn code-archdoc-ghost-btn--danger"
                            disabled={submitting}
                            onClick={() => void handlePurge(detailDoc)}
                          >
                            <Trash2 size={13} />
                            <span>永久清理</span>
                          </button>
                        )}
                      </>
                    )}

                    {activeBrowserItem?.canUnbind && (
                      <button
                        type="button"
                        className="btn btn-secondary btn-small"
                        onClick={() => void handleUnbind(activeBrowserItem)}
                      >
                        <Unlink size={13} />
                        <span>解除当前绑定</span>
                      </button>
                    )}
                  </div>
                )}

                {!editing && detailDoc.toc && detailDoc.toc.length > 0 && (
                  <div className="code-archdoc-refdoc-toc-pills">
                    <button
                      type="button"
                      className={`code-archdoc-refdoc-toc-btn ${selectedSectionId === '' ? 'code-archdoc-refdoc-toc-btn--active' : ''}`}
                      onClick={() => setSelectedSectionId('')}
                    >
                      全文 ({detailDoc.line_count} 行)
                    </button>
                    {detailDoc.toc.map((node) => (
                      <button
                        key={node.section_id}
                        type="button"
                        className={`code-archdoc-refdoc-toc-btn ${selectedSectionId === node.section_id ? 'code-archdoc-refdoc-toc-btn--active' : ''}`}
                        onClick={() => setSelectedSectionId(node.section_id)}
                      >
                        {node.title}
                      </button>
                    ))}
                  </div>
                )}
              </div>

              <div className="code-archdoc-reflib-pane-scroll code-archdoc-reflib-pane-scroll--preview">
                {editing ? (
                  <div className="code-archdoc-reflib-markdown-card code-archdoc-refdoc-form">
                    <div className="code-archdoc-refdoc-form-row">
                      <div className="code-archdoc-field">
                        <label className="code-archdoc-field-label">标题</label>
                        <input
                          type="text"
                          className="code-input"
                          value={editTitle}
                          onChange={(e) => setEditTitle(e.target.value)}
                        />
                      </div>
                      <div className="code-archdoc-field">
                        <label className="code-archdoc-field-label">文档分类</label>
                        <select
                          className="code-select code-select--sm"
                          value={editKind}
                          onChange={(e) => setEditKind(e.target.value as RefDocKind)}
                        >
                          {REF_DOC_KIND_OPTIONS.map((opt) => (
                            <option key={opt.value} value={opt.value}>
                              {opt.label}
                            </option>
                          ))}
                        </select>
                      </div>
                    </div>
                    <div className="code-archdoc-field">
                      <label className="code-archdoc-field-label">文档摘要</label>
                      <textarea
                        rows={2}
                        className="code-textarea"
                        value={editSummary}
                        onChange={(e) => setEditSummary(e.target.value)}
                      />
                    </div>
                    <div className="code-archdoc-field">
                      <label className="code-archdoc-field-label">领域术语（逗号分隔）</label>
                      <input
                        type="text"
                        className="code-input"
                        value={editTermsRaw}
                        onChange={(e) => setEditTermsRaw(e.target.value)}
                      />
                    </div>
                    <div className="code-archdoc-field">
                      <label className="code-archdoc-field-label">
                        Markdown 正文（变更正文将升级版本号）
                      </label>
                      <textarea
                        rows={16}
                        className="code-textarea code-archdoc-mono"
                        value={editContent}
                        onChange={(e) => setEditContent(e.target.value)}
                      />
                    </div>
                    {editConfirmRedact && (
                      <div className="code-archdoc-alert code-archdoc-alert--warning">
                        <AlertTriangle size={16} />
                        <div className="code-archdoc-alert-body">
                          <div>检测到疑似敏感内容，确认自动脱敏并保存？</div>
                          <button
                            type="button"
                            className="btn btn-primary btn-small"
                            disabled={submitting}
                            onClick={() => void handleSaveEdit(true)}
                          >
                            自动脱敏并保存
                          </button>
                        </div>
                      </div>
                    )}
                    <div className="code-archdoc-reflib-modal-footer">
                      <button
                        type="button"
                        className="btn btn-secondary btn-small"
                        onClick={() => setEditing(false)}
                      >
                        取消
                      </button>
                      <button
                        type="button"
                        className="btn btn-primary btn-small"
                        disabled={submitting}
                        onClick={() => void handleSaveEdit(false)}
                      >
                        保存修改
                      </button>
                    </div>
                  </div>
                ) : (
                  <div className="code-archdoc-reflib-markdown-card">
                    <SectionMarkdownRenderer markdown={displayMarkdown} />
                  </div>
                )}
              </div>
            </>
          ) : null}
        </main>
      </div>

      {/* 弹窗集合 */}
      <DocRepoConfigModal
        open={docRepoModalOpen}
        scopeLevel={activeScopeMeta.scopeLevel}
        archElementId={activeScopeMeta.archElementId}
        scopeLabel={activeScopeMeta.label}
        currentEffective={effectiveDocRepo}
        onClose={() => setDocRepoModalOpen(false)}
        onSaved={() => {
          void loadDocRepo();
          void loadScopeMetadata();
        }}
      />

      <RefDocCreateModal
        open={createModalOpen}
        scopeLevel={activeScopeMeta.scopeLevel}
        archElementId={activeScopeMeta.archElementId}
        repoId={activeScopeMeta.repoId}
        subdirectory={activeScopeMeta.subdirectory}
        scopeLabel={activeScopeMeta.label}
        docTypes={docTypes}
        onClose={() => setCreateModalOpen(false)}
        onCreated={(created) => {
          updateQuery({ doc: String(created.id), tab: 'direct' }, true);
          void loadDocs();
          void loadScopeMetadata();
        }}
      />

      <RefDocBindExistingModal
        open={bindModalOpen}
        scopeLevel={activeScopeMeta.scopeLevel}
        archElementId={activeScopeMeta.archElementId}
        repoId={activeScopeMeta.repoId}
        subdirectory={activeScopeMeta.subdirectory}
        scopeLabel={activeScopeMeta.label}
        onClose={() => setBindModalOpen(false)}
        onBound={() => {
          void loadDocs();
          void loadScopeMetadata();
        }}
      />

      <Modal
        open={skippedModalOpen}
        onClose={() => setSkippedModalOpen(false)}
        width="md"
        title="最近一次 Git 同步跳过明细"
        subtitle={`共跳过 ${lastSkippedFiles.length} 项`}
      >
        <div className="code-archdoc-reflib-skipped-list">
          {lastSkippedFiles.map((sk, idx) => (
            <div key={`${sk.path}-${idx}`} className="code-archdoc-reflib-skipped-item">
              <div className="flex-center gap-xs">
                <code className="code-archdoc-mono">{sk.path || '(根目录)'}</code>
                {sk.code && <span className="code-badge code-badge--warning">{sk.code}</span>}
              </div>
              <div className="text-muted">{sk.reason}</div>
            </div>
          ))}
        </div>
      </Modal>
    </div>
  );
};

export default RefDocLibraryPage;
