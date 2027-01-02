import React, { useMemo, useState } from 'react';
import {
  AlertTriangle,
  CheckCheck,
  ChevronDown,
  ChevronRight,
  Loader2,
  MessageSquarePlus,
  RefreshCw,
  Square,
} from 'lucide-react';
import type {
  PreGenAnswer,
  PreGenQuestion,
  PreGenSessionVO,
  PreGenToolTraceItem,
} from '../../types';
import {
  findUnansweredQuestions,
  getQuestionPriorityLabel,
  sortPreGenQuestions,
} from '../../utils/pregenUtils';

export interface PreGenStepQAProps {
  session: PreGenSessionVO | null;
  analyzing: boolean;
  currentStage: string;
  toolTraces: PreGenToolTraceItem[];
  answerMap: Record<string, PreGenAnswer>;
  followUpHint: string;
  onChangeFollowUpHint: (val: string) => void;
  onChangeAnswer: (questionId: string, next: PreGenAnswer) => void;
  onAdoptAllRecommended: () => void;
  onTriggerFollowUp: () => void;
  onReanalyze?: () => void;
  onAbort: () => void;
}

function stageDisplayLabel(stage: string): string {
  switch (stage) {
    case 'preparing_workspace':
      return '正在准备只读代码工作区与参考文档视图...';
    case 'exploring_code':
      return 'OpenCode 正在只读探索源码与参考文档并提炼澄清问题...';
    default:
      return '正在执行预分析探索...';
  }
}

function priorityBadgeClass(priority: PreGenQuestion['priority']): string {
  switch (priority) {
    case 'core_decision':
      return 'code-badge code-badge--danger';
    case 'boundary':
      return 'code-badge code-badge--warning';
    case 'detail':
      return 'code-badge code-badge--muted';
  }
}

/**
 * Step 2：代码与参考文档预分析 SSE 轨迹、三栏发现摘要与结构化澄清问答卡片（ADR-16 §3.2）。
 */
export const PreGenStepQA: React.FC<PreGenStepQAProps> = ({
  session,
  analyzing,
  currentStage,
  toolTraces,
  answerMap,
  followUpHint,
  onChangeFollowUpHint,
  onChangeAnswer,
  onAdoptAllRecommended,
  onTriggerFollowUp,
  onReanalyze,
  onAbort,
}) => {
  const [traceExpanded, setTraceExpanded] = useState<boolean>(true);
  const [showFollowUpBox, setShowFollowUpBox] = useState<boolean>(false);

  const rounds = useMemo(() => session?.rounds ?? [], [session]);
  const findings = session?.findings;
  const unanswered = useMemo(() => findUnansweredQuestions(rounds, answerMap), [rounds, answerMap]);
  const canFollowUp = Boolean(
    session && !analyzing && session.round_count < (session.max_rounds || 2),
  );

  const toggleOption = (q: PreGenQuestion, optId: string) => {
    const prev = answerMap[q.id] ?? {
      question_id: q.id,
      selected_option_ids: [],
      custom_text: '',
      skipped: false,
    };
    let nextIds: string[];
    if (q.allow_multiple) {
      const exists = (prev.selected_option_ids ?? []).includes(optId);
      nextIds = exists
        ? (prev.selected_option_ids ?? []).filter((id) => id !== optId)
        : [...(prev.selected_option_ids ?? []), optId];
    } else {
      nextIds = [optId];
    }
    onChangeAnswer(q.id, {
      ...prev,
      question_id: q.id,
      selected_option_ids: nextIds,
      skipped: false,
    });
  };

  return (
    <div className="code-archdoc-pregen-step">
      {session?.context_drift && (
        <div className="code-archdoc-pregen-drift-banner">
          <div className="code-archdoc-pregen-drift-text">
            <AlertTriangle size={15} />
            <span>
              代码提交或参考文档已更新，建议重新分析；也可按当前问答继续（正式生成时自动基于最新快照重建会话）。
            </span>
          </div>
          {onReanalyze && !analyzing && (
            <button
              type="button"
              className="btn btn-secondary btn-small"
              onClick={onReanalyze}
            >
              <RefreshCw size={13} />
              <span>重新分析</span>
            </button>
          )}
        </div>
      )}

      {session?.last_error && !analyzing && (
        <div className="code-archdoc-pregen-error-banner">
          <AlertTriangle size={14} />
          <span>{session.last_error}</span>
        </div>
      )}

      {(analyzing || toolTraces.length > 0) && (
        <div className="code-archdoc-pregen-trace-box">
          <div className="code-archdoc-pregen-trace-head">
            <button
              type="button"
              className="code-archdoc-pregen-trace-toggle"
              onClick={() => setTraceExpanded((v) => !v)}
            >
              {traceExpanded ? <ChevronDown size={14} /> : <ChevronRight size={14} />}
              {analyzing && <Loader2 size={14} className="code-archdoc-spin" />}
              <span>
                {analyzing
                  ? stageDisplayLabel(currentStage)
                  : `只读预分析轨迹（共 ${toolTraces.length} 条工具调用）`}
              </span>
            </button>
            {analyzing && (
              <button
                type="button"
                className="btn btn-danger btn-small"
                onClick={onAbort}
              >
                <Square size={12} />
                <span>中断探索</span>
              </button>
            )}
          </div>
          {traceExpanded && toolTraces.length > 0 && (
            <div className="code-archdoc-pregen-trace-list">
              {toolTraces.map((tr, idx) => (
                <div key={`${tr.round}-${idx}`} className="code-archdoc-pregen-trace-item">
                  <span className="code-badge code-badge--muted">R{tr.round}</span>
                  <code className="code-archdoc-mono">{tr.tool_name}</code>
                  <span className="text-secondary">{tr.summary}</span>
                </div>
              ))}
            </div>
          )}
        </div>
      )}

      {findings && (
        <div className="code-archdoc-pregen-findings-grid">
          <div className="code-archdoc-pregen-finding-col">
            <div className="code-archdoc-pregen-finding-title">
              代码现状切入点 ({findings.code_findings?.length ?? 0})
            </div>
            {(findings.code_findings ?? []).length === 0 ? (
              <div className="text-muted">暂无显式切入点</div>
            ) : (
              <ul className="code-archdoc-pregen-finding-list">
                {findings.code_findings.map((cf, i) => (
                  <li key={`${cf.file_path}-${i}`}>
                    <div>{cf.summary}</div>
                    <code className="code-archdoc-mono code-archdoc-pregen-evidence-tag">
                      {cf.file_path}
                      {cf.line_start ? `:${cf.line_start}` : ''}
                      {cf.line_end && cf.line_end !== cf.line_start ? `-${cf.line_end}` : ''}
                    </code>
                  </li>
                ))}
              </ul>
            )}
          </div>

          <div className="code-archdoc-pregen-finding-col">
            <div className="code-archdoc-pregen-finding-title">
              上位参考文档约束 ({findings.ref_doc_constraints?.length ?? 0})
            </div>
            {(findings.ref_doc_constraints ?? []).length === 0 ? (
              <div className="text-muted">未命中额外参考文档约束</div>
            ) : (
              <ul className="code-archdoc-pregen-finding-list">
                {findings.ref_doc_constraints.map((rc, i) => (
                  <li key={`${rc.ref_doc_id ?? 0}-${i}`}>
                    <div>{rc.constraint}</div>
                    {rc.ref_doc_id ? (
                      <code className="code-archdoc-mono code-archdoc-pregen-evidence-tag">
                        ref_doc:{rc.ref_doc_id}@v{rc.version || 1}
                      </code>
                    ) : null}
                  </li>
                ))}
              </ul>
            )}
          </div>

          <div className="code-archdoc-pregen-finding-col">
            <div className="code-archdoc-pregen-finding-title">
              潜在冲突 / 跨模块影响面 ({findings.impact_risks?.length ?? 0})
            </div>
            {(findings.impact_risks ?? []).length === 0 ? (
              <div className="text-muted">暂未发现显著跨模块冲突</div>
            ) : (
              <ul className="code-archdoc-pregen-finding-list">
                {findings.impact_risks.map((ir, i) => (
                  <li key={`${ir.evidence ?? ''}-${i}`}>
                    <div>{ir.summary}</div>
                    {ir.evidence && (
                      <code className="code-archdoc-mono code-archdoc-pregen-evidence-tag">
                        {ir.evidence}
                      </code>
                    )}
                  </li>
                ))}
              </ul>
            )}
          </div>
        </div>
      )}

      {rounds.length > 0 && (
        <div className="code-archdoc-pregen-qa-section">
          <div className="code-archdoc-pregen-qa-toolbar">
            <div className="code-archdoc-field-label">
              结构化澄清问答（第 {session?.round_count ?? rounds.length} / {session?.max_rounds ?? 2} 轮）
            </div>
            <div className="code-archdoc-pregen-qa-actions">
              <button
                type="button"
                className="btn btn-secondary btn-small"
                disabled={analyzing}
                onClick={onAdoptAllRecommended}
              >
                <CheckCheck size={13} />
                <span>一键采纳全部推荐</span>
              </button>
              {canFollowUp && (
                <button
                  type="button"
                  className="btn btn-secondary btn-small"
                  onClick={() => setShowFollowUpBox((v) => !v)}
                >
                  <MessageSquarePlus size={13} />
                  <span>再追问一轮</span>
                </button>
              )}
            </div>
          </div>

          {showFollowUpBox && canFollowUp && (
            <div className="code-archdoc-pregen-followup-box">
              <input
                type="text"
                className="code-input code-archdoc-input-full"
                placeholder="可选：补充希望 AI 进一步深挖的边界或约束，再点击发起追问..."
                value={followUpHint}
                onChange={(e) => onChangeFollowUpHint(e.target.value)}
              />
              <button
                type="button"
                className="btn btn-primary btn-small"
                onClick={() => {
                  setShowFollowUpBox(false);
                  onTriggerFollowUp();
                }}
              >
                发起第 {(session?.round_count ?? 1) + 1} 轮追问
              </button>
            </div>
          )}

          {unanswered.length > 0 && !analyzing && (
            <div className="code-archdoc-pregen-assumption-hint">
              当前有 <strong>{unanswered.length}</strong> 题尚未作答；直接整理蓝图时，未作答项将按推荐方案显式写入《待确认假设》清单，不会静默脑补。
            </div>
          )}

          {rounds.map((r) => (
            <div key={r.round} className="code-archdoc-pregen-round-group">
              {rounds.length > 1 && (
                <div className="code-archdoc-pregen-round-badge">第 {r.round} 轮问题</div>
              )}
              <div className="code-archdoc-pregen-question-list">
                {sortPreGenQuestions(r.questions ?? []).map((q) => {
                  const ans = answerMap[q.id];
                  const selectedIds = ans?.selected_option_ids ?? [];
                  return (
                    <div key={q.id} className="code-archdoc-pregen-question-card">
                      <div className="code-archdoc-pregen-question-head">
                        <span className={priorityBadgeClass(q.priority)}>
                          {getQuestionPriorityLabel(q.priority)}
                        </span>
                        <span className="code-archdoc-pregen-question-title">{q.title}</span>
                        {q.allow_multiple && (
                          <span className="code-badge code-badge--muted">可多选</span>
                        )}
                      </div>
                      <div className="code-archdoc-pregen-question-prompt">{q.prompt}</div>
                      {q.evidence && (
                        <div className="code-archdoc-pregen-question-evidence">
                          依据：<code className="code-archdoc-mono">{q.evidence}</code>
                        </div>
                      )}
                      <div className="code-archdoc-pregen-options">
                        {q.options.map((opt) => {
                          const checked = selectedIds.includes(opt.id);
                          return (
                            <label
                              key={opt.id}
                              className={`code-archdoc-pregen-option ${
                                checked ? 'code-archdoc-pregen-option--checked' : ''
                              }`}
                            >
                              <input
                                type={q.allow_multiple ? 'checkbox' : 'radio'}
                                name={`pregen-q-${q.id}`}
                                checked={checked}
                                disabled={analyzing}
                                onChange={() => toggleOption(q, opt.id)}
                              />
                              <div className="code-archdoc-pregen-option-body">
                                <div className="code-archdoc-pregen-option-label-row">
                                  <span>{opt.label}</span>
                                  {opt.recommended && (
                                    <span className="code-badge code-badge--primary">推荐</span>
                                  )}
                                </div>
                                {opt.reason && (
                                  <div className="code-archdoc-pregen-option-reason">{opt.reason}</div>
                                )}
                              </div>
                            </label>
                          );
                        })}
                      </div>
                      <input
                        type="text"
                        className="code-input code-archdoc-input-full code-archdoc-pregen-custom-input"
                        maxLength={500}
                        disabled={analyzing}
                        placeholder="自定义补充说明（选填，最多 500 字）"
                        value={ans?.custom_text ?? ''}
                        onChange={(e) =>
                          onChangeAnswer(q.id, {
                            question_id: q.id,
                            selected_option_ids: selectedIds,
                            custom_text: e.target.value,
                            skipped: false,
                          })
                        }
                      />
                    </div>
                  );
                })}
              </div>
            </div>
          ))}
        </div>
      )}
    </div>
  );
};

export default PreGenStepQA;
