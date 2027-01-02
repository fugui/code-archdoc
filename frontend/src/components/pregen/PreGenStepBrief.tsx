import React from 'react';
import { Sparkles } from 'lucide-react';
import type { DocTypeSummaryVO, IntentKind } from '../../types';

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

  return (
    <div className="code-archdoc-pregen-step">
      <div className="code-archdoc-pregen-section">
        <div className="code-archdoc-field-label">1. 选择单篇文档类型（引导共创聚焦单篇深度对齐）</div>
        <div className="code-archdoc-doctype-grid">
          {activeDocTypes.map((dt) => {
            const checked = selectedSlug === dt.slug;
            return (
              <label
                key={dt.slug}
                className={`code-archdoc-doctype-option ${
                  checked ? 'code-archdoc-doctype-option--checked' : ''
                }`}
              >
                <input
                  type="radio"
                  name="pregen-doctype-single"
                  checked={checked}
                  disabled={disabled}
                  onChange={() => onSelectSlug(dt.slug)}
                />
                <div className="code-archdoc-doctype-option-main">
                  <span className="code-archdoc-doctype-option-title">{dt.display_name}</span>
                  <span className="code-archdoc-doctype-option-desc">{dt.description}</span>
                  <div className="code-archdoc-doctype-option-meta">
                    {dt.category && (
                      <span className="code-badge code-badge--purple">{dt.category}</span>
                    )}
                    <span className="code-badge code-badge--muted">{dt.slug}</span>
                    <span className="code-badge code-badge--muted">{dt.slot_count} 个槽位</span>
                  </div>
                </div>
              </label>
            );
          })}
        </div>
      </div>

      <div className="code-archdoc-pregen-section">
        <div className="code-archdoc-field-label">2. 写作定位</div>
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
            <strong>现状深度剖析</strong>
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
            <strong>新特性 / 变更设计</strong>
            <span>聚焦方案起草与接口演进，拟新增符号归类为「拟新增契约」</span>
          </button>
        </div>
      </div>

      <div className="code-archdoc-pregen-section">
        <div className="code-archdoc-pregen-brief-head">
          <span className="code-archdoc-field-label">3. 填写初始想法与边界</span>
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
            <span className={trimmedLen < 10 ? 'text-warning' : 'text-muted'}>
              {trimmedLen} / 2000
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
            className="code-archdoc-input"
            disabled={disabled}
            placeholder="例如：motion/planner.cpp, motion/proto/*.proto"
            value={focusHintsRaw}
            onChange={(e) => onChangeFocusHintsRaw(e.target.value)}
          />
          {focusHintsError && <div className="code-archdoc-field-error">{focusHintsError}</div>}
        </div>
      </div>
    </div>
  );
};

export default PreGenStepBrief;
