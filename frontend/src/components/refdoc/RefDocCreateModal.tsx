import React, { useEffect, useState } from 'react';
import { AlertTriangle, FilePlus2, Loader2, Upload } from 'lucide-react';
import { Modal, useToast } from '@code/common';
import { createRefDoc } from '../../api/refDocs';
import type {
  DocTypeSummaryVO,
  RefDocKind,
  RefDocScopeLevel,
  ReferenceDocDetailVO,
} from '../../types';
import { formatApiError } from '../../utils/errorMessages';

export const REF_DOC_KIND_OPTIONS: Array<{ value: RefDocKind; label: string }> = [
  { value: 'arch_design', label: '架构设计' },
  { value: 'domain_glossary', label: '领域术语' },
  { value: 'interface_spec', label: '接口契约' },
  { value: 'adr_constraint', label: '架构决策约束' },
  { value: 'other', label: '其他参考' },
];

export interface RefDocCreateModalProps {
  open: boolean;
  scopeLevel: RefDocScopeLevel;
  archElementId?: number;
  repoId?: number;
  subdirectory?: string;
  scopeLabel: string;
  docTypes: DocTypeSummaryVO[];
  onClose: () => void;
  onCreated: (doc: ReferenceDocDetailVO) => void;
}

export const RefDocCreateModal: React.FC<RefDocCreateModalProps> = ({
  open,
  scopeLevel,
  archElementId,
  repoId,
  subdirectory,
  scopeLabel,
  docTypes,
  onClose,
  onCreated,
}) => {
  const { showToast } = useToast();

  const [title, setTitle] = useState<string>('');
  const [kind, setKind] = useState<RefDocKind>('arch_design');
  const [summary, setSummary] = useState<string>('');
  const [content, setContent] = useState<string>('');
  const [file, setFile] = useState<File | null>(null);
  const [termsRaw, setTermsRaw] = useState<string>('');
  const [inherit, setInherit] = useState<boolean>(true);
  const [docTypeSlugs, setDocTypeSlugs] = useState<string[]>([]);
  const [confirmRedact, setConfirmRedact] = useState<boolean>(false);
  const [submitting, setSubmitting] = useState<boolean>(false);

  useEffect(() => {
    if (!open) return;
    setConfirmRedact(false);
  }, [open]);

  const resetForm = () => {
    setTitle('');
    setKind('arch_design');
    setSummary('');
    setContent('');
    setFile(null);
    setTermsRaw('');
    setInherit(true);
    setDocTypeSlugs([]);
    setConfirmRedact(false);
  };

  const handleSubmit = async (redactAndSave: boolean) => {
    if (submitting) return;
    if (!title.trim()) {
      showToast('请输入参考文档标题', 'warning');
      return;
    }
    if (!file && !content.trim()) {
      showToast('请粘贴 Markdown 正文或选择上传 .md 文件', 'warning');
      return;
    }

    setSubmitting(true);
    try {
      const terms = termsRaw
        .split(/[,，\n]/)
        .map((s) => s.trim())
        .filter(Boolean);
      const created = await createRefDoc(
        {
          title: title.trim(),
          doc_kind: kind,
          summary_md: summary.trim() || undefined,
          content_md: file ? undefined : content,
          declared_terms: terms,
          redact_and_save: redactAndSave,
          initial_binding: {
            scope_level: scopeLevel,
            arch_element_id: archElementId,
            repo_id: repoId,
            subdirectory: subdirectory || '',
            inherit_to_children: inherit,
            doc_type_slugs: docTypeSlugs,
          },
        },
        file,
      );
      showToast(`参考文档「${created.title}」已创建 (v${created.current_version})`, 'success');
      resetForm();
      onCreated(created);
      onClose();
    } catch (err: unknown) {
      const formatted = formatApiError(err, '创建参考文档失败');
      if (formatted.code === 'SECRET_CONFIRM_REQUIRED') {
        setConfirmRedact(true);
        showToast(formatted.message, 'warning');
      } else {
        showToast(`${formatted.title}：${formatted.message}`, 'error');
      }
    } finally {
      setSubmitting(false);
    }
  };

  return (
    <Modal
      open={open}
      onClose={onClose}
      width="lg"
      destroyOnClose
      title="新建参考文档"
      subtitle={`归属作用域：${scopeLabel}`}
      footer={
        <div className="code-archdoc-reflib-modal-footer">
          <button
            type="button"
            className="btn btn-secondary btn-small"
            disabled={submitting}
            onClick={onClose}
          >
            取消
          </button>
          <button
            type="button"
            className="btn btn-primary btn-small"
            disabled={submitting}
            onClick={() => void handleSubmit(false)}
          >
            {submitting ? <Loader2 size={14} className="code-archdoc-spin" /> : <FilePlus2 size={14} />}
            <span>创建并绑定到当前作用域</span>
          </button>
        </div>
      }
    >
      <div className="code-archdoc-refdoc-form">
        <div className="code-archdoc-field">
          <label className="code-archdoc-field-label">标题 *</label>
          <input
            type="text"
            className="code-input"
            value={title}
            onChange={(e) => setTitle(e.target.value)}
            placeholder="例如：订单状态机与事务设计背景"
          />
        </div>

        <div className="code-archdoc-refdoc-form-row">
          <div className="code-archdoc-field">
            <label className="code-archdoc-field-label">文档分类</label>
            <select
              className="code-select code-select--sm"
              value={kind}
              onChange={(e) => setKind(e.target.value as RefDocKind)}
            >
              {REF_DOC_KIND_OPTIONS.map((opt) => (
                <option key={opt.value} value={opt.value}>
                  {opt.label}
                </option>
              ))}
            </select>
          </div>
          <label className="code-archdoc-radio-label">
            <input
              type="checkbox"
              checked={inherit}
              onChange={(e) => setInherit(e.target.checked)}
            />
            <span>向下继承至子层级</span>
          </label>
        </div>

        <div className="code-archdoc-field">
          <label className="code-archdoc-field-label">
            适用文档类型过滤（不勾选表示全部 DocType 均注入）
          </label>
          <div className="code-archdoc-refdoc-slug-chips">
            {docTypes
              .filter((dt) => dt.is_active)
              .map((dt) => {
                const active = docTypeSlugs.includes(dt.slug);
                return (
                  <label key={dt.slug} className="code-archdoc-radio-label">
                    <input
                      type="checkbox"
                      checked={active}
                      onChange={() =>
                        setDocTypeSlugs((prev) =>
                          active ? prev.filter((s) => s !== dt.slug) : [...prev, dt.slug],
                        )
                      }
                    />
                    <span>{dt.display_name}</span>
                  </label>
                );
              })}
          </div>
        </div>

        <div className="code-archdoc-field">
          <label className="code-archdoc-field-label">
            领域术语白名单（逗号分隔，仅用于 Verifier 降级告警）
          </label>
          <input
            type="text"
            className="code-input"
            value={termsRaw}
            onChange={(e) => setTermsRaw(e.target.value)}
            placeholder="例如：OrderSagaCoordinator, PaymentGateway"
          />
        </div>

        <div className="code-archdoc-field">
          <label className="code-archdoc-field-label">可选摘要（留空则自动提取）</label>
          <textarea
            rows={2}
            className="code-textarea"
            value={summary}
            onChange={(e) => setSummary(e.target.value)}
            placeholder="≤ 300 字符精炼背景摘要"
          />
        </div>

        <div className="code-archdoc-field">
          <label className="code-archdoc-field-label">
            上传 Markdown 文件或直接粘贴正文（≤ 512KB）
          </label>
          <div className="code-archdoc-refdoc-upload-bar">
            <label className="code-archdoc-ghost-btn">
              <Upload size={14} />
              <span>{file ? file.name : '选择 .md 文件'}</span>
              <input
                type="file"
                accept=".md,.markdown,.txt"
                className="code-archdoc-sr-only"
                onChange={(e) => {
                  const f = e.target.files?.[0] ?? null;
                  setFile(f);
                }}
              />
            </label>
            {file && (
              <button
                type="button"
                className="btn btn-text btn-small"
                onClick={() => setFile(null)}
              >
                清除文件
              </button>
            )}
          </div>
          {!file && (
            <textarea
              rows={9}
              className="code-textarea code-archdoc-mono"
              value={content}
              onChange={(e) => setContent(e.target.value)}
              placeholder="# 背景与设计约束&#10;&#10;支持完整 Markdown..."
            />
          )}
        </div>

        {confirmRedact && (
          <div className="code-archdoc-alert code-archdoc-alert--warning">
            <AlertTriangle size={16} />
            <div className="code-archdoc-alert-body">
              <div>检出疑似密钥赋值或高熵敏感片段，可点击下方按钮自动脱敏为 `[REDACTED]` 后保存。</div>
              <button
                type="button"
                className="btn btn-primary btn-small"
                disabled={submitting}
                onClick={() => void handleSubmit(true)}
              >
                自动脱敏并保存
              </button>
            </div>
          </div>
        )}
      </div>
    </Modal>
  );
};

export default RefDocCreateModal;
