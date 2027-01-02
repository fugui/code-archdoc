import React, { useState } from 'react';
import { AlertTriangle, Loader2, Lock, Plus, Square, Trash2 } from 'lucide-react';
import type {
  FrozenBlueprint,
  IntentKind,
  PreGenSessionVO,
  ProposedItemSpec,
} from '../../types';

export interface PreGenStepBlueprintProps {
  session: PreGenSessionVO | null;
  synthesizing: boolean;
  blueprint: FrozenBlueprint | null;
  intentKind: IntentKind;
  onChangeBlueprint: (next: FrozenBlueprint) => void;
  onAbort: () => void;
}

/**
 * Step 3：汇总中态与可编辑冻结《写作蓝图与设计契约》确认面板（ADR-16 §3.2）。
 */
export const PreGenStepBlueprint: React.FC<PreGenStepBlueprintProps> = ({
  session,
  synthesizing,
  blueprint,
  intentKind,
  onChangeBlueprint,
  onAbort,
}) => {
  const [newPath, setNewPath] = useState<string>('');
  const [newSymbol, setNewSymbol] = useState<string>('');
  const [newNote, setNewNote] = useState<string>('');

  const lockedSet = new Set(session?.locked_slot_ids ?? []);

  if (synthesizing || !blueprint) {
    return (
      <div className="code-archdoc-pregen-step">
        <div className="code-archdoc-pregen-synth-loading">
          <Loader2 size={20} className="code-archdoc-spin" />
          <div className="code-archdoc-pregen-synth-text">
            <strong>正在融合代码现状与问答决策整理《写作蓝图与设计契约》...</strong>
            <span className="text-muted">整理完成后您仍可逐项微调目标、章节要点与拟新增契约清单。</span>
          </div>
          {synthesizing && (
            <button type="button" className="btn btn-danger btn-small" onClick={onAbort}>
              <Square size={12} />
              <span>中断汇总</span>
            </button>
          )}
        </div>
      </div>
    );
  }

  const updateSlotExtra = (slotId: string, extraInstruction: string) => {
    const nextOutline = (blueprint.slot_outline ?? []).map((item) =>
      item.slot_id === slotId ? { ...item, extra_instruction: extraInstruction } : item,
    );
    onChangeBlueprint({ ...blueprint, slot_outline: nextOutline });
  };

  const addProposedItem = () => {
    const fp = newPath.trim();
    if (!fp) return;
    const item: ProposedItemSpec = {
      file_path: fp,
      symbol_kind: newSymbol.trim() ? 'symbol' : 'file',
      fq_symbol: newSymbol.trim() || undefined,
      note: newNote.trim() || undefined,
    };
    onChangeBlueprint({
      ...blueprint,
      proposed_items: [...(blueprint.proposed_items ?? []), item],
    });
    setNewPath('');
    setNewSymbol('');
    setNewNote('');
  };

  const removeProposedItem = (idx: number) => {
    const next = (blueprint.proposed_items ?? []).filter((_, i) => i !== idx);
    onChangeBlueprint({ ...blueprint, proposed_items: next });
  };

  return (
    <div className="code-archdoc-pregen-step">
      {session?.context_drift && (
        <div className="code-archdoc-pregen-drift-banner">
          <div className="code-archdoc-pregen-drift-text">
            <AlertTriangle size={15} />
            <span>
              当前基线提交或参考文档已变更，确认蓝图后系统将在正式生成时自动基于最新代码快照重建会话。
            </span>
          </div>
        </div>
      )}

      <div className="code-archdoc-pregen-section">
        <div className="code-archdoc-field-label">1. 目标、约束与 Non-Goals（可直接微调后冻结）</div>
        <div className="code-archdoc-brief-field">
          <label className="code-archdoc-field-label" htmlFor="pregen-bp-goal">
            核心目标
          </label>
          <textarea
            id="pregen-bp-goal"
            className="code-archdoc-textarea"
            rows={2}
            maxLength={2000}
            value={blueprint.goal}
            onChange={(e) => onChangeBlueprint({ ...blueprint, goal: e.target.value })}
          />
        </div>
        <div className="code-archdoc-brief-grid-2">
          <div className="code-archdoc-brief-field">
            <label className="code-archdoc-field-label" htmlFor="pregen-bp-constraints">
              已知约束
            </label>
            <textarea
              id="pregen-bp-constraints"
              className="code-archdoc-textarea"
              rows={2}
              maxLength={1000}
              value={blueprint.constraints ?? ''}
              onChange={(e) => onChangeBlueprint({ ...blueprint, constraints: e.target.value })}
            />
          </div>
          <div className="code-archdoc-brief-field">
            <label className="code-archdoc-field-label" htmlFor="pregen-bp-nongoals">
              明确不做（Non-Goals）
            </label>
            <textarea
              id="pregen-bp-nongoals"
              className="code-archdoc-textarea"
              rows={2}
              maxLength={1000}
              value={blueprint.non_goals ?? ''}
              onChange={(e) => onChangeBlueprint({ ...blueprint, non_goals: e.target.value })}
            />
          </div>
        </div>
      </div>

      <div className="code-archdoc-pregen-section">
        <div className="code-archdoc-field-label">
          2. 已敲定决策 ({blueprint.decisions?.length ?? 0}) 与待确认假设 ({blueprint.assumptions?.length ?? 0})
        </div>
        {(blueprint.decisions ?? []).length > 0 && (
          <div className="code-archdoc-pregen-table-wrap">
            <table className="code-archdoc-pregen-table">
              <thead>
                <tr>
                  <th>决策项</th>
                  <th>选定方案</th>
                  <th>依据</th>
                  <th>来源</th>
                </tr>
              </thead>
              <tbody>
                {blueprint.decisions.map((d, idx) => (
                  <tr key={`${d.question_id ?? idx}-${idx}`}>
                    <td>{d.question_title}</td>
                    <td>{d.chosen}</td>
                    <td>
                      {d.evidence ? <code className="code-archdoc-mono">{d.evidence}</code> : '—'}
                    </td>
                    <td>
                      {d.is_default_assumption ? (
                        <span className="code-badge code-badge--warning">默认假设</span>
                      ) : (
                        <span className="code-badge code-badge--primary">已确认</span>
                      )}
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        )}
        {(blueprint.assumptions ?? []).length > 0 && (
          <div className="code-archdoc-pregen-assumptions-box">
            <div className="code-archdoc-pregen-finding-title">待确认假设清单</div>
            <ul className="code-archdoc-pregen-finding-list">
              {blueprint.assumptions.map((a, idx) => (
                <li key={idx}>
                  <strong>{a.item}</strong>
                  {a.reason && <span className="text-muted"> — {a.reason}</span>}
                </li>
              ))}
            </ul>
          </div>
        )}
      </div>

      <div className="code-archdoc-pregen-section">
        <div className="code-archdoc-field-label">
          3. 逐槽位写作提纲 ({blueprint.slot_outline?.length ?? 0})
        </div>
        <div className="code-archdoc-pregen-slot-list">
          {(blueprint.slot_outline ?? []).map((sl) => {
            const isLocked = lockedSet.has(sl.slot_id);
            return (
              <div key={sl.slot_id} className="code-archdoc-pregen-slot-card">
                <div className="code-archdoc-pregen-slot-head">
                  <code className="code-archdoc-mono">{sl.slot_id}</code>
                  {isLocked && (
                    <span className="code-badge code-badge--warning">
                      <Lock size={11} /> 锁定保护，本次不重写
                    </span>
                  )}
                </div>
                {(sl.focus_points ?? []).length > 0 && (
                  <ul className="code-archdoc-pregen-slot-points">
                    {sl.focus_points.map((pt, i) => (
                      <li key={i}>{pt}</li>
                    ))}
                  </ul>
                )}
                {!isLocked && (
                  <input
                    type="text"
                    className="code-input code-archdoc-input-full"
                    placeholder="可选：为该槽位追加单章补充写作指令..."
                    value={sl.extra_instruction ?? ''}
                    onChange={(e) => updateSlotExtra(sl.slot_id, e.target.value)}
                  />
                )}
              </div>
            );
          })}
        </div>
      </div>

      {intentKind === 'feature_design' && (
        <div className="code-archdoc-pregen-section">
          <div className="code-archdoc-field-label">
            4. 拟新增契约清单 ({blueprint.proposed_items?.length ?? 0})
          </div>
          <div className="code-archdoc-pregen-assumption-hint">
            以下拟新增文件/符号在代码正式落地前将标记为 <strong>拟新增契约（proposed_design）</strong>，供审阅人核对且不按缺失代码阻断；代码落地后刷新文档将自动转正为真实代码证据。
          </div>
          {(blueprint.proposed_items ?? []).length > 0 && (
            <div className="code-archdoc-pregen-proposed-list">
              {(blueprint.proposed_items ?? []).map((item, idx) => (
                <div key={`${item.file_path}-${idx}`} className="code-archdoc-pregen-proposed-row">
                  <div className="code-archdoc-pregen-proposed-info">
                    <code className="code-archdoc-mono">{item.file_path}</code>
                    {item.fq_symbol && (
                      <span className="code-badge code-badge--purple">{item.fq_symbol}</span>
                    )}
                    {item.note && <span className="text-secondary">{item.note}</span>}
                  </div>
                  <button
                    type="button"
                    className="btn btn-text btn-small"
                    aria-label={`移除拟新增项 ${item.file_path}`}
                    onClick={() => removeProposedItem(idx)}
                  >
                    <Trash2 size={13} />
                  </button>
                </div>
              ))}
            </div>
          )}
          <div className="code-archdoc-pregen-proposed-add">
            <input
              type="text"
              className="code-input code-archdoc-input-full"
              placeholder="拟新增相对路径，如 motion/estop_coordinator.h"
              value={newPath}
              onChange={(e) => setNewPath(e.target.value)}
            />
            <input
              type="text"
              className="code-input code-archdoc-input-full"
              placeholder="拟新增符号名（选填）"
              value={newSymbol}
              onChange={(e) => setNewSymbol(e.target.value)}
            />
            <input
              type="text"
              className="code-input code-archdoc-input-full"
              placeholder="说明（选填）"
              value={newNote}
              onChange={(e) => setNewNote(e.target.value)}
            />
            <button
              type="button"
              className="btn btn-secondary btn-small"
              disabled={!newPath.trim()}
              onClick={addProposedItem}
            >
              <Plus size={13} />
              <span>添加</span>
            </button>
          </div>
        </div>
      )}
    </div>
  );
};

export default PreGenStepBlueprint;
