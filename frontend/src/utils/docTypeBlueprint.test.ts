import { describe, it } from 'node:test';
import assert from 'node:assert/strict';
import fs from 'node:fs';
import path from 'node:path';
import type { SlotDefinition } from '../types/domain.ts';
import {
  compileFromBlueprint,
  decompileToBlueprint,
  detectUnconfirmedMissingSlotIds,
  formatBlueprintTemplatePreview,
  parseAcceptanceCriteriaInput,
  parseDSLToBlueprint,
  parseFocusGlobsInput,
  parseLineListInput,
  resolveRawListDraft,
  serializeBlueprintToDSL,
  validateFocusGlob,
  type DocBlueprint,
} from './docTypeBlueprint.ts';

const BUILTIN_SLUGS = [
  'system-architecture',
  'data-and-contract',
  'ops-and-config',
  'code-walkthrough',
  'agents-context',
] as const;

describe('DocType 蓝图双模编解码与 DSL v2 纯函数 (ADR-15)', () => {
  it('T-ADR15-01: 5 类内置 v2 DocType 反编译/编译/DSL 往返 100% 幂等', () => {
    const builtinRoot = path.resolve(process.cwd(), '../pkg/doctype/builtin');

    for (const slug of BUILTIN_SLUGS) {
      const metaRaw = fs.readFileSync(path.join(builtinRoot, slug, 'meta.json'), 'utf-8');
      const templateRaw = fs.readFileSync(path.join(builtinRoot, slug, 'template.md'), 'utf-8');
      const parsedMeta = JSON.parse(metaRaw) as {
        schema_version: number;
        slots: SlotDefinition[];
      };
      assert.equal(parsedMeta.schema_version, 2, `${slug} 必须为 schema_version=2`);

      const { blueprint, diagnostics } = decompileToBlueprint(templateRaw, parsedMeta.slots);
      assert.equal(
        diagnostics.filter((d) => d.severity === 'error').length,
        0,
        `${slug} 反编译不应有 error 诊断`,
      );
      assert.equal(
        diagnostics.filter((d) => d.severity === 'warning').length,
        0,
        `${slug} 反编译不应有 warning 诊断`,
      );

      const compiled1 = compileFromBlueprint(blueprint);
      assert.equal(compiled1.templateMD, templateRaw.replace(/\r\n/g, '\n'));
      assert.deepEqual(compiled1.slots, parsedMeta.slots);

      // DSL 往返幂等
      const dsl1 = serializeBlueprintToDSL(blueprint);
      const parsed = parseDSLToBlueprint(dsl1);
      assert.equal(
        parsed.diagnostics.filter((d) => d.severity === 'error').length,
        0,
        `${slug} DSL 解析不应报错: ${JSON.stringify(parsed.diagnostics)}`,
      );
      assert.ok(parsed.blueprint);
      const compiled2 = compileFromBlueprint(parsed.blueprint);
      assert.equal(compiled2.templateMD, compiled1.templateMD);
      assert.deepEqual(compiled2.slots, parsedMeta.slots);
      assert.equal(serializeBlueprintToDSL(parsed.blueprint), dsl1);
    }
  });

  it('T-ADR15-02: 复杂自由排版 template.md（H3/无标题内嵌槽位/分叉标题）无损往返', () => {
    const complexTemplate = [
      '# 自定义架构评审模板',
      '',
      '本文档面向安全与架构联合评审会使用。',
      '',
      '### 1.1 接口面与鉴权边界',
      '<!-- slot:api_surface -->',
      '',
      '> 免责声明：以下段落由系统自动内嵌生成，请勿手工删除标记。',
      '<!-- slot:inline_disclaimer_target -->',
      '',
      '## 2. 数据库模型（模板旧标题）',
      '<!-- slot:storage_models -->',
      '',
    ].join('\n');

    const slots: SlotDefinition[] = [
      {
        slot_id: 'api_surface',
        title: '1.1 接口面与鉴权边界',
        ownership: 'auto',
        required: true,
        min_chars: 40,
        focus_globs: ['handlers/**', 'proto/**'],
        instruction: '梳理对外接口与鉴权检查点。',
        acceptance_criteria: ['包含时序图', '标出角色检查点'],
      },
      {
        slot_id: 'inline_disclaimer_target',
        title: '内嵌风险清单',
        ownership: 'hybrid',
        required: false,
      },
      {
        slot_id: 'storage_models',
        title: '2. 存储层物理模型',
        ownership: 'locked',
        required: true,
      },
    ];

    const { blueprint } = decompileToBlueprint(complexTemplate, slots);
    const compiled = compileFromBlueprint(blueprint);
    assert.equal(compiled.templateMD, complexTemplate);
    assert.deepEqual(compiled.slots, slots);

    const dsl = serializeBlueprintToDSL(blueprint);
    const parsed = parseDSLToBlueprint(dsl);
    assert.equal(parsed.diagnostics.filter((d) => d.severity === 'error').length, 0);
    assert.ok(parsed.blueprint);
    assert.deepEqual(compileFromBlueprint(parsed.blueprint).slots, slots);
  });

  it('T-ADR15-03: 严格拦截非法 focus_globs、已退役 v1 键与重复 slot_id', () => {
    assert.ok(validateFocusGlob('/etc/passwd') !== null);
    assert.ok(validateFocusGlob('../outside/**') !== null);
    assert.ok(validateFocusGlob('src\\win\\**') !== null);
    assert.ok(validateFocusGlob('C:/repo/**') !== null);
    assert.equal(validateFocusGlob('handlers/**'), null);

    const badDSL = [
      '## 1. 测试',
      '```slot attack_surface',
      'ownership: auto',
      'required: true',
      'ir_facets: [tree]',
      'focus_globs: ["../secret/**", "/abs/path"]',
      '```',
      '',
      '## 2. 重复',
      '```slot attack_surface',
      'ownership: auto',
      'required: true',
      '```',
    ].join('\n');

    const { blueprint, diagnostics } = parseDSLToBlueprint(badDSL);
    assert.equal(blueprint, null);
    assert.ok(diagnostics.some((d) => d.code === 'UNKNOWN_DSL_KEY' && d.message.includes('ir_facets')));
    assert.ok(diagnostics.some((d) => d.code === 'INVALID_FOCUS_GLOB'));
    assert.ok(diagnostics.some((d) => d.code === 'DUPLICATE_SLOT_ID'));
  });

  it('T-ADR15-04: 预览格式化与未确认删除槽位检测', () => {
    const bp: DocBlueprint = {
      blocks: [
        { kind: 'static', key: 's1', markdown: '# 标题' },
        {
          kind: 'slot',
          key: 'slot_a',
          emitHeading: true,
          headingLevel: 2,
          slot: {
            slot_id: 'alpha',
            title: '1. 概览',
            ownership: 'auto',
            required: true,
            focus_globs: ['src/**'],
            acceptance_criteria: ['检查项 1', '检查项 2'],
          },
        },
      ],
    };
    const preview = formatBlueprintTemplatePreview(bp);
    assert.ok(preview.includes('alpha'));
    assert.ok(preview.includes('2 条审阅清单'));

    const missing = detectUnconfirmedMissingSlotIds(
      new Set(['alpha', 'beta', 'gamma']),
      [{ slot_id: 'alpha', title: '1', ownership: 'auto', required: true }],
      new Set(['gamma']),
    );
    assert.deepEqual(missing, ['beta']);
  });

  it('T-ADR15-05: acceptance_criteria 与 focus_globs 原始编辑草稿保留回车/逗号且在外部变更时同步', () => {
    // acceptance_criteria / include_globs / exclude_globs 按行解析保留规范行并过滤空行
    assert.deepEqual(parseLineListInput('src/**\r\n  pkg/**  \n\n'), ['src/**', 'pkg/**']);
    assert.deepEqual(parseAcceptanceCriteriaInput('第一条\r\n  第二条  \n\n'), ['第一条', '第二条']);
    assert.deepEqual(parseAcceptanceCriteriaInput('第一条\n'), ['第一条']);

    // focus_globs 解析支持逗号/换行与尾随逗号
    assert.deepEqual(parseFocusGlobsInput('handlers/**, proto/**, '), ['handlers/**', 'proto/**']);
    assert.deepEqual(parseFocusGlobsInput('handlers/**\nproto/**,pkg/**'), [
      'handlers/**',
      'proto/**',
      'pkg/**',
    ]);

    // 编辑态输入末尾回车/逗号与已提交数组一致时，保留原始草稿不吞字符
    assert.equal(
      resolveRawListDraft('第一条\n', ['第一条'], parseAcceptanceCriteriaInput, '\n'),
      '第一条\n',
    );
    assert.equal(
      resolveRawListDraft('第一条\n\n', ['第一条'], parseAcceptanceCriteriaInput, '\n'),
      '第一条\n\n',
    );
    assert.equal(
      resolveRawListDraft('handlers/**, ', ['handlers/**'], parseFocusGlobsInput, ', '),
      'handlers/**, ',
    );

    // 外部 blueprint 更新（解析结果与 committed 不一致）时立即同步为规范文本
    assert.equal(
      resolveRawListDraft('第一条\n', ['外部条目 A', '外部条目 B'], parseAcceptanceCriteriaInput, '\n'),
      '外部条目 A\n外部条目 B',
    );
    assert.equal(
      resolveRawListDraft('handlers/**, ', ['services/**'], parseFocusGlobsInput, ', '),
      'services/**',
    );

    // 无本地草稿（初始渲染或失焦清理后）回退为规范拼接文本
    assert.equal(
      resolveRawListDraft(undefined, ['handlers/**', 'proto/**'], parseFocusGlobsInput, ', '),
      'handlers/**, proto/**',
    );
    assert.equal(
      resolveRawListDraft(undefined, undefined, parseAcceptanceCriteriaInput, '\n'),
      '',
    );
  });
});
