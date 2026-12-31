import React, { useCallback, useEffect, useState } from 'react';
import { Loader2, Search } from 'lucide-react';
import { EmptyState, Modal, useToast } from '@code/common';
import { createRefDocBinding, listRefDocs } from '../../api/refDocs';
import type { RefDocScopeLevel, ReferenceDocSummaryVO } from '../../types';
import { formatApiError } from '../../utils/errorMessages';
import { formatRefDocKindLabel, formatRefDocTokenBadge } from '../../utils/refDocUtils';

export interface RefDocBindExistingModalProps {
  open: boolean;
  scopeLevel: RefDocScopeLevel;
  archElementId?: number;
  repoId?: number;
  subdirectory?: string;
  scopeLabel: string;
  onClose: () => void;
  onBound: () => void;
}

export const RefDocBindExistingModal: React.FC<RefDocBindExistingModalProps> = ({
  open,
  scopeLevel,
  archElementId,
  repoId,
  subdirectory,
  scopeLabel,
  onClose,
  onBound,
}) => {
  const { showToast } = useToast();
  const [searchInput, setSearchInput] = useState<string>('');
  const [inherit, setInherit] = useState<boolean>(true);
  const [loading, setLoading] = useState<boolean>(false);
  const [submittingId, setSubmittingId] = useState<number | null>(null);
  const [candidates, setCandidates] = useState<ReferenceDocSummaryVO[]>([]);

  const loadCandidates = useCallback(
    async (keyword: string) => {
      setLoading(true);
      try {
        const res = await listRefDocs({
          status: 'active',
          search: keyword.trim() || undefined,
          page: 1,
          pageSize: 50,
        });
        setCandidates(res.items || []);
      } catch (err: unknown) {
        showToast(formatApiError(err, '加载可选参考文档失败').message, 'error');
      } finally {
        setLoading(false);
      }
    },
    [showToast],
  );

  useEffect(() => {
    if (!open) return;
    setSearchInput('');
    setInherit(true);
    void loadCandidates('');
  }, [open, loadCandidates]);

  const handleBind = async (doc: ReferenceDocSummaryVO) => {
    setSubmittingId(doc.id);
    try {
      await createRefDocBinding(doc.id, {
        scope_level: scopeLevel,
        arch_element_id: archElementId,
        repo_id: repoId,
        subdirectory: subdirectory || '',
        inherit_to_children: inherit,
      });
      showToast(`已将「${doc.title}」关联至当前作用域`, 'success');
      onBound();
      onClose();
    } catch (err: unknown) {
      const formatted = formatApiError(err, '绑定失败');
      showToast(`${formatted.title}：${formatted.message}`, 'error');
    } finally {
      setSubmittingId(null);
    }
  };

  return (
    <Modal
      open={open}
      onClose={onClose}
      width="lg"
      destroyOnClose
      title="关联已有参考文档"
      subtitle={`目标作用域：${scopeLabel}`}
    >
      <div className="code-archdoc-refdoc-form">
        <div className="code-archdoc-reflib-bind-toolbar">
          <div className="code-archdoc-reflib-search-wrap">
            <Search size={14} className="code-archdoc-reflib-search-icon" />
            <input
              type="text"
              className="code-input code-archdoc-reflib-search-input"
              value={searchInput}
              onChange={(e) => setSearchInput(e.target.value)}
              onKeyDown={(e) => {
                if (e.key === 'Enter') {
                  void loadCandidates(searchInput);
                }
              }}
              placeholder="按标题、目录路径或摘要检索活跃参考文档..."
            />
          </div>
          <button
            type="button"
            className="btn btn-secondary btn-small"
            onClick={() => void loadCandidates(searchInput)}
          >
            检索
          </button>
        </div>

        <label className="code-archdoc-radio-label">
          <input
            type="checkbox"
            checked={inherit}
            onChange={(e) => setInherit(e.target.checked)}
          />
          <span>绑定后向下继承至子层级</span>
        </label>

        {loading ? (
          <div className="code-archdoc-loading">
            <Loader2 size={16} className="code-archdoc-spin" />
            <span>正在检索候选参考文档...</span>
          </div>
        ) : candidates.length === 0 ? (
          <EmptyState
            type="data"
            title="未找到匹配的活跃参考文档"
            description="可尝试更换标题或路径关键词重新检索。"
          />
        ) : (
          <div className="code-archdoc-reflib-bind-list">
            {candidates.map((doc) => (
              <div key={doc.id} className="code-archdoc-reflib-bind-row">
                <div className="code-archdoc-reflib-bind-main">
                  <div className="code-archdoc-reflib-bind-title">{doc.title}</div>
                  <div className="code-archdoc-reflib-bind-meta">
                    <span className="code-badge code-badge--muted">
                      {formatRefDocKindLabel(doc.doc_kind)}
                    </span>
                    <span>归属：{doc.owner_scope_label}</span>
                    <span className="code-archdoc-mono">v{doc.current_version}</span>
                    <span>{formatRefDocTokenBadge(doc.estimated_tokens)}</span>
                    {doc.source_path && (
                      <code className="code-archdoc-mono">{doc.source_path}</code>
                    )}
                  </div>
                </div>
                <button
                  type="button"
                  className="btn btn-secondary btn-small"
                  disabled={submittingId !== null}
                  onClick={() => void handleBind(doc)}
                >
                  {submittingId === doc.id ? (
                    <Loader2 size={13} className="code-archdoc-spin" />
                  ) : (
                    <span>关联至此</span>
                  )}
                </button>
              </div>
            ))}
          </div>
        )}
      </div>
    </Modal>
  );
};

export default RefDocBindExistingModal;
