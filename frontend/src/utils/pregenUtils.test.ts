import assert from 'node:assert/strict';
import { describe, it } from 'node:test';
import type { PreGenRound, PreGenSessionVO } from '../types';
import {
  adoptAllRecommendedAnswers,
  buildActiveDraftSummary,
  buildInitialAnswerMap,
  derivePreGenStep,
  findUnansweredQuestions,
  parseFocusHintsInput,
  serializeAnswerMap,
  sortPreGenQuestions,
  validateFocusHintsClient,
} from './pregenUtils.ts';

const sampleRounds: PreGenRound[] = [
  {
    round: 1,
    questions: [
      {
        id: 'q_detail',
        priority: 'detail',
        title: '日志级别',
        prompt: '选择默认日志级别',
        allow_multiple: false,
        options: [
          { id: 'info', label: 'INFO', recommended: true },
          { id: 'debug', label: 'DEBUG', recommended: false },
        ],
      },
      {
        id: 'q_core',
        priority: 'core_decision',
        title: '接口兼容策略',
        prompt: '选择向后兼容或新增 V2 接口',
        allow_multiple: false,
        options: [
          { id: 'compat', label: '可选字段兼容', recommended: true },
          { id: 'v2', label: '新增 V2', recommended: false },
        ],
      },
    ],
    answers: [{ question_id: 'q_core', selected_option_ids: ['compat'] }],
  },
];

describe('ADR-16 前置交互对齐向导纯函数 (pregenUtils)', () => {
  it('正确按 PreGenStatus 推导三步向导位置与草稿恢复摘要', () => {
    assert.equal(derivePreGenStep('draft'), 1);
    assert.equal(derivePreGenStep('failed'), 1);
    assert.equal(derivePreGenStep('analyzing'), 2);
    assert.equal(derivePreGenStep('awaiting_answers'), 2);
    assert.equal(derivePreGenStep('synthesizing'), 3);
    assert.equal(derivePreGenStep('blueprint_ready'), 3);
    assert.equal(derivePreGenStep('confirmed'), 3);

    const summary = buildActiveDraftSummary({
      id: 42,
      doc_type_slug: 'feature-design',
      doc_type_display_name: '特性与变更设计',
      ref_name: 'feat/estop',
      status: 'awaiting_answers',
      context_drift: true,
    } as PreGenSessionVO);
    assert.equal(summary.id, 42);
    assert.equal(summary.docTypeDisplayName, '特性与变更设计');
    assert.equal(summary.stepLabel, 'Step 2 · 预分析与澄清问答');
    assert.equal(summary.contextDrift, true);
  });

  it('按优先级排序问题、检测未答假设并支持一键采纳全部推荐', () => {
    const sorted = sortPreGenQuestions(sampleRounds[0].questions);
    assert.deepEqual(
      sorted.map((q) => q.id),
      ['q_core', 'q_detail'],
    );

    const initMap = buildInitialAnswerMap(sampleRounds);
    const unanswered = findUnansweredQuestions(sampleRounds, initMap);
    assert.deepEqual(
      unanswered.map((q) => q.id),
      ['q_detail'],
    );

    const adopted = adoptAllRecommendedAnswers(sampleRounds, initMap);
    assert.equal(findUnansweredQuestions(sampleRounds, adopted).length, 0);
    const serialized = serializeAnswerMap(sampleRounds, adopted);
    assert.equal(serialized.length, 2);
    assert.deepEqual(serialized[0].selected_option_ids, ['compat']);
    assert.deepEqual(serialized[1].selected_option_ids, ['info']);
  });

  it('解析 focus_hints 并拦截绝对路径、目录穿越、敏感 .env 与超数量上限', () => {
    const parsed = parseFocusHintsInput('motion/planner.cpp, motion/proto/*.proto\nmotion/planner.cpp');
    assert.deepEqual(parsed, ['motion/planner.cpp', 'motion/proto/*.proto']);
    assert.equal(validateFocusHintsClient(parsed), null);

    assert.ok(validateFocusHintsClient(['/etc/passwd']));
    assert.ok(validateFocusHintsClient(['../secret.go']));
    assert.ok(validateFocusHintsClient(['config/.env.prod']));
    assert.ok(validateFocusHintsClient(Array.from({ length: 11 }, (_, i) => `src/f${i}.go`)));
  });
});
