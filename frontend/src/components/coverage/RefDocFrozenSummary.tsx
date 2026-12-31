import React, { useMemo, useState } from 'react';
import { BookOpen, ChevronDown, ChevronRight, Folder, FolderOpen, Search } from 'lucide-react';
import type { RefDocScopeLevel, TaskReferenceDocSnapshotVO } from '../../types';
import {
  buildRefDocDirTree,
  computeRelativeDocPath,
  getDocIdsInDir,
  isItemInDir,
  type RefDocBrowserItem,
  type RefDocDirNode,
} from '../../utils/refDocTreeUtils';
import { formatRefDocScopeLabel, formatRefDocTokenBadge } from '../../utils/refDocUtils';

export interface RefDocFrozenSummaryProps {
  docs: readonly TaskReferenceDocSnapshotVO[];
}

const SCOPE_ORDER: readonly RefDocScopeLevel[] = [
  'module',
  'repo',
  'group',
  'subsystem',
  'product',
  'system',
];

function snapshotToBrowserItem(snap: TaskReferenceDocSnapshotVO): RefDocBrowserItem {
  return {
    id: snap.doc_id,
    title: snap.title,
    docKind: snap.doc_kind,
    summaryMd: snap.summary_md || '',
    summaryStale: false,
    currentVersion: snap.version_no,
    estimatedTokens: snap.estimated_tokens || 0,
    status: 'active',
    origin: snap.source_path ? 'git_synced' : 'manual',
    sourceRepoName: '',
    sourceRef: '',
    sourcePath: snap.source_path || '',
    sourceCommitSha: '',
    lastMrUrl: '',
    lastMrIid: 0,
    ownerScopeLabel: snap.source_scope_label || '',
    effectiveScopeLevel: snap.scope_level,
    sourceScopeLabel: snap.source_scope_label || '',
    isInherited: snap.is_inherited,
    isHome: !snap.is_inherited,
    canEdit: false,
    canUnbind: false,
    updatedAt: '',
  };
}

export const RefDocFrozenSummary: React.FC<RefDocFrozenSummaryProps> = ({ docs }) => {
  const [expanded, setExpanded] = useState<boolean>(false);
  const [search, setSearch] = useState<string>('');
  const [openGroups, setOpenGroups] = useState<Set<string>>(new Set());
  const [openDirs, setOpenDirs] = useState<Set<string>>(new Set());

  const totalTokens = useMemo(
    () => docs.reduce((sum, d) => sum + Math.max(0, d.estimated_tokens || 0), 0),
    [docs],
  );

  const grouped = useMemo(() => {
    const buckets = new Map<RefDocScopeLevel, RefDocBrowserItem[]>();
    for (const d of docs) {
      const level = d.scope_level;
      const item = snapshotToBrowserItem(d);
      const list = buckets.get(level);
      if (list) list.push(item);
      else buckets.set(level, [item]);
    }
    const out: { level: RefDocScopeLevel; label: string; items: RefDocBrowserItem[] }[] = [];
    for (const level of SCOPE_ORDER) {
      const items = buckets.get(level);
      if (items && items.length > 0) {
        out.push({
          level,
          label: formatRefDocScopeLabel(level),
          items,
        });
      }
    }
    return out;
  }, [docs]);

  const summaryBreakdown = useMemo(
    () => grouped.map((g) => `${g.label} ${g.items.length}`).join(' · '),
    [grouped],
  );

  const toggleGroupOpen = (key: string) => {
    setOpenGroups((prev) => {
      const next = new Set(prev);
      if (next.has(key)) next.delete(key);
      else next.add(key);
      return next;
    });
  };

  const toggleDirOpen = (key: string) => {
    setOpenDirs((prev) => {
      const next = new Set(prev);
      if (next.has(key)) next.delete(key);
      else next.add(key);
      return next;
    });
  };

  const query = search.trim().toLowerCase();

  const renderDirNodes = (
    groupKey: string,
    groupItems: readonly RefDocBrowserItem[],
    nodes: readonly RefDocDirNode[],
  ) =>
    nodes.map((node) => {
      const dirKey = `${groupKey}::${node.key}`;
      const hasChildren = node.children.length > 0;
      const isDirOpen = Boolean(query) || openDirs.has(dirKey);
      const idsInDir = getDocIdsInDir(groupItems, node.key, '');

      const directFiles = groupItems.filter((it) => {
        const parsed = computeRelativeDocPath(it.sourcePath, '');
        return parsed.dirPath === node.key;
      });

      return (
        <div key={dirKey} className="code-archdoc-reftree-node">
          <div
            className="code-archdoc-reftree-row"
            style={{ paddingLeft: `${0.4 + node.depth * 0.9}rem` }}
          >
            <button
              type="button"
              className="code-archdoc-reftree-toggle"
              onClick={() => toggleDirOpen(dirKey)}
              aria-label={isDirOpen ? `收起 ${node.name}` : `展开 ${node.name}`}
            >
              {isDirOpen ? <ChevronDown size={12} /> : <ChevronRight size={12} />}
            </button>
            {isDirOpen ? (
              <FolderOpen size={13} className="code-archdoc-reftree-icon" />
            ) : (
              <Folder size={13} className="code-archdoc-reftree-icon" />
            )}
            <span className="code-archdoc-reftree-label" onClick={() => toggleDirOpen(dirKey)}>
              {node.name}
            </span>
            <span className="code-archdoc-reftree-count">{idsInDir.length} 篇</span>
          </div>

          {isDirOpen && (
            <div className="code-archdoc-reftree-children">
              {hasChildren && renderDirNodes(groupKey, groupItems, node.children)}
              {directFiles
                .filter((f) => isItemInDir(f, node.key, ''))
                .map((file) => (
                  <div
                    key={`${file.id}-${file.currentVersion}`}
                    className="code-archdoc-reftree-leaf code-archdoc-reftree-leaf--readonly"
                    style={{ paddingLeft: `${1.8 + node.depth * 0.9}rem` }}
                    title={file.sourcePath || file.title}
                  >
                    <span className="code-archdoc-reftree-leaf-title">{file.title}</span>
                    <span className="code-archdoc-mono">v{file.currentVersion}</span>
                    <span className="text-muted">
                      {formatRefDocTokenBadge(file.estimatedTokens)}
                    </span>
                  </div>
                ))}
            </div>
          )}
        </div>
      );
    });

  if (docs.length === 0) {
    return null;
  }

  return (
    <div className="code-archdoc-refdoc-frozen">
      <div className="code-archdoc-refdoc-frozen-head">
        <div className="code-archdoc-refdoc-frozen-summary">
          <BookOpen size={13} className="code-archdoc-inline-icon" />
          <span className="text-secondary">已挂载只读参考文档目录</span>
          <span className="code-badge code-badge--info">
            共 {docs.length} 篇 · 约 {formatRefDocTokenBadge(totalTokens)}（按需检索）
          </span>
        </div>
        <button
          type="button"
          className="code-archdoc-ghost-btn"
          onClick={() => setExpanded((prev) => !prev)}
        >
          {expanded ? <ChevronDown size={13} /> : <ChevronRight size={13} />}
          <span>{expanded ? '收起目录' : '查看目录'}</span>
        </button>
      </div>

      {!expanded && summaryBreakdown && (
        <div className="code-archdoc-reftree-breakdown">{summaryBreakdown}</div>
      )}

      {expanded && (
        <div className="code-archdoc-reftree-body">
          <div className="text-muted">
            任务执行期间以上述版本冻结并导出为只读目录，供 OpenCode 按需搜索查阅（不直接全量注入上下文）。
          </div>
          <div className="code-archdoc-reftree-toolbar">
            <div className="code-archdoc-reftree-search-wrap">
              <Search size={13} className="code-archdoc-reftree-search-icon" />
              <input
                type="text"
                className="code-input code-archdoc-reftree-search-input"
                value={search}
                onChange={(e) => setSearch(e.target.value)}
                placeholder="按标题或目录路径过滤..."
              />
            </div>
          </div>

          <div className="code-archdoc-reftree-scroll">
            {grouped.map((grp) => {
              const filteredItems = query
                ? grp.items.filter((it) => {
                    const hay = `${it.title}\n${it.sourcePath}\n${it.summaryMd}`.toLowerCase();
                    return hay.includes(query);
                  })
                : grp.items;
              if (query && filteredItems.length === 0) {
                return null;
              }
              const isOpen = Boolean(query) || openGroups.has(grp.level);
              const tree = buildRefDocDirTree(filteredItems, '');

              return (
                <div key={grp.level} className="code-archdoc-reftree-group">
                  <div className="code-archdoc-reftree-group-head">
                    <button
                      type="button"
                      className="code-archdoc-reftree-toggle"
                      onClick={() => toggleGroupOpen(grp.level)}
                      aria-label={isOpen ? `收起 ${grp.label}` : `展开 ${grp.label}`}
                    >
                      {isOpen ? <ChevronDown size={13} /> : <ChevronRight size={13} />}
                    </button>
                    <span
                      className="code-archdoc-reftree-group-title"
                      onClick={() => toggleGroupOpen(grp.level)}
                    >
                      {grp.label}
                    </span>
                    <span className="code-archdoc-reftree-count">{filteredItems.length} 篇</span>
                  </div>

                  {isOpen && (
                    <div className="code-archdoc-reftree-children">
                      {renderDirNodes(grp.level, filteredItems, tree)}
                    </div>
                  )}
                </div>
              );
            })}
          </div>
        </div>
      )}
    </div>
  );
};

export default RefDocFrozenSummary;
