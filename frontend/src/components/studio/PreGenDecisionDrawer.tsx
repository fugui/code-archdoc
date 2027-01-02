import React, { useEffect, useState } from 'react';
import {
  AlertTriangle,
  CheckCircle2,
  ClipboardCheck,
  FilePlus2,
  Loader2,
  SearchCheck,
} from 'lucide-react';
import { Drawer, EmptyState } from '@code/common';
import { getPreGenSession } from '../../api/pregen';
import type { PreGenSessionVO } from '../../types';
import { formatApiError } from '../../utils/errorMessages';
import { shortSha } from '../../utils/urlQuery';

export interface PreGenDecisionDrawerProps {
  open: boolean;
  sessionId: number | null;
  onClose: () => void;
}

export const PreGenDecisionDrawer: React.FC<PreGenDecisionDrawerProps> = ({
  open,
  sessionId,
  onClose,
}) => {
  const [loading, setLoading] = useState<boolean>(false);
  const [errorMsg, setErrorMsg] = useState<string>('');
  const [session, setSession] = useState<PreGenSessionVO | null>(null);

  useEffect(() => {
    if (!open || !sessionId) return;
    let active = true;
    setLoading(true);
    setErrorMsg('');
    void getPreGenSession(sessionId)
      .then((res) => {
        if (active) setSession(res);
      })
      .catch((err: unknown) => {
        if (!active) return;
        setSession(null);
        setErrorMsg(formatApiError(err, '加载立项与问答决策档案失败').message);
      })
      .finally(() => {
        if (active) setLoading(false);
      });
    return () => {
      active = false;
    };
  }, [open, sessionId]);

  const bp = session?.frozen_blueprint ?? null;
  const effectiveGoal = bp?.goal || session?.user_brief?.goal || '';
  const effectiveConstraints = bp?.constraints || session?.user_brief?.constraints || '';
  const effectiveNonGoals = bp?.non_goals || session?.user_brief?.non_goals || '';
  const decisions = bp?.decisions ?? [];
  const assumptions = bp?.assumptions ?? [];
  const proposedItems = bp?.proposed_items ?? [];
  const codeFindings = session?.findings?.code_findings ?? [];
  const refConstraints = session?.findings?.ref_doc_constraints ?? [];
  const impactRisks = session?.findings?.impact_risks ?? [];

  return (
    <Drawer
      open={open}
      onClose={onClose}
      width="min(680px, 92vw)"
      destroyOnClose
      title={
        <div className="code-archdoc-pregen-drawer-title">
          <ClipboardCheck size={17} />
          <span>立项与问答决策档案</span>
          {session && (
            <>
              <span className="code-badge code-badge--primary">
                {session.intent_kind === 'feature_design' ? '新特性 / 变更设计' : '现状代码深度剖析'}
              </span>
              <span className="code-badge code-badge--muted">
                {session.doc_type_display_name || session.doc_type_slug}
              </span>
            </>
          )}
        </div>
      }
    >
      <div className="code-archdoc-pregen-drawer-body">
        {loading && (
          <div className="code-archdoc-loading">
            <Loader2 size={16} className="code-archdoc-spin" />
            <span>正在读取只读立项与问答决策记录...</span>
          </div>
        )}

        {!loading && errorMsg && (
          <div className="code-archdoc-alert code-archdoc-alert--danger">
            <AlertTriangle size={16} />
            <div className="code-archdoc-alert-body">
              <div className="code-archdoc-alert-title">无法读取立项决策档案</div>
              <div>{errorMsg}</div>
            </div>
          </div>
        )}

        {!loading && !errorMsg && !session && (
          <EmptyState
            compact
            type="data"
            title="暂无立项决策记录"
            description="该文档修订未关联引导共创前置会话。"
          />
        )}

        {!loading && session && (
          <>
            <div className="code-archdoc-pregen-drawer-meta">
              <span className="code-badge code-badge--muted">会话 #{session.id}</span>
              <span className="code-badge code-badge--muted">
                分支 {session.ref_name || 'master'}
              </span>
              {session.commit_sha && (
                <span className="code-badge code-badge--muted">
                  基线 {shortSha(session.commit_sha)}
                </span>
              )}
              <span className="code-badge code-badge--muted">
                共 {session.round_count} 轮澄清问答
              </span>
              {session.generated_task_id && (
                <span className="code-badge code-badge--muted">
                  关联任务 #{session.generated_task_id}
                </span>
              )}
            </div>

            <section className="code-archdoc-pregen-drawer-section">
              <h4 className="code-archdoc-pregen-drawer-heading">核心目标与边界范围</h4>
              <div className="code-archdoc-pregen-drawer-kv">
                <div className="code-archdoc-pregen-drawer-kv-row">
                  <span className="code-archdoc-pregen-drawer-kv-label">核心目标</span>
                  <div className="code-archdoc-pregen-drawer-kv-val">
                    {effectiveGoal || '未填写'}
                  </div>
                </div>
                {effectiveConstraints && (
                  <div className="code-archdoc-pregen-drawer-kv-row">
                    <span className="code-archdoc-pregen-drawer-kv-label">已知约束</span>
                    <div className="code-archdoc-pregen-drawer-kv-val">{effectiveConstraints}</div>
                  </div>
                )}
                {effectiveNonGoals && (
                  <div className="code-archdoc-pregen-drawer-kv-row">
                    <span className="code-archdoc-pregen-drawer-kv-label">明确不做</span>
                    <div className="code-archdoc-pregen-drawer-kv-val">{effectiveNonGoals}</div>
                  </div>
                )}
              </div>
            </section>

            <section className="code-archdoc-pregen-drawer-section">
              <h4 className="code-archdoc-pregen-drawer-heading">
                <CheckCircle2 size={14} />
                <span>关键问答决策（{decisions.length} 项）</span>
              </h4>
              {decisions.length === 0 ? (
                <div className="text-muted">无冻结问答决策记录。</div>
              ) : (
                <div className="code-archdoc-pregen-drawer-list">
                  {decisions.map((d, idx) => (
                    <div
                      key={`${d.question_id || idx}-${d.question_title}`}
                      className="code-archdoc-pregen-drawer-card"
                    >
                      <div className="code-archdoc-pregen-drawer-card-head">
                        <span className="code-archdoc-pregen-drawer-card-title">
                          {d.question_title}
                        </span>
                        {d.is_default_assumption ? (
                          <span className="code-badge code-badge--warning">推荐默认假设</span>
                        ) : (
                          <span className="code-badge code-badge--success">人工确认</span>
                        )}
                      </div>
                      <div className="code-archdoc-pregen-drawer-card-body">{d.chosen}</div>
                      {d.evidence && (
                        <div className="code-archdoc-pregen-drawer-card-foot">
                          <code className="code-archdoc-mono">{d.evidence}</code>
                        </div>
                      )}
                    </div>
                  ))}
                </div>
              )}
            </section>

            {assumptions.length > 0 && (
              <section className="code-archdoc-pregen-drawer-section">
                <h4 className="code-archdoc-pregen-drawer-heading">
                  <AlertTriangle size={14} />
                  <span>未答默认假设清单（{assumptions.length} 项）</span>
                </h4>
                <ul className="code-archdoc-pregen-drawer-bullets">
                  {assumptions.map((a, idx) => (
                    <li key={`${idx}-${a.item}`}>
                      <strong>{a.item}</strong>
                      {a.reason && <span className="text-muted"> — {a.reason}</span>}
                    </li>
                  ))}
                </ul>
              </section>
            )}

            {proposedItems.length > 0 && (
              <section className="code-archdoc-pregen-drawer-section">
                <h4 className="code-archdoc-pregen-drawer-heading">
                  <FilePlus2 size={14} />
                  <span>立项申报的拟新增契约（{proposedItems.length} 项）</span>
                </h4>
                <div className="code-archdoc-pregen-drawer-list">
                  {proposedItems.map((it, idx) => (
                    <div
                      key={`${idx}-${it.file_path}-${it.fq_symbol || ''}`}
                      className="code-archdoc-pregen-drawer-card"
                    >
                      <div className="code-archdoc-pregen-drawer-card-head">
                        <code className="code-archdoc-mono">{it.file_path}</code>
                        {it.symbol_kind && (
                          <span className="code-badge code-badge--purple">{it.symbol_kind}</span>
                        )}
                      </div>
                      {it.fq_symbol && (
                        <div className="code-archdoc-pregen-drawer-card-body">
                          符号：<code className="code-archdoc-mono">{it.fq_symbol}</code>
                        </div>
                      )}
                      {it.note && (
                        <div className="code-archdoc-pregen-drawer-card-foot text-muted">
                          {it.note}
                        </div>
                      )}
                    </div>
                  ))}
                </div>
              </section>
            )}

            {(codeFindings.length > 0 || refConstraints.length > 0 || impactRisks.length > 0) && (
              <section className="code-archdoc-pregen-drawer-section">
                <h4 className="code-archdoc-pregen-drawer-heading">
                  <SearchCheck size={14} />
                  <span>预分析基线发现与影响面</span>
                </h4>
                {codeFindings.length > 0 && (
                  <ul className="code-archdoc-pregen-drawer-bullets">
                    {codeFindings.map((cf, idx) => (
                      <li key={`cf-${idx}`}>
                        <code className="code-archdoc-mono">
                          {cf.file_path}
                          {cf.line_start ? `:${cf.line_start}` : ''}
                        </code>{' '}
                        <span>{cf.summary}</span>
                      </li>
                    ))}
                  </ul>
                )}
                {refConstraints.length > 0 && (
                  <ul className="code-archdoc-pregen-drawer-bullets">
                    {refConstraints.map((rc, idx) => (
                      <li key={`rc-${idx}`}>
                        <span className="code-badge code-badge--muted">参考约束</span>{' '}
                        <span>{rc.constraint}</span>
                      </li>
                    ))}
                  </ul>
                )}
                {impactRisks.length > 0 && (
                  <ul className="code-archdoc-pregen-drawer-bullets">
                    {impactRisks.map((ir, idx) => (
                      <li key={`ir-${idx}`}>
                        <span className="code-badge code-badge--warning">影响风险</span>{' '}
                        <span>{ir.summary}</span>
                        {ir.evidence && (
                          <code className="code-archdoc-mono"> ({ir.evidence})</code>
                        )}
                      </li>
                    ))}
                  </ul>
                )}
              </section>
            )}
          </>
        )}
      </div>
    </Drawer>
  );
};

export default PreGenDecisionDrawer;
