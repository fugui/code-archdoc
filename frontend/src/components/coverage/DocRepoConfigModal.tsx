import React, { useEffect, useMemo, useState } from 'react';
import { GitBranch, Loader2, Trash2 } from 'lucide-react';
import { Modal, RepoSearchSelect, useConfirm, useToast, type RepoSearchOption } from '@code/common';
import {
  deleteScopeDocRepo,
  listCandidateDocRepos,
  upsertScopeDocRepo,
} from '../../api/docRepos';
import type {
  CandidateDocRepoVO,
  DocRepoRole,
  DocRepoSyncMode,
  EffectiveDocRepoVO,
  RefDocScopeLevel,
} from '../../types';
import { formatApiError } from '../../utils/errorMessages';
import { formatRefDocScopeLabel } from '../../utils/refDocUtils';
import { mapCandidateDocRepoToOption } from '../../utils/repoOptionUtils';

export interface DocRepoConfigModalProps {
  open: boolean;
  scopeLevel: RefDocScopeLevel;
  archElementId?: number;
  scopeLabel: string;
  currentEffective: EffectiveDocRepoVO | null;
  onClose: () => void;
  onSaved: () => void;
}

function authSourceLabel(src: CandidateDocRepoVO['auth_source']): string {
  switch (src) {
    case 'repo_override':
      return '仓库独立授权';
    case 'platform_default':
      return '平台统一授权';
    default:
      return '未配置写授权';
  }
}

export const DocRepoConfigModal: React.FC<DocRepoConfigModalProps> = ({
  open,
  scopeLevel,
  archElementId,
  scopeLabel,
  currentEffective,
  onClose,
  onSaved,
}) => {
  const { showToast } = useToast();
  const confirm = useConfirm();

  const [candidates, setCandidates] = useState<CandidateDocRepoVO[]>([]);
  const [loadingRepos, setLoadingRepos] = useState<boolean>(false);
  const [saving, setSaving] = useState<boolean>(false);

  const [repoId, setRepoId] = useState<string>('');
  const [docRootPath, setDocRootPath] = useState<string>('');
  const [branch, setBranch] = useState<string>('');
  const [syncMode, setSyncMode] = useState<DocRepoSyncMode>('git_ssot');
  const [repoRole, setRepoRole] = useState<DocRepoRole>('docs_only');
  const [autoIndex, setAutoIndex] = useState<boolean>(true);

  useEffect(() => {
    if (!open) return;
    let active = true;
    setLoadingRepos(true);
    void listCandidateDocRepos()
      .then((list) => {
        if (!active) return;
        setCandidates(list);
      })
      .catch((err: unknown) => {
        if (!active) return;
        showToast(formatApiError(err, '加载候选 Git 仓库失败').message, 'error');
      })
      .finally(() => {
        if (active) setLoadingRepos(false);
      });

    if (currentEffective?.has_explicit_binding && currentEffective.repo_id) {
      setRepoId(String(currentEffective.repo_id));
      setDocRootPath(currentEffective.doc_root_path || '');
      setBranch(currentEffective.branch || '');
      setSyncMode(currentEffective.sync_mode || 'git_ssot');
      setRepoRole(currentEffective.repo_role || 'docs_only');
      setAutoIndex(currentEffective.auto_index);
    } else if (currentEffective?.configured && currentEffective.repo_id) {
      setRepoId(String(currentEffective.repo_id));
      setDocRootPath(currentEffective.effective_root_path || '');
      setBranch(currentEffective.branch || '');
      setSyncMode(currentEffective.sync_mode || 'git_ssot');
      setRepoRole(currentEffective.repo_role || 'docs_only');
      setAutoIndex(currentEffective.auto_index);
    } else {
      setRepoId('');
      setDocRootPath('');
      setBranch('');
      setSyncMode('git_ssot');
      setRepoRole('docs_only');
      setAutoIndex(true);
    }

    return () => {
      active = false;
    };
  }, [open, currentEffective, showToast]);

  const repoSearchOptions = useMemo(
    () => candidates.map(mapCandidateDocRepoToOption),
    [candidates],
  );
  const selectedRepoHint = useMemo<RepoSearchOption | null>(() => {
    if (!currentEffective?.repo_id) return null;
    if (String(currentEffective.repo_id) !== repoId) return null;
    return {
      id: currentEffective.repo_id,
      name: currentEffective.repo_name || `仓库 #${currentEffective.repo_id}`,
      branch: currentEffective.effective_branch || currentEffective.branch || undefined,
      url: currentEffective.repo_url || undefined,
      httpUrl: currentEffective.repo_http_url || undefined,
      projectId: currentEffective.project_id || undefined,
    };
  }, [currentEffective, repoId]);
  const selectedRepo = candidates.find((c) => String(c.id) === repoId) ?? null;

  const handleSave = async (e: React.FormEvent) => {
    e.preventDefault();
    const numericRepoId = Number.parseInt(repoId, 10);
    if (!numericRepoId || numericRepoId <= 0) {
      showToast('请选择要绑定的 Git 文档仓库', 'warning');
      return;
    }
    setSaving(true);
    try {
      await upsertScopeDocRepo({
        scope_level: scopeLevel,
        arch_element_id: scopeLevel === 'system' ? undefined : archElementId,
        repo_id: numericRepoId,
        doc_root_path: docRootPath.trim(),
        branch: branch.trim(),
        sync_mode: syncMode,
        repo_role: repoRole,
        auto_index: autoIndex,
      });
      showToast('文档仓绑定配置已保存', 'success');
      onSaved();
      onClose();
    } catch (err: unknown) {
      const formatted = formatApiError(err, '保存文档仓绑定失败');
      showToast(`${formatted.title}：${formatted.message}`, 'error');
    } finally {
      setSaving(false);
    }
  };

  const handleDeleteBinding = async () => {
    const ok = await confirm({
      title: '移除显式文档仓绑定',
      content: '移除后该节点将自动回退继承上级节点（产品/子系统/全局）配置的文档仓，是否继续？',
      confirmText: '确认移除',
      type: 'warning',
    });
    if (!ok) return;
    setSaving(true);
    try {
      await deleteScopeDocRepo({
        scope_level: scopeLevel,
        arch_element_id: scopeLevel === 'system' ? undefined : archElementId,
      });
      showToast('已移除显式绑定，回退继承上级配置', 'success');
      onSaved();
      onClose();
    } catch (err: unknown) {
      const formatted = formatApiError(err, '移除文档仓绑定失败');
      showToast(`${formatted.title}：${formatted.message}`, 'error');
    } finally {
      setSaving(false);
    }
  };

  return (
    <Modal
      open={open}
      onClose={onClose}
      width="560px"
      destroyOnClose
      title={
        <div className="code-archdoc-refdoc-head-title">
          <GitBranch size={16} />
          <span>配置文档仓 · {scopeLabel}</span>
          <span className="code-badge code-badge--primary">
            {formatRefDocScopeLabel(scopeLevel)}
          </span>
        </div>
      }
      footer={
        <div className="code-archdoc-docrepo-modal-footer">
          <div>
            {currentEffective?.has_explicit_binding && (
              <button
                type="button"
                className="btn btn-text btn-small code-archdoc-danger-text"
                disabled={saving}
                onClick={() => void handleDeleteBinding()}
              >
                <Trash2 size={14} />
                <span>移除显式绑定</span>
              </button>
            )}
          </div>
          <div className="flex-center gap-sm">
            <button
              type="button"
              className="btn btn-secondary"
              disabled={saving}
              onClick={onClose}
            >
              取消
            </button>
            <button
              type="submit"
              form="doc-repo-config-form"
              className="btn btn-primary"
              disabled={saving || loadingRepos}
            >
              {saving && <Loader2 size={14} className="code-archdoc-spin" />}
              <span>保存绑定</span>
            </button>
          </div>
        </div>
      }
    >
      <form id="doc-repo-config-form" className="code-archdoc-docrepo-form" onSubmit={(e) => void handleSave(e)}>
        <div className="code-archdoc-form-field">
          <label className="code-archdoc-form-label" htmlFor="doc-repo-select">
            目标 Git 文档仓库（复用平台仓库台账）
          </label>
          <RepoSearchSelect
            id="doc-repo-select"
            ariaLabel="目标 Git 文档仓库"
            value={repoId}
            options={repoSearchOptions}
            selectedOptionHint={selectedRepoHint}
            loading={loadingRepos}
            disabled={saving}
            allowClear={!saving}
            placeholder="请选择 Git 仓库"
            searchPlaceholder="搜索仓库名、分支、Project ID 或地址..."
            onChange={(nextId) => setRepoId(nextId ? String(nextId) : '')}
          />
          {selectedRepo && (
            <div className="code-archdoc-form-hint">
              默认分支：<code>{selectedRepo.branch}</code> · 写授权：
              <strong>{authSourceLabel(selectedRepo.auth_source)}</strong>
              {selectedRepo.auth_source === 'none' && '（如需提 MR，请在「运行与存储运维」中配置平台或仓库独立 Token）'}
            </div>
          )}
        </div>

        <div className="code-archdoc-form-row">
          <div className="code-archdoc-form-field">
            <label className="code-archdoc-form-label" htmlFor="doc-repo-root-path">
              仓内文档根目录（留空表示仓根）
            </label>
            <input
              id="doc-repo-root-path"
              type="text"
              className="code-input"
              placeholder="如 docs 或 products/PRODUCT_A"
              value={docRootPath}
              onChange={(e) => setDocRootPath(e.target.value)}
              disabled={saving}
            />
          </div>
          <div className="code-archdoc-form-field">
            <label className="code-archdoc-form-label" htmlFor="doc-repo-branch">
              跟踪分支（留空跟随仓默认分支）
            </label>
            <input
              id="doc-repo-branch"
              type="text"
              className="code-input"
              placeholder={selectedRepo?.branch || 'master'}
              value={branch}
              onChange={(e) => setBranch(e.target.value)}
              disabled={saving}
            />
          </div>
        </div>

        <div className="code-archdoc-form-row">
          <div className="code-archdoc-form-field">
            <label className="code-archdoc-form-label" htmlFor="doc-repo-sync-mode">
              同步与维护模式
            </label>
            <select
              id="doc-repo-sync-mode"
              className="code-select code-archdoc-form-select"
              value={syncMode}
              onChange={(e) => setSyncMode(e.target.value as DocRepoSyncMode)}
              disabled={saving}
            >
              <option value="git_ssot">以 Git 仓为主（拉取同步 + 精修提 MR）</option>
              <option value="platform_mr">平台协作精修（站内编辑 + 按需提 MR）</option>
            </select>
          </div>
          <div className="code-archdoc-form-field">
            <label className="code-archdoc-form-label" htmlFor="doc-repo-role">
              仓库角色（影响覆盖率口径）
            </label>
            <select
              id="doc-repo-role"
              className="code-select code-archdoc-form-select"
              value={repoRole}
              onChange={(e) => setRepoRole(e.target.value as DocRepoRole)}
              disabled={saving}
            >
              <option value="docs_only">纯文档仓（从业务源码待反推列表排除）</option>
              <option value="mixed">混合仓（Monorepo 源码与文档同仓）</option>
            </select>
          </div>
        </div>

        <label className="code-archdoc-checkbox-row">
          <input
            type="checkbox"
            checked={autoIndex}
            onChange={(e) => setAutoIndex(e.target.checked)}
            disabled={saving}
          />
          <span>从 Git 同步时自动增量更新全文检索索引与依赖关系图谱</span>
        </label>

        {currentEffective?.is_inherited && !currentEffective.has_explicit_binding && (
          <div className="code-archdoc-docrepo-inherit-note">
            当前节点正继承自 <strong>{currentEffective.source_scope_label}</strong>（仓{' '}
            <code>{currentEffective.repo_name}</code>，目录{' '}
            <code>{currentEffective.effective_root_path || '/'}</code>）。保存后将建立本节点专属绑定。
          </div>
        )}
      </form>
    </Modal>
  );
};

export default DocRepoConfigModal;
