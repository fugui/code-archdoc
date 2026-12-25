import React, { useEffect, useState } from 'react';
import { ExternalLink, GitPullRequest, Loader2, ShieldAlert } from 'lucide-react';
import { Modal, useToast } from '@code/common';
import { getEffectiveDocRepo, submitRefDocMR } from '../../api/docRepos';
import type {
  EffectiveDocRepoVO,
  ReferenceDocDetailVO,
  SubmitRefDocMRResultVO,
} from '../../types';
import { ArchdocApiError, formatApiError } from '../../utils/errorMessages';

export interface SubmitRefDocMRModalProps {
  open: boolean;
  doc: ReferenceDocDetailVO;
  draftContent: string;
  hasContentDirty: boolean;
  onClose: () => void;
  onSubmitted: (res: SubmitRefDocMRResultVO) => void;
}

export const SubmitRefDocMRModal: React.FC<SubmitRefDocMRModalProps> = ({
  open,
  doc,
  draftContent,
  hasContentDirty,
  onClose,
  onSubmitted,
}) => {
  const { showToast } = useToast();

  const [loadingTarget, setLoadingTarget] = useState<boolean>(false);
  const [effectiveRepo, setEffectiveRepo] = useState<EffectiveDocRepoVO | null>(null);
  const [targetPath, setTargetPath] = useState<string>('');
  const [targetBranch, setTargetBranch] = useState<string>('');
  const [commitMsg, setCommitMsg] = useState<string>('');
  const [mrTitle, setMrTitle] = useState<string>('');
  const [mrDesc, setMrDesc] = useState<string>('');
  const [saveLocalDraft, setSaveLocalDraft] = useState<boolean>(false);
  const [redactAndSave, setRedactAndSave] = useState<boolean>(false);
  const [needRedactConfirm, setNeedRedactConfirm] = useState<boolean>(false);
  const [submitting, setSubmitting] = useState<boolean>(false);
  const [result, setResult] = useState<SubmitRefDocMRResultVO | null>(null);

  useEffect(() => {
    if (!open) return;
    setResult(null);
    setNeedRedactConfirm(false);
    setRedactAndSave(false);
    setCommitMsg(`docs(refdoc): 更新《${doc.title}》[refdoc#${doc.id}]`);
    setMrTitle(`docs: 更新参考文档《${doc.title}》`);
    setMrDesc('');
    setSaveLocalDraft(hasContentDirty && doc.origin !== 'git_synced');

    let active = true;
    const ownerArchId = doc.owner_scope_key.startsWith('arch:')
      ? Number.parseInt(doc.owner_scope_key.slice(5), 10)
      : undefined;

    setLoadingTarget(true);
    void getEffectiveDocRepo({
      scope_level: doc.owner_scope_level,
      arch_element_id: Number.isFinite(ownerArchId) ? ownerArchId : undefined,
    })
      .then((eff) => {
        if (!active) return;
        setEffectiveRepo(eff);
        const branch = doc.source_ref || eff.effective_branch || 'master';
        setTargetBranch(branch);
        if (doc.source_path) {
          setTargetPath(doc.source_path);
        } else {
          const slug = doc.title
            .trim()
            .replace(/[^A-Za-z0-9\u4e00-\u9fa5._-]+/g, '-')
            .replace(/^-+|-+$/g, '')
            .slice(0, 48) || 'refdoc';
          const root = (eff.effective_root_path || '').replace(/^\/+|\/+$/g, '');
          setTargetPath(root ? `${root}/${slug}-${doc.id}.md` : `${slug}-${doc.id}.md`);
        }
      })
      .catch((err: unknown) => {
        if (!active) return;
        showToast(formatApiError(err, '解析目标文档仓失败').message, 'error');
      })
      .finally(() => {
        if (active) setLoadingTarget(false);
      });

    return () => {
      active = false;
    };
  }, [open, doc, hasContentDirty, showToast]);

  const handleSubmit = async (e: React.FormEvent) => {
    e.preventDefault();
    setSubmitting(true);
    try {
      const res = await submitRefDocMR(doc.id, {
        content_md: draftContent,
        target_path: targetPath.trim(),
        target_branch: targetBranch.trim(),
        commit_message: commitMsg.trim(),
        mr_title: mrTitle.trim(),
        mr_description: mrDesc.trim(),
        file_action: 'auto',
        redact_and_save: redactAndSave,
        save_local_draft: saveLocalDraft,
      });
      setResult(res);
      showToast(
        res.mr_created ? `已创建 Merge Request !${res.mr_iid}` : `已更新现有 Merge Request !${res.mr_iid}`,
        'success',
      );
      onSubmitted(res);
    } catch (err: unknown) {
      if (err instanceof ArchdocApiError && err.code === 'SECRET_CONFIRM_REQUIRED') {
        setNeedRedactConfirm(true);
        showToast('检测到疑似敏感示例字段，请勾选“自动脱敏后提交”再重试', 'warning');
      } else {
        const formatted = formatApiError(err, '提交 MR 失败');
        showToast(`${formatted.title}：${formatted.message}`, 'error');
      }
    } finally {
      setSubmitting(false);
    }
  };

  const repoDisplay = doc.source_repo_name || effectiveRepo?.repo_name || '未绑定文档仓';
  const authLabel =
    effectiveRepo?.auth_source === 'repo_override'
      ? '仓库独立授权'
      : effectiveRepo?.auth_source === 'platform_default'
        ? '平台统一授权'
        : '未配置写授权';

  return (
    <Modal
      open={open}
      onClose={onClose}
      width="580px"
      destroyOnClose
      title={
        <div className="code-archdoc-refdoc-head-title">
          <GitPullRequest size={16} />
          <span>提交 MR 到文档仓</span>
        </div>
      }
      footer={
        result ? (
          <div className="flex-center gap-sm">
            {result.mr_url && (
              <a
                href={result.mr_url}
                target="_blank"
                rel="noreferrer"
                className="btn btn-primary"
              >
                <ExternalLink size={14} />
                <span>打开 MR !{result.mr_iid}</span>
              </a>
            )}
            <button type="button" className="btn btn-secondary" onClick={onClose}>
              关闭
            </button>
          </div>
        ) : (
          <div className="flex-center gap-sm">
            <button
              type="button"
              className="btn btn-secondary"
              disabled={submitting}
              onClick={onClose}
            >
              取消
            </button>
            <button
              type="submit"
              form="submit-refdoc-mr-form"
              className="btn btn-primary"
              disabled={submitting || loadingTarget || (!doc.source_repo_id && !effectiveRepo?.configured)}
            >
              {submitting && <Loader2 size={14} className="code-archdoc-spin" />}
              <span>创建 / 更新 MR</span>
            </button>
          </div>
        )
      }
    >
      {result ? (
        <div className="code-archdoc-docrepo-result">
          <p>
            已将参考文档《{doc.title}》推送至机器人分支{' '}
            <code>{result.source_branch}</code>，并{result.mr_created ? '新建' : '幂等更新'}目标分支{' '}
            <code>{result.target_branch}</code> 的 Merge Request{' '}
            <strong>!{result.mr_iid}</strong>。
          </p>
          <div className="code-archdoc-docrepo-result-meta">
            <span>仓库：{result.repo_name}</span>
            <span>路径：<code>{result.target_path}</code></span>
            <span>提交：<code>{result.commit_id.slice(0, 8)}</code></span>
            <span>凭据：{result.auth_source === 'repo_override' ? '仓库独立授权' : '平台统一授权'}</span>
          </div>
        </div>
      ) : (
        <form id="submit-refdoc-mr-form" className="code-archdoc-docrepo-form" onSubmit={(e) => void handleSubmit(e)}>
          {loadingTarget ? (
            <div className="code-archdoc-loading">
              <Loader2 size={16} className="code-archdoc-spin" />
              <span>正在解析目标文档仓与分支信息...</span>
            </div>
          ) : (
            <div className="code-archdoc-docrepo-inherit-note">
              目标仓库：<strong>{repoDisplay}</strong> · 写授权：<strong>{authLabel}</strong>
              {!doc.source_repo_id && !effectiveRepo?.configured && (
                <span>（当前作用域及其上级尚未配置文档仓，请先在「架构文档全景 → 参考文档」抽屉中配置绑定）</span>
              )}
            </div>
          )}

          <div className="code-archdoc-form-row">
            <div className="code-archdoc-form-field">
              <label className="code-archdoc-form-label" htmlFor="mr-target-path">
                仓内目标路径
              </label>
              <input
                id="mr-target-path"
                type="text"
                className="code-input"
                value={targetPath}
                onChange={(e) => setTargetPath(e.target.value)}
                required
                disabled={submitting}
              />
            </div>
            <div className="code-archdoc-form-field">
              <label className="code-archdoc-form-label" htmlFor="mr-target-branch">
                目标合并分支
              </label>
              <input
                id="mr-target-branch"
                type="text"
                className="code-input"
                value={targetBranch}
                onChange={(e) => setTargetBranch(e.target.value)}
                required
                disabled={submitting}
              />
            </div>
          </div>

          <div className="code-archdoc-form-field">
            <label className="code-archdoc-form-label" htmlFor="mr-commit-msg">
              Commit Message
            </label>
            <input
              id="mr-commit-msg"
              type="text"
              className="code-input"
              value={commitMsg}
              onChange={(e) => setCommitMsg(e.target.value)}
              disabled={submitting}
            />
          </div>

          <div className="code-archdoc-form-field">
            <label className="code-archdoc-form-label" htmlFor="mr-title">
              MR 标题
            </label>
            <input
              id="mr-title"
              type="text"
              className="code-input"
              value={mrTitle}
              onChange={(e) => setMrTitle(e.target.value)}
              disabled={submitting}
            />
          </div>

          <div className="code-archdoc-form-field">
            <label className="code-archdoc-form-label" htmlFor="mr-desc">
              MR 描述（可选）
            </label>
            <textarea
              id="mr-desc"
              className="code-input"
              rows={3}
              placeholder="补充本次架构修订背景与影响范围..."
              value={mrDesc}
              onChange={(e) => setMrDesc(e.target.value)}
              disabled={submitting}
            />
          </div>

          <label className="code-archdoc-checkbox-row">
            <input
              type="checkbox"
              checked={saveLocalDraft}
              onChange={(e) => setSaveLocalDraft(e.target.checked)}
              disabled={submitting}
            />
            <span>同步保存当前精修内容为站内参考文档新版本（供 MR 合入前预览）</span>
          </label>

          {needRedactConfirm && (
            <label className="code-archdoc-checkbox-row code-archdoc-docrepo-warn-check">
              <ShieldAlert size={14} />
              <input
                type="checkbox"
                checked={redactAndSave}
                onChange={(e) => setRedactAndSave(e.target.checked)}
                disabled={submitting}
              />
              <span>确认将检出的疑似敏感示例字段自动替换为 [REDACTED] 后提交</span>
            </label>
          )}
        </form>
      )}
    </Modal>
  );
};

export default SubmitRefDocMRModal;
