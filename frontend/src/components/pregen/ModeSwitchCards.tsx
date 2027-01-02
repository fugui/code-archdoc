import React from 'react';
import { CheckCircle2, Compass, RotateCcw, Trash2, Zap } from 'lucide-react';
import type { InteractionMode } from '../../types';

export interface ActiveDraftSummary {
  id: number;
  docTypeDisplayName: string;
  refName: string;
  stepLabel: string;
  contextDrift?: boolean;
}

export interface ModeSwitchCardsProps {
  mode: InteractionMode;
  batchMode?: boolean;
  guidedDisabled?: boolean;
  guidedDisabledHint?: string;
  onChangeMode: (next: InteractionMode) => void;
  activeDraft?: ActiveDraftSummary | null;
  onResumeDraft?: () => void;
  onDiscardDraft?: () => void;
  discardingDraft?: boolean;
}

/**
 * 弹窗顶层双模式切换卡（ADR-16 §3.1）：显式区分「直接反推（快捷轨）」与「引导共创（深度轨）」，
 * 并支持在下方渲染本人未完成引导共创草稿的精确恢复横幅。
 */
export const ModeSwitchCards: React.FC<ModeSwitchCardsProps> = ({
  mode,
  batchMode = false,
  guidedDisabled = false,
  guidedDisabledHint,
  onChangeMode,
  activeDraft = null,
  onResumeDraft,
  onDiscardDraft,
  discardingDraft = false,
}) => {
  const isGuidedLocked = batchMode || guidedDisabled;

  return (
    <div className="code-archdoc-mode-switch-wrap">
      <div className="code-archdoc-mode-cards" role="radiogroup" aria-label="文档生成交互模式">
        <button
          type="button"
          role="radio"
          aria-checked={mode === 'direct'}
          className={`code-archdoc-mode-card ${
            mode === 'direct' ? 'code-archdoc-mode-card--active' : ''
          }`}
          onClick={() => onChangeMode('direct')}
        >
          <div className="code-archdoc-mode-card-head">
            <span className="code-archdoc-mode-card-icon code-archdoc-mode-card-icon--direct">
              <Zap size={15} />
            </span>
            <span className="code-archdoc-mode-card-title">直接反推</span>
            <span className="code-badge code-badge--muted">快捷轨</span>
            {mode === 'direct' && (
              <CheckCircle2 size={16} className="code-archdoc-mode-card-check" aria-hidden="true" />
            )}
          </div>
          <div className="code-archdoc-mode-card-desc">
            基于当前源码快速生成，支持多篇与批量，适合日常同步与补档
          </div>
        </button>

        <button
          type="button"
          role="radio"
          aria-checked={mode === 'guided'}
          disabled={isGuidedLocked}
          title={
            batchMode
              ? '批量多模块模式仅支持直接反推'
              : guidedDisabledHint || undefined
          }
          className={`code-archdoc-mode-card ${
            mode === 'guided' ? 'code-archdoc-mode-card--active' : ''
          } ${isGuidedLocked ? 'code-archdoc-mode-card--disabled' : ''}`}
          onClick={() => {
            if (!isGuidedLocked) {
              onChangeMode('guided');
            }
          }}
        >
          <div className="code-archdoc-mode-card-head">
            <span className="code-archdoc-mode-card-icon code-archdoc-mode-card-icon--guided">
              <Compass size={15} />
            </span>
            <span className="code-archdoc-mode-card-title">引导共创</span>
            <span className="code-badge code-badge--purple">单篇深度</span>
            {mode === 'guided' && (
              <CheckCircle2 size={16} className="code-archdoc-mode-card-check" aria-hidden="true" />
            )}
          </div>
          <div className="code-archdoc-mode-card-desc">
            {batchMode
              ? '批量模式已锁定为直接反推；单模块或整仓入口可开启引导共创'
              : guidedDisabled && guidedDisabledHint
                ? guidedDisabledHint
                : '先探索源码并澄清关键问题，确认蓝图后再生成，适合核心模块深挖与方案设计'}
          </div>
        </button>
      </div>

      {!batchMode && activeDraft && (
        <div className="code-archdoc-pregen-draft-banner">
          <div className="code-archdoc-pregen-draft-banner-text">
            <span>
              检测到未完成的《<strong>{activeDraft.docTypeDisplayName}</strong>》引导共创草稿（分支{' '}
              <code className="code-archdoc-mono">{activeDraft.refName}</code> · {activeDraft.stepLabel}）
            </span>
            {activeDraft.contextDrift && (
              <span className="code-badge code-badge--warning">代码或参考文档已更新</span>
            )}
          </div>
          <div className="code-archdoc-pregen-draft-banner-actions">
            {onResumeDraft && (
              <button
                type="button"
                className="btn btn-primary btn-small"
                onClick={onResumeDraft}
              >
                <RotateCcw size={13} />
                <span>继续草稿</span>
              </button>
            )}
            {onDiscardDraft && (
              <button
                type="button"
                className="btn btn-text btn-small"
                disabled={discardingDraft}
                onClick={onDiscardDraft}
              >
                <Trash2 size={13} />
                <span>{discardingDraft ? '丢弃中...' : '丢弃'}</span>
              </button>
            )}
          </div>
        </div>
      )}
    </div>
  );
};

export default ModeSwitchCards;
