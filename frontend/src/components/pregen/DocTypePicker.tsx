import React, { useMemo, useState } from 'react';
import { ChevronDown, ChevronUp, Search, X } from 'lucide-react';
import type { DocTypeSummaryVO } from '../../types';
import {
  buildDocTypeCategoryTabs,
  DOC_TYPE_ALL_CATEGORY,
  filterDocTypesForPicker,
  getDocTypeCategory,
  resolveBaselineDocTypeSlugs,
} from '../../utils/docTypeUtils';

export interface DocTypePickerProps {
  docTypes: DocTypeSummaryVO[];
  mode: 'single' | 'multiple';
  selectedSlugs: string[];
  onSelectSingle?: (slug: string) => void;
  onToggleMultiple?: (slug: string) => void;
  onChangeMultiple?: (slugs: string[]) => void;
  collapsible?: boolean;
  defaultCollapsed?: boolean;
  disabled?: boolean;
}

/**
 * 紧凑可筛选文档类型选择器（支持单选 / 多选）：
 * 面向 18+ 文档类型场景，通过分类胶囊 Tabs + 搜索框 + 限高滚动两列列表取代平铺大卡片。
 */
export const DocTypePicker: React.FC<DocTypePickerProps> = ({
  docTypes,
  mode,
  selectedSlugs,
  onSelectSingle,
  onToggleMultiple,
  onChangeMultiple,
  collapsible = false,
  defaultCollapsed = false,
  disabled = false,
}) => {
  const [activeCategory, setActiveCategory] = useState<string>(DOC_TYPE_ALL_CATEGORY);
  const [query, setQuery] = useState<string>('');
  const [panelOpen, setPanelOpen] = useState<boolean>(!(mode === 'single' && collapsible && defaultCollapsed));

  const categoryTabs = useMemo(() => buildDocTypeCategoryTabs(docTypes), [docTypes]);
  const showCategoryTabs = categoryTabs.length > 2;
  const showSearch = docTypes.length >= 6;
  const hasActiveFilter = activeCategory !== DOC_TYPE_ALL_CATEGORY || query.trim().length > 0;

  const filteredDocTypes = useMemo(
    () =>
      filterDocTypesForPicker(docTypes, {
        category: activeCategory,
        query,
      }),
    [docTypes, activeCategory, query],
  );

  const selectedSet = useMemo(() => new Set(selectedSlugs), [selectedSlugs]);
  const selectedDocType = useMemo(
    () => (mode === 'single' ? docTypes.find((d) => d.slug === selectedSlugs[0]) ?? null : null),
    [docTypes, mode, selectedSlugs],
  );
  const selectedItems = useMemo(
    () => (mode === 'multiple' ? docTypes.filter((d) => selectedSet.has(d.slug)) : []),
    [docTypes, mode, selectedSet],
  );
  const baselineSlugs = useMemo(() => resolveBaselineDocTypeSlugs(docTypes), [docTypes]);

  const handleResetFilters = () => {
    setActiveCategory(DOC_TYPE_ALL_CATEGORY);
    setQuery('');
  };

  const handleSelectCurrentFiltered = () => {
    if (!onChangeMultiple) return;
    const next = new Set(selectedSlugs);
    filteredDocTypes.forEach((dt) => next.add(dt.slug));
    onChangeMultiple(Array.from(next));
  };

  const isListVisible = mode === 'multiple' || !collapsible || panelOpen || !selectedDocType;

  return (
    <div className="code-archdoc-dtpicker">
      <div className="code-archdoc-dtpicker-head">
        <div className="code-archdoc-dtpicker-head-left">
          <span className="code-archdoc-field-label">
            {mode === 'single' ? '目标文档类型' : '选择文档类型'}
          </span>
          {mode === 'single' ? (
            <span className="text-muted">共 {docTypes.length} 种</span>
          ) : (
            <span className={`code-badge ${selectedSlugs.length > 0 ? 'code-badge--primary' : 'code-badge--muted'}`}>
              已选 {selectedSlugs.length} / {docTypes.length} 篇
            </span>
          )}
        </div>

        {mode === 'multiple' && (
          <div className="code-archdoc-dtpicker-actions">
            {onChangeMultiple && baselineSlugs.length > 0 && (
              <button
                type="button"
                className="btn btn-text btn-small"
                disabled={disabled}
                onClick={() => onChangeMultiple(baselineSlugs)}
                title="仅勾选纳入基线覆盖率分母的文档类型"
              >
                全选基线
              </button>
            )}
            {onChangeMultiple && hasActiveFilter && filteredDocTypes.length > 0 && (
              <button
                type="button"
                className="btn btn-text btn-small"
                disabled={disabled}
                onClick={handleSelectCurrentFiltered}
              >
                全选当前 ({filteredDocTypes.length})
              </button>
            )}
            {onChangeMultiple && selectedSlugs.length > 0 && (
              <button
                type="button"
                className="btn btn-text btn-small"
                disabled={disabled}
                onClick={() => onChangeMultiple([])}
              >
                清空
              </button>
            )}
          </div>
        )}
      </div>

      {mode === 'single' && selectedDocType && (
        <div className="code-archdoc-dtpicker-selected-card">
          <div className="code-archdoc-dtpicker-selected-main">
            <div className="code-archdoc-dtpicker-selected-title-row">
              <span className="code-archdoc-dtpicker-selected-title">
                {selectedDocType.display_name}
              </span>
              <span className="code-badge code-badge--purple">
                {getDocTypeCategory(selectedDocType)}
              </span>
              {selectedDocType.exclude_from_baseline_coverage && (
                <span
                  className="code-badge code-badge--warning"
                  title="专项设计类模板，不计入基线文档覆盖率分母"
                >
                  专项方案
                </span>
              )}
              <span className="code-badge code-badge--muted">{selectedDocType.slot_count} 槽位</span>
            </div>
            {selectedDocType.description && (
              <div className="code-archdoc-dtpicker-selected-desc">
                {selectedDocType.description}
              </div>
            )}
          </div>
          {collapsible && (
            <button
              type="button"
              className="btn btn-secondary btn-small code-archdoc-dtpicker-toggle-btn"
              disabled={disabled}
              onClick={() => setPanelOpen((prev) => !prev)}
            >
              {panelOpen ? <ChevronUp size={13} /> : <ChevronDown size={13} />}
              <span>{panelOpen ? '收起列表' : '更换类型'}</span>
            </button>
          )}
        </div>
      )}

      {isListVisible && (
        <div className="code-archdoc-dtpicker-panel">
          {(showCategoryTabs || showSearch) && (
            <div className="code-archdoc-dtpicker-toolbar">
              {showCategoryTabs && (
                <div className="code-archdoc-dtpicker-tabs" role="tablist" aria-label="文档类型分类筛选">
                  {categoryTabs.map((tab) => {
                    const active = activeCategory === tab.key;
                    return (
                      <button
                        key={tab.key}
                        type="button"
                        role="tab"
                        aria-selected={active}
                        disabled={disabled}
                        className={`code-archdoc-dtpicker-tab ${
                          active ? 'code-archdoc-dtpicker-tab--active' : ''
                        }`}
                        onClick={() => setActiveCategory(tab.key)}
                      >
                        <span>{tab.label}</span>
                        <span className="code-archdoc-dtpicker-tab-count">{tab.count}</span>
                      </button>
                    );
                  })}
                </div>
              )}

              {showSearch && (
                <div className="code-archdoc-dtpicker-search">
                  <Search size={13} className="code-archdoc-dtpicker-search-icon" />
                  <input
                    type="text"
                    className="code-input code-archdoc-dtpicker-search-input"
                    aria-label="搜索文档类型"
                    disabled={disabled}
                    value={query}
                    onChange={(e) => setQuery(e.target.value)}
                    placeholder="搜索类型名称或关键词..."
                  />
                  {query && (
                    <button
                      type="button"
                      className="code-archdoc-dtpicker-search-clear"
                      aria-label="清空搜索词"
                      disabled={disabled}
                      onClick={() => setQuery('')}
                    >
                      <X size={12} />
                    </button>
                  )}
                </div>
              )}
            </div>
          )}

          {filteredDocTypes.length === 0 ? (
            <div className="code-archdoc-dtpicker-empty">
              <span>未找到匹配的文档类型</span>
              {hasActiveFilter && (
                <button
                  type="button"
                  className="btn btn-text btn-small"
                  onClick={handleResetFilters}
                >
                  重置筛选
                </button>
              )}
            </div>
          ) : (
            <div
              className={`code-archdoc-dtpicker-list ${
                mode === 'multiple' ? 'code-archdoc-dtpicker-list--tall' : ''
              }`}
              role={mode === 'single' ? 'radiogroup' : 'group'}
              aria-label={mode === 'single' ? '单篇文档类型列表' : '多选文档类型列表'}
            >
              {filteredDocTypes.map((dt) => {
                const checked = selectedSet.has(dt.slug);
                const fullTooltip = dt.description
                  ? `${dt.display_name} (${dt.slug})\n${dt.description}`
                  : `${dt.display_name} (${dt.slug})`;
                return (
                  <label
                    key={dt.slug}
                    title={fullTooltip}
                    className={`code-archdoc-dtpicker-item ${
                      checked ? 'code-archdoc-dtpicker-item--checked' : ''
                    } ${disabled ? 'code-archdoc-dtpicker-item--disabled' : ''}`}
                  >
                    <input
                      type={mode === 'single' ? 'radio' : 'checkbox'}
                      name={mode === 'single' ? 'pregen-doctype-single' : undefined}
                      checked={checked}
                      disabled={disabled}
                      onChange={() => {
                        if (mode === 'single') {
                          onSelectSingle?.(dt.slug);
                        } else {
                          onToggleMultiple?.(dt.slug);
                        }
                      }}
                    />
                    <div className="code-archdoc-dtpicker-item-body">
                      <div className="code-archdoc-dtpicker-item-top">
                        <span className="code-archdoc-dtpicker-item-title">{dt.display_name}</span>
                        <div className="code-archdoc-dtpicker-item-meta">
                          {dt.exclude_from_baseline_coverage && (
                            <span className="code-badge code-badge--warning">专项</span>
                          )}
                          <span className="code-archdoc-dtpicker-item-slots">
                            {dt.slot_count} 槽位
                          </span>
                        </div>
                      </div>
                      {dt.description && (
                        <div className="code-archdoc-dtpicker-item-desc">{dt.description}</div>
                      )}
                    </div>
                  </label>
                );
              })}
            </div>
          )}
        </div>
      )}

      {mode === 'multiple' && selectedItems.length > 0 && (
        <div className="code-archdoc-dtpicker-chips" aria-label="已选文档类型">
          <span className="text-muted">已选：</span>
          {selectedItems.map((dt) => (
            <span key={dt.slug} className="code-archdoc-dtpicker-chip">
              <span>{dt.display_name}</span>
              <button
                type="button"
                className="code-archdoc-dtpicker-chip-remove"
                aria-label={`移除 ${dt.display_name}`}
                disabled={disabled}
                onClick={() => onToggleMultiple?.(dt.slug)}
              >
                <X size={11} />
              </button>
            </span>
          ))}
        </div>
      )}
    </div>
  );
};

export default DocTypePicker;
