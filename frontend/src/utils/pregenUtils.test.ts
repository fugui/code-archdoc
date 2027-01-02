import assert from 'node:assert/strict';
import { describe, it } from 'node:test';
import type { DocTypeSummaryVO, PreGenRound, PreGenSessionVO, SectionVO } from '../types';
import {
  adoptAllRecommendedAnswers,
  aggregateProposedContracts,
  buildActiveDraftSummary,
  buildInitialAnswerMap,
  derivePreGenStep,
  findUnansweredQuestions,
  parseFocusHintsInput,
  resolveInitialModalDocTypeSelection,
  serializeAnswerMap,
  sortPreGenQuestions,
  validateFocusHintsClient,
} from './pregenUtils.ts';
import {
  buildDocTypeCategoryTabs,
  DOC_TYPE_ALL_CATEGORY,
  DOC_TYPE_CATEGORY_PRESETS,
  filterBaselineDocTypes,
  filterDocTypesForPicker,
  resolveBaselineDocTypeSlugs,
  summarizeScopeDocs,
} from './docTypeUtils.ts';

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

  it('Wave 3: feature-design 分母隔离（不计入基线必齐 5 类分母，但已生成时仍展示并计数）', () => {
    assert.ok(DOC_TYPE_CATEGORY_PRESETS.includes('方案设计'));
    const mkDT = (
      slug: string,
      exclude = false,
      mode: 'direct' | 'guided' = 'direct',
      intent: 'reverse_focus' | 'feature_design' = 'reverse_focus',
    ): DocTypeSummaryVO => ({
      id: 1,
      slug,
      display_name: slug,
      short_name: slug,
      category: exclude ? '方案设计' : '架构设计',
      description: '',
      is_builtin: true,
      is_active: true,
      default_intent_kind: intent,
      default_interaction_mode: mode,
      exclude_from_baseline_coverage: exclude,
      preferred_model: '',
      timeout_seconds: 600,
      slot_count: 5,
      latest_revision_id: 1,
      latest_revision_no: 1,
      latest_aggregate_hash: 'h',
      published_doc_count: 0,
      updated_at: '2027-01-01T00:00:00Z',
    });

    const allSix = [
      mkDT('system-architecture'),
      mkDT('code-walkthrough'),
      mkDT('data-and-contract'),
      mkDT('ops-and-config'),
      mkDT('agents-context'),
      mkDT('feature-design', true, 'guided', 'feature_design'),
    ];
    assert.equal(filterBaselineDocTypes(allSix).length, 5);

    const s1 = summarizeScopeDocs(
      {
        doc_statuses: {
          'system-architecture': {
            document_id: 1,
            status: 'approved',
            current_revision_no: 1,
            published_revision_no: 1,
            has_code_drift: false,
            has_spec_drift: false,
            affected_slot_count: 0,
            verifier_passed: true,
            can_approve: true,
            updated_at: '2027-01-01T00:00:00Z',
          },
          'code-walkthrough': {
            document_id: 2,
            status: 'draft',
            current_revision_no: 1,
            published_revision_no: 0,
            has_code_drift: false,
            has_spec_drift: false,
            affected_slot_count: 0,
            verifier_passed: true,
            can_approve: true,
            updated_at: '2027-01-01T00:00:00Z',
          },
        },
      },
      allSix,
    );
    assert.equal(s1.totalTypes, 5);
    assert.equal(s1.generatedCount, 2);
    assert.equal(s1.extraGeneratedCount, 0);
    assert.equal(s1.missingCount, 3);
    assert.equal(s1.missingItems.some((m) => m.slug === 'feature-design'), false);

    const fullStatuses: Record<string, (typeof s1.generatedItems)[0]['statusSummary']> = {};
    allSix.forEach((dt, idx) => {
      fullStatuses[dt.slug] = {
        document_id: idx + 1,
        status: 'approved',
        current_revision_no: 1,
        published_revision_no: 1,
        has_code_drift: false,
        has_spec_drift: false,
        affected_slot_count: 0,
        verifier_passed: true,
        can_approve: true,
        updated_at: '2027-01-01T00:00:00Z',
      };
    });
    const s2 = summarizeScopeDocs({ doc_statuses: fullStatuses }, allSix);
    assert.equal(s2.totalTypes, 5);
    assert.equal(s2.generatedCount, 5);
    assert.equal(s2.extraGeneratedCount, 1);
    assert.equal(s2.generatedItems.length, 6);
    assert.equal(s2.missingCount, 0);
  });

  it('Wave 3: resolveInitialModalDocTypeSelection 支持批量排除非基线与 feature-design 自动切入引导模式', () => {
    const types = [
      {
        slug: 'feature-design',
        default_intent_kind: 'feature_design' as const,
        default_interaction_mode: 'guided' as const,
        exclude_from_baseline_coverage: true,
      },
      {
        slug: 'system-architecture',
        default_intent_kind: 'reverse_focus' as const,
        default_interaction_mode: 'direct' as const,
        exclude_from_baseline_coverage: false,
      },
    ];

    const batchDef = resolveInitialModalDocTypeSelection(types, { batchMode: true });
    assert.deepEqual(batchDef, {
      slugs: ['system-architecture'],
      interactionMode: 'direct',
      intentKind: 'reverse_focus',
    });

    const fdSingle = resolveInitialModalDocTypeSelection(types, {
      batchMode: false,
      initialDocTypeSlugs: ['feature-design'],
    });
    assert.deepEqual(fdSingle, {
      slugs: ['feature-design'],
      interactionMode: 'guided',
      intentKind: 'feature_design',
    });
  });

  it('Wave 3: aggregateProposedContracts 聚合待落地拟新增项并自动识别已落地转正项', () => {
    const sections: Pick<SectionVO, 'slot_id' | 'evidences'>[] = [
      {
        slot_id: 'design_and_contracts',
        evidences: [
          {
            anchor_id: 'a1',
            anchor_key: 'k1',
            scope: 'proposed',
            file_path: 'include/order/estop_coordinator.h',
            symbol_kind: 'class',
            fq_symbol: 'order::EstopCoordinator',
            evidence_level: 'proposed_design',
            content_fingerprint: 'fp1',
            commit_sha: 'abc',
            line_start: 0,
            line_end: 0,
            confidence: 'heuristic',
          },
          {
            anchor_id: 'a2',
            anchor_key: 'k2',
            scope: 'module',
            file_path: 'include/order/already_landed.h',
            symbol_kind: 'class',
            fq_symbol: 'order::AlreadyLanded',
            evidence_level: 'text_match',
            content_fingerprint: 'fp2',
            commit_sha: 'abc',
            line_start: 1,
            line_end: 10,
            confidence: 'exact',
          },
        ],
      },
    ];

    const items = aggregateProposedContracts(sections, [
      {
        file_path: 'include/order/estop_coordinator.h',
        symbol_kind: 'class',
        fq_symbol: 'order::EstopCoordinator',
        note: '新增急停协调器',
      },
      {
        file_path: 'include/order/already_landed.h',
        symbol_kind: 'class',
        fq_symbol: 'order::AlreadyLanded',
        note: '已编码落地的新类',
      },
    ]);

    assert.equal(items.length, 2);
    assert.equal(items[0].file_path, 'include/order/estop_coordinator.h');
    assert.equal(items[0].status, 'pending');
    assert.equal(items[0].note, '新增急停协调器');
    assert.deepEqual(items[0].slot_ids, ['design_and_contracts']);

    assert.equal(items[1].file_path, 'include/order/already_landed.h');
    assert.equal(items[1].status, 'promoted');
    assert.equal(items[1].promoted_level, 'text_match');
  });

  it('文档类型选择器纯函数：18 种多分类 Tab 构建、分类+关键字联合过滤与基线 slug 解析', () => {
    const categories = [
      '架构设计',
      '架构设计',
      '架构设计',
      '架构设计',
      '方案设计',
      '方案设计',
      '方案设计',
      '研发指南',
      '研发指南',
      '研发指南',
      '运维交付',
      '运维交付',
      '运维交付',
      'AI 上下文',
      'AI 上下文',
      '质量与安全',
      '质量与安全',
      '',
    ];
    const items = categories.map((category, idx) => ({
      slug: idx === 4 ? 'feature-design' : `doc-type-${idx + 1}`,
      display_name: idx === 4 ? '新特性与变更设计' : `文档模板 ${idx + 1}`,
      short_name: idx === 4 ? '特性设计' : `模板${idx + 1}`,
      category,
      description: idx === 11 ? '覆盖容器部署与灰度发布手册' : `说明文本 ${idx + 1}`,
      exclude_from_baseline_coverage: idx >= 4 && idx <= 6,
    }));

    assert.equal(items.length, 18);

    const tabs = buildDocTypeCategoryTabs(items);
    assert.deepEqual(
      tabs.map((t) => [t.key, t.label, t.count]),
      [
        [DOC_TYPE_ALL_CATEGORY, '全部', 18],
        ['架构设计', '架构设计', 4],
        ['方案设计', '方案设计', 3],
        ['研发指南', '研发指南', 3],
        ['运维交付', '运维交付', 3],
        ['AI 上下文', 'AI 上下文', 2],
        ['质量与安全', '质量与安全', 2],
        ['其他文档', '其他文档', 1],
      ],
    );

    // 仅按分类过滤
    assert.equal(filterDocTypesForPicker(items, { category: '运维交付' }).length, 3);
    assert.equal(filterDocTypesForPicker(items, { category: DOC_TYPE_ALL_CATEGORY }).length, 18);

    // 按关键字匹配简称、slug、描述与分类名
    assert.deepEqual(
      filterDocTypesForPicker(items, { query: '特性设计' }).map((d) => d.slug),
      ['feature-design'],
    );
    assert.deepEqual(
      filterDocTypesForPicker(items, { query: 'FEATURE-DESIGN' }).map((d) => d.slug),
      ['feature-design'],
    );
    assert.deepEqual(
      filterDocTypesForPicker(items, { category: '运维交付', query: '灰度发布' }).map((d) => d.slug),
      ['doc-type-12'],
    );
    assert.equal(filterDocTypesForPicker(items, { category: '架构设计', query: '灰度发布' }).length, 0);

    // 基线 slug 排除专项模板，全为专项时回退全部
    const baselineSlugs = resolveBaselineDocTypeSlugs(items);
    assert.equal(baselineSlugs.length, 15);
    assert.equal(baselineSlugs.includes('feature-design'), false);

    const allExcluded = items.slice(4, 7);
    assert.equal(resolveBaselineDocTypeSlugs(allExcluded).length, 3);
  });
});
