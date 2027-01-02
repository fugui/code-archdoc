import React, { useEffect, useState } from 'react';
import { CheckCircle2, ChevronDown, ChevronRight, Sparkles } from 'lucide-react';
import type { DocTypeSummaryVO, IntentKind } from '../../types';
import DocTypePicker from './DocTypePicker';

const EXAMPLE_BRIEFS: Array<{
  label: string;
  intent: IntentKind;
  goal: string;
  constraints: string;
  nonGoals: string;
}> = [
  {
    label: '核心状态机与异常恢复',
    intent: 'reverse_focus',
    goal: '深度剖析本模块核心状态机的状态流转、并发锁粒度与异常恢复路径，重点说明关键边界条件',
    constraints: '全部结论必须锚定当前源码实现，避免泛泛而谈',
    nonGoals: '不展开外围监控埋点与历史已废弃代码路径',
  },
  {
    label: '新特性接口与兼容设计',
    intent: 'feature_design',
    goal: '为当前模块设计新增联动保护接口与配置扩展方案，明确协议兼容策略与回滚预案',
    constraints: '保持既有对外 RPC / HTTP 接口向后兼容，无破坏性表结构变更',
    nonGoals: '本期不修改底层通信框架与第三方 SDK 封装',
  },
  {
    label: '跨模块调用与数据契约',
    intent: 'reverse_focus',
    goal: '梳理本模块与上下游服务的同步/异步调用契约、核心数据结构与配置生效链路',
    constraints: '突出跨模块强依赖与配置默认值风险',
    nonGoals: '不涉及前端页面展示交互细节',
  },
];

export interface PreGenStepBriefProps {
  activeDocTypes: DocTypeSummaryVO[];
  selectedSlug: string;
  defaultDocTypeCollapsed?: boolean;
  onSelectSlug: (slug: string) => void;
  intentKind: IntentKind;
  onChangeIntentKind: (next: IntentKind) => void;
  goal: string;
  constraints: string;
  nonGoals: string;
  focusHintsRaw: string;
  focusHintsError?: string | null;
  onChangeGoal: (val: string) => void;
  onChangeConstraints: (val: string) => void;
  onChangeNonGoals: (val: string) => void;
  onChangeFocusHintsRaw: (val: string) => void;
  disabled?: boolean;
}

/**
 * Step 1：明确单篇模板、写作定位（现状剖析 vs 新特性/变更设计）与结构化初始想法（ADR-16 §3.2）。
 */
export const PreGenStepBrief: React.FC<PreGenStepBriefProps> = ({
  activeDocTypes,
  selectedSlug,
  defaultDocTypeCollapsed = false,
  onSelectSlug,
  intentKind,
  onChangeIntentKind,
  goal,
  constraints,
  nonGoals,
  focusHintsRaw,
  focusHintsError,
  onChangeGoal,
  onChangeConstraints,
  onChangeNonGoals,
  onChangeFocusHintsRaw,
  disabled = false,
}) => {
  const trimmedLen = goal.trim().length;
  const extraFilledCount = [
    constraints.trim().length > 0,
    nonGoals.trim().length > 0,
    focusHintsRaw.trim().length > 0,
  ].filter(Boolean).length;

  const [extrasExpanded, setExtrasExpanded] = useState<boolean>(
    extraFilledCount > 0 || Boolean(focusHintsError),
  );

  // 当恢复草稿、点击快捷填充或出现路径校验错误时自动展开选填区，避免隐藏已填内容与报错
  useEffect(() => {
    if (extraFilledCount > 0 || focusHintsError) {
      setExtrasExpanded(true);
    }
  }, [extraFilledCount, focusHintsError]);

  return (
    <div className="code-archdoc-pregen-step">
      <div className="code-archdoc-pregen-section">
        <DocTypePicker
          docTypes={activeDocTypes}
          mode="single"
          selectedSlugs={selectedSlug ? [selectedSlug] : []}
          onSelectSingle={onSelectSlug}
          collapsible
          defaultCollapsed={defaultDocTypeCollapsed}
          disabled={disabled}
        />
      </div>

      <div className="code-archdoc-pregen-section">
        <div className="code-archdoc-field-label">写作定位</div>
        <div className="code-archdoc-intent-pills" role="radiogroup" aria-label="文档写作定位">
          <button
            type="button"
            role="radio"
            aria-checked={intentKind === 'reverse_focus'}
            disabled={disabled}
            className={`code-archdoc-intent-pill ${
              intentKind === 'reverse_focus' ? 'code-archdoc-intent-pill--active' : ''
            }`}
            onClick={() => onChangeIntentKind('reverse_focus')}
          >
            <div className="code-archdoc-intent-pill-head">
              <strong>现状深度剖析</strong>
              {intentKind === 'reverse_focus' && (
                <CheckCircle2 size={14} className="code-archdoc-intent-pill-check" aria-hidden="true" />
              )}
            </div>
            <span>聚焦解释已有实现，保持 Verifier 严格代码事实校验</span>
          </button>
          <button
            type="button"
            role="radio"
            aria-checked={intentKind === 'feature_design'}
            disabled={disabled}
            className={`code-archdoc-intent-pill ${
              intentKind === 'feature_design' ? 'code-archdoc-intent-pill--active' : ''
            }`}
            onClick={() => onChangeIntentKind('feature_design')}
          >
            <div className="code-archdoc-intent-pill-head">
              <strong>新特性 / 变更设计</strong>
              {intentKind === 'feature_design' && (
                <CheckCircle2 size={14} className="code-archdoc-intent-pill-check" aria-hidden="true" />
              )}
            </div>
            <span>聚焦方案起草与接口演进，拟新增符号归类为「拟新增契约」</span>
          </button>
        </div>
      </div>

      <div className="code-archdoc-pregen-section">
        <div className="code-archdoc-pregen-brief-head">
          <span className="code-archdoc-field-label">核心目标与写作边界</span>
          <div className="code-archdoc-pregen-examples">
            <span className="text-muted">快捷填充：</span>
            {EXAMPLE_BRIEFS.map((ex) => (
              <button
                key={ex.label}
                type="button"
                className="code-archdoc-example-chip"
                disabled={disabled}
                onClick={() => {
                  onChangeIntentKind(ex.intent);
                  onChangeGoal(ex.goal);
                  onChangeConstraints(ex.constraints);
                  onChangeNonGoals(ex.nonGoals);
                  setExtrasExpanded(true);
                }}
              >
                <Sparkles size={11} />
                <span>{ex.label}</span>
              </button>
            ))}
          </div>
        </div>

        <div className="code-archdoc-brief-field">
          <div className="code-archdoc-pregen-label-row">
            <label className="code-archdoc-field-label" htmlFor="pregen-brief-goal">
              核心目标 / 要解决的问题（必填，10 ~ 2000 字）
            </label>
            <span className={trimmedLen < 10 ? 'code-archdoc-char-hint--warn' : 'text-muted'}>
              {trimmedLen < 10 ? `还差 ${10 - trimmedLen} 字` : `${trimmedLen} / 2000`}
            </span>
          </div>
          <textarea
            id="pregen-brief-goal"
            className="code-archdoc-textarea"
            rows={3}
            maxLength={2000}
            disabled={disabled}
            placeholder="例如：为运动控制模块新增多轴急停联动保护接口，说明现有扩展点与状态机演进..."
            value={goal}
            onChange={(e) => onChangeGoal(e.target.value)}
          />
        </div>

        <div className="code-archdoc-brief-collapse">
          <button
            type="button"
            className="code-archdoc-brief-collapse-toggle"
            aria-expanded={extrasExpanded}
            onClick={() => setExtrasExpanded((prev) => !prev)}
          >
            {extrasExpanded ? <ChevronDown size={14} /> : <ChevronRight size={14} />}
            <span>补充约束、不做范围与关注路径（选填）</span>
            {extraFilledCount > 0 && (
              <span className="code-badge code-badge--primary">已填 {extraFilledCount} 项</span>
            )}
          </button>

          {extrasExpanded && (
            <div className="code-archdoc-brief-collapse-body">
              <div className="code-archdoc-brief-grid-2">
                <div className="code-archdoc-brief-field">
                  <label className="code-archdoc-field-label" htmlFor="pregen-brief-constraints">
                    已知约束（选填，最多 1000 字）
                  </label>
                  <textarea
                    id="pregen-brief-constraints"
                    className="code-archdoc-textarea"
                    rows={2}
                    maxLength={1000}
                    disabled={disabled}
                    placeholder="例如：急停广播延迟 <= 2ms，保持现有单轴接口二进制兼容"
                    value={constraints}
                    onChange={(e) => onChangeConstraints(e.target.value)}
                  />
                </div>
                <div className="code-archdoc-brief-field">
                  <label className="code-archdoc-field-label" htmlFor="pregen-brief-nongoals">
                    明确不做 / Non-Goals（选填，最多 1000 字）
                  </label>
                  <textarea
                    id="pregen-brief-nongoals"
                    className="code-archdoc-textarea"
                    rows={2}
                    maxLength={1000}
                    disabled={disabled}
                    placeholder="例如：本期不改动底层 EtherCAT 驱动帧格式"
                    value={nonGoals}
                    onChange={(e) => onChangeNonGoals(e.target.value)}
                  />
                </div>
              </div>

              <div className="code-archdoc-brief-field">
                <label className="code-archdoc-field-label" htmlFor="pregen-brief-hints">
                  重点关注目录 / 文件（选填，最多 10 条，换行或逗号分隔，仅允许相对路径或受控 Glob）
                </label>
                <input
                  id="pregen-brief-hints"
                  type="text"
                  className="code-input code-archdoc-input-full"
                  disabled={disabled}
                  placeholder="例如：motion/planner.cpp, motion/proto/*.proto"
                  value={focusHintsRaw}
                  onChange={(e) => onChangeFocusHintsRaw(e.target.value)}
                />
                {focusHintsError && <div className="code-archdoc-field-error">{focusHintsError}</div>}
              </div>
            </div>
          )}
        </div>
      </div>
    </div>
  );
};

export default PreGenStepBrief;
