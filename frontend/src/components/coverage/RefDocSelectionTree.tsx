import React, { useMemo, useState } from 'react';
import { BookOpen, ChevronDown, ChevronRight, Folder, FolderOpen, Search } from 'lucide-react';
import type { EffectiveRefDocVO } from '../../types';
import {
  buildRefDocDirTree,
  computeRelativeDocPath,
  getDocIdsInDir,
  isItemInDir,
  normalizeEffectiveRefDoc,
  type RefDocBrowserItem,
  type RefDocDirNode,
} from '../../utils/refDocTreeUtils';
import {
  computeIncludedRefDocStats,
  formatRefDocScopeLabel,
  formatRefDocTokenBadge,
  groupEffectiveRefDocsByScope,
} from '../../utils/refDocUtils';

export interface RefDocSelectionTreeProps {
  docs: readonly EffectiveRefDocVO[];
  checkedIds: ReadonlySet<number>;
  loading: boolean;
  isWholeRepoRollup: boolean;
  onChangeCheckedIds: (next: Set<number>) => void;
}

interface TriStateCheckboxProps {
  checked: boolean;
  indeterminate: boolean;
  onChange: () => void;
  ariaLabel?: string;
}

const TriStateCheckbox: React.FC<TriStateCheckboxProps> = ({
  checked,
  indeterminate,
  onChange,
  ariaLabel,
}) => (
  <input
    type="checkbox"
    checked={checked}
    ref={(el) => {
      if (el) el.indeterminate = indeterminate;
    }}
    onChange={onChange}
    aria-label={ariaLabel}
  />
);

export const RefDocSelectionTree: React.FC<RefDocSelectionTreeProps> = ({
  docs,
  checkedIds,
  loading,
  isWholeRepoRollup,
  onChangeCheckedIds,
}) => {
  const [expanded, setExpanded] = useState<boolean>(false);
  const [search, setSearch] = useState<string>('');
  const [openGroups, setOpenGroups] = useState<Set<string>>(new Set());
  const [openDirs, setOpenDirs] = useState<Set<string>>(new Set());

  const stats = useMemo(
    () => computeIncludedRefDocStats(docs, checkedIds),
    [docs, checkedIds],
  );

  const grouped = useMemo(() => groupEffectiveRefDocsByScope(docs), [docs]);

  const summaryBreakdown = useMemo(
    () =>
      grouped
        .map((g) => {
          const picked = g.items.filter((it) => checkedIds.has(it.doc_id)).length;
          return `${g.label} ${picked}/${g.items.length}`;
        })
        .join(' · '),
    [grouped, checkedIds],
  );

  const toggleIds = (ids: readonly number[]) => {
    if (ids.length === 0) return;
    const allChecked = ids.every((id) => checkedIds.has(id));
    const next = new Set(checkedIds);
    for (const id of ids) {
      if (allChecked) {
        next.delete(id);
      } else {
        next.add(id);
      }
    }
    onChangeCheckedIds(next);
  };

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
      const checkedCount = idsInDir.filter((id) => checkedIds.has(id)).length;
      const allChecked = idsInDir.length > 0 && checkedCount === idsInDir.length;
      const indeterminate = checkedCount > 0 && checkedCount < idsInDir.length;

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
            <TriStateCheckbox
              checked={allChecked}
              indeterminate={indeterminate}
              onChange={() => toggleIds(idsInDir)}
              ariaLabel={`勾选目录 ${node.name}`}
            />
            {isDirOpen ? (
              <FolderOpen size={13} className="code-archdoc-reftree-icon" />
            ) : (
              <Folder size={13} className="code-archdoc-reftree-icon" />
            )}
            <span className="code-archdoc-reftree-label" onClick={() => toggleDirOpen(dirKey)}>
              {node.name}
            </span>
            <span className="code-archdoc-reftree-count">
              {checkedCount}/{idsInDir.length}
            </span>
          </div>

          {isDirOpen && (
            <div className="code-archdoc-reftree-children">
              {hasChildren && renderDirNodes(groupKey, groupItems, node.children)}
              {directFiles
                .filter((f) => isItemInDir(f, node.key, ''))
                .map((file) => {
                  const checked = checkedIds.has(file.id);
                  return (
                    <label
                      key={file.id}
                      className="code-archdoc-reftree-leaf"
                      style={{ paddingLeft: `${1.8 + node.depth * 0.9}rem` }}
                      title={file.sourcePath || file.title}
                    >
                      <input
                        type="checkbox"
                        checked={checked}
                        onChange={() => toggleIds([file.id])}
                      />
                      <span className="code-archdoc-reftree-leaf-title">{file.title}</span>
                      <span className="code-archdoc-mono">v{file.currentVersion}</span>
                      <span className="text-muted">
                        {formatRefDocTokenBadge(file.estimatedTokens)}
                      </span>
                    </label>
                  );
                })}
            </div>
          )}
        </div>
      );
    });

  return (
    <div className="code-archdoc-refdoc-panel">
      <div className="code-archdoc-refdoc-panel-head">
        <div className="code-archdoc-reftree-summary">
          <span
            className="code-archdoc-field-label"
            title="已选文档将以只读目录挂载给 OpenCode 按需搜索查阅，不会全量注入上下文窗口。"
          >
            <BookOpen size={13} className="code-archdoc-inline-icon" /> 架构参考文档
          </span>
          {loading ? (
            <span className="text-muted">加载中...</span>
          ) : docs.length === 0 ? (
            <span className="text-muted">当前作用域未绑定</span>
          ) : (
            <span
              className="code-badge code-badge--primary"
              title="已选文档将以只读目录挂载给 OpenCode 按需搜索查阅，不会全量注入上下文窗口。"
            >
              已选 {stats.includedCount}/{docs.length} 篇 · 约 {formatRefDocTokenBadge(stats.includedTokens)}
            </span>
          )}
          {!loading && docs.length > 0 && !expanded && summaryBreakdown && (
            <span className="code-archdoc-reftree-breakdown">{summaryBreakdown}</span>
          )}
        </div>
        {!loading && docs.length > 0 && (
          <button
            type="button"
            className="code-archdoc-ghost-btn"
            onClick={() => setExpanded((prev) => !prev)}
          >
            {expanded ? <ChevronDown size={13} /> : <ChevronRight size={13} />}
            <span>{expanded ? '收起范围' : '调整范围'}</span>
          </button>
        )}
      </div>

      {isWholeRepoRollup && (
        <div className="text-muted">
          整仓汇总模式下仅保留系统/子系统/功能组/仓库级上位背景（上限 12 篇）。
        </div>
      )}

      {!loading && docs.length > 0 && expanded && (
        <div className="code-archdoc-reftree-body">
          <div className="code-archdoc-reftree-hint">
            已选文档将以只读目录挂载给 OpenCode 按需搜索查阅，不会全量注入上下文窗口。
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
            <div className="flex-center gap-xs">
              <button
                type="button"
                className="code-archdoc-ghost-btn"
                onClick={() => onChangeCheckedIds(new Set(docs.map((d) => d.doc_id)))}
              >
                全选
              </button>
              <button
                type="button"
                className="code-archdoc-ghost-btn"
                onClick={() => onChangeCheckedIds(new Set())}
              >
                清空
              </button>
            </div>
          </div>

          <div className="code-archdoc-reftree-scroll">
            {grouped.map((grp) => {
              const allNormalized = grp.items.map(normalizeEffectiveRefDoc);
              const filteredItems = query
                ? allNormalized.filter((it) => {
                    const hay = `${it.title}\n${it.sourcePath}\n${it.summaryMd}`.toLowerCase();
                    return hay.includes(query);
                  })
                : allNormalized;
              if (query && filteredItems.length === 0) {
                return null;
              }
              const groupIds = allNormalized.map((it) => it.id);
              const pickedCount = groupIds.filter((id) => checkedIds.has(id)).length;
              const allChecked = groupIds.length > 0 && pickedCount === groupIds.length;
              const indeterminate = pickedCount > 0 && pickedCount < groupIds.length;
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
                    <TriStateCheckbox
                      checked={allChecked}
                      indeterminate={indeterminate}
                      onChange={() => toggleIds(groupIds)}
                      ariaLabel={`勾选层级 ${grp.label}`}
                    />
                    <span
                      className="code-archdoc-reftree-group-title"
                      onClick={() => toggleGroupOpen(grp.level)}
                    >
                      {formatRefDocScopeLabel(grp.level)}
                    </span>
                    <span className="code-archdoc-reftree-count">
                      {pickedCount}/{groupIds.length}
                    </span>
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

export default RefDocSelectionTree;
