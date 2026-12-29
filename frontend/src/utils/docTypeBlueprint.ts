import type { SectionOwnership, SlotDefinition } from '../types/domain.ts';
import { parseStrictInt } from './numberInput.ts';

export type BlueprintHeadingLevel = 2 | 3 | 4;

export interface StaticBlueprintBlock {
  kind: 'static';
  /** 前端渲染稳定 React key（不写入磁盘或 DSL） */
  key: string;
  markdown: string;
}

export interface SlotBlueprintBlock {
  kind: 'slot';
  /** 前端渲染稳定 React key（不写入磁盘或 DSL） */
  key: string;
  /** 是否与紧邻的 ##~#### 标题绑定输出到 template.md */
  emitHeading: boolean;
  /** 仅 emitHeading=true 时有效（支持 H2/H3/H4） */
  headingLevel: BlueprintHeadingLevel;
  /** 与上一块之间是否保留空行（用于无标题/分叉标题内嵌槽位字节级无损往返） */
  leadingBlank?: boolean;
  slot: SlotDefinition;
}

export type BlueprintBlock = StaticBlueprintBlock | SlotBlueprintBlock;

export interface DocBlueprint {
  blocks: BlueprintBlock[];
}

export interface BlueprintDiagnostic {
  line: number;
  severity: 'error' | 'warning';
  code: string;
  message: string;
}

const SLOT_ID_PATTERN = /^[a-z][a-z0-9_]{1,48}$/;
const SLOT_MARKER_PATTERN = /^\s*<!--\s*slot:([a-z][a-z0-9_]{1,48})\s*-->\s*$/;
const HEADING_LINE_PATTERN = /^(#{2,4})\s+(.+?)\s*$/;
const DSL_SLOT_FENCE_OPEN_PATTERN = /^(`{3,})slot(?:\s+(.*))?$/;
const DSL_NORMAL_FENCE_OPEN_PATTERN = /^(`{3,}|~{3,})(.*)$/;

const KNOWN_DSL_KEYS = [
  'title',
  'ownership',
  'required',
  'min_chars',
  'focus_globs',
  'instruction',
  'acceptance_criteria',
] as const;

type KnownDSLKey = (typeof KNOWN_DSL_KEYS)[number];

const DSL_KEY_ALIASES: Record<string, KnownDSLKey> = {
  title: 'title',
  ownership: 'ownership',
  required: 'required',
  min_chars: 'min_chars',
  focus_globs: 'focus_globs',
  instruction: 'instruction',
  instruction_hint: 'instruction',
  hint: 'instruction',
  acceptance_criteria: 'acceptance_criteria',
};

let keySeqCounter = 0;

export function nextBlueprintKey(prefix: string): string {
  keySeqCounter += 1;
  return `${prefix}_${keySeqCounter}`;
}

export function createDefaultBlueprint(displayName: string): DocBlueprint {
  const titleText = displayName.trim() || '新文档类型';
  return {
    blocks: [
      {
        kind: 'static',
        key: nextBlueprintKey('static'),
        markdown: `# ${titleText}`,
      },
      {
        kind: 'slot',
        key: nextBlueprintKey('slot'),
        emitHeading: true,
        headingLevel: 2,
        slot: {
          slot_id: 'overview_summary',
          title: '1. 核心概览与边界说明',
          ownership: 'auto',
          required: true,
          min_chars: 40,
          instruction: '梳理核心模块职责边界与关键调用入口，并引用真实文件路径与函数名。',
          acceptance_criteria: ['明确职责边界与对外入口', '关键结论均有真实源码引用'],
          focus_globs: [],
        },
      },
    ],
  };
}

export function stringArraysEqual(a: readonly string[], b: readonly string[]): boolean {
  if (a.length !== b.length) return false;
  for (let i = 0; i < a.length; i += 1) {
    if (a[i] !== b[i]) return false;
  }
  return true;
}

/**
 * 解析按行分隔的列表文本（去首尾空白并过滤空行，供多行文本域保留输入草稿）。
 */
export function parseLineListInput(raw: string): string[] {
  return raw
    .split(/\r?\n/)
    .map((s) => s.trim())
    .filter((s) => s !== '');
}

/**
 * 解析审阅验收清单多行文本（按换行切分、去首尾空白并过滤空行）。
 */
export function parseAcceptanceCriteriaInput(raw: string): string[] {
  return parseLineListInput(raw);
}

/**
 * 解析首轮关注路径提示文本（按逗号或换行切分、去首尾空白并过滤空项）。
 */
export function parseFocusGlobsInput(raw: string): string[] {
  return raw
    .split(/[,\n]/)
    .map((s) => s.trim())
    .filter((s) => s !== '');
}

/**
 * 决定受控列表输入框展示文本：编辑态原始草稿解析结果与外部数组一致时保留原始文本（不吞回车/逗号），
 * 一旦外部 blueprint 变更导致解析结果失配则立即同步为规范拼接值。
 */
export function resolveRawListDraft(
  draft: string | undefined,
  committed: readonly string[] | undefined,
  parser: (raw: string) => string[],
  separator: string,
): string {
  const normalizedCommitted = committed ?? [];
  if (draft !== undefined && stringArraysEqual(parser(draft), normalizedCommitted)) {
    return draft;
  }
  return normalizedCommitted.join(separator);
}

/**
 * 校验槽位 focus_globs 相对路径提示（与 Go pkg/doctype.ValidateFocusGlob 严格一致）：
 * 禁止空条目、超长、反斜杠、绝对路径、盘符前缀及 .. 路径穿越。
 */
export function validateFocusGlob(raw: string): string | null {
  const g = raw.trim();
  if (!g) {
    return 'focus_globs 不能包含空条目';
  }
  if (Array.from(g).length > 200) {
    return `focus_globs 条目长度不能超过 200 字符 (${g})`;
  }
  if (g.includes('\0') || g.includes('\\')) {
    return `focus_globs 包含非法字符 (${g})`;
  }
  if (g.startsWith('/') || g.startsWith('~')) {
    return `focus_globs 禁止使用绝对路径 (${g})`;
  }
  if (/^[A-Za-z]:/.test(g)) {
    return `focus_globs 禁止使用盘符绝对路径 (${g})`;
  }
  const segs = g.split('/');
  if (segs.some((seg) => seg === '..')) {
    return `focus_globs 禁止包含 '..' 路径穿越段 (${g})`;
  }
  return null;
}

function normalizeLF(text: string): string {
  return text.replace(/\r\n/g, '\n');
}

function trimBlankEdges(lines: string[]): string {
  let start = 0;
  let end = lines.length - 1;
  while (start <= end && lines[start].trim() === '') {
    start += 1;
  }
  while (end >= start && lines[end].trim() === '') {
    end -= 1;
  }
  if (start > end) {
    return '';
  }
  return lines.slice(start, end + 1).join('\n');
}

function cleanStaticMarkdown(markdown: string): string {
  return trimBlankEdges(normalizeLF(markdown).split('\n'));
}

function cloneSlotDefinition(slot: SlotDefinition): SlotDefinition {
  const cloned: SlotDefinition = {
    slot_id: slot.slot_id,
    title: slot.title,
    ownership: slot.ownership,
    required: slot.required,
  };
  if (typeof slot.min_chars === 'number' && slot.min_chars > 0) {
    cloned.min_chars = slot.min_chars;
  }
  if (Array.isArray(slot.focus_globs) && slot.focus_globs.length > 0) {
    cloned.focus_globs = [...slot.focus_globs];
  }
  if (slot.instruction !== undefined && slot.instruction !== '') {
    cloned.instruction = slot.instruction;
  }
  if (Array.isArray(slot.acceptance_criteria) && slot.acceptance_criteria.length > 0) {
    cloned.acceptance_criteria = [...slot.acceptance_criteria];
  }
  return cloned;
}

interface NormalFenceState {
  char: '`' | '~';
  length: number;
}

function checkNormalFenceOpen(line: string): NormalFenceState | null {
  const m = line.match(DSL_NORMAL_FENCE_OPEN_PATTERN);
  if (!m) return null;
  const marker = m[1];
  const char = marker[0] as '`' | '~';
  const info = m[2];
  if (char === '`' && info.includes('`')) {
    return null;
  }
  return { char, length: marker.length };
}

function isNormalFenceClose(line: string, state: NormalFenceState): boolean {
  const trimmed = line.trim();
  if (trimmed.length < state.length) return false;
  for (let i = 0; i < trimmed.length; i += 1) {
    if (trimmed[i] !== state.char) return false;
  }
  return true;
}

/**
 * 将 (template.md, slots[]) 无损反编译为 DocBlueprint IR（ADR-15 蓝图 v2）。
 */
export function decompileToBlueprint(
  templateMD: string,
  slots: readonly SlotDefinition[],
): { blueprint: DocBlueprint; diagnostics: BlueprintDiagnostic[] } {
  const normalized = normalizeLF(templateMD);
  const lines = normalized.split('\n');
  if (lines.length > 0 && lines[lines.length - 1] === '') {
    lines.pop();
  }

  const slotById = new Map<string, SlotDefinition>();
  for (const sl of slots) {
    slotById.set(sl.slot_id, cloneSlotDefinition(sl));
  }

  const blocks: BlueprintBlock[] = [];
  const diagnostics: BlueprintDiagnostic[] = [];
  const staticLines: string[] = [];
  const emitted = new Set<string>();

  const flushStatic = () => {
    const cleaned = trimBlankEdges(staticLines);
    staticLines.length = 0;
    if (cleaned !== '') {
      blocks.push({
        kind: 'static',
        key: nextBlueprintKey('static'),
        markdown: cleaned,
      });
    }
  };

  let normalFence: NormalFenceState | null = null;

  for (let i = 0; i < lines.length; i += 1) {
    const line = lines[i];
    if (normalFence) {
      staticLines.push(line);
      if (isNormalFenceClose(line, normalFence)) {
        normalFence = null;
      }
      continue;
    }

    const m = line.match(SLOT_MARKER_PATTERN);
    if (m) {
      const slotId = m[1];
      const sl = slotById.get(slotId);
      if (sl && !emitted.has(slotId)) {
        let emitHeading = false;
        let headingLevel: BlueprintHeadingLevel = 2;
        const hadBlankBefore =
          staticLines.length === 0 || staticLines[staticLines.length - 1].trim() === '';

        let idx = staticLines.length - 1;
        while (idx >= 0 && staticLines[idx].trim() === '') {
          idx -= 1;
        }
        if (idx >= 0) {
          const hm = staticLines[idx].match(HEADING_LINE_PATTERN);
          if (hm) {
            const headingTitle = hm[2].trim();
            if (headingTitle === sl.title.trim()) {
              emitHeading = true;
              headingLevel = hm[1].length as BlueprintHeadingLevel;
              staticLines.splice(idx);
            } else {
              // 分叉标题：保持模板旧标题为静态块，避免改写既有 template.md
              emitHeading = false;
            }
          }
        }
        flushStatic();
        blocks.push({
          kind: 'slot',
          key: `slot_${slotId}`,
          emitHeading,
          headingLevel,
          ...(emitHeading ? {} : { leadingBlank: hadBlankBefore }),
          slot: sl,
        });
        emitted.add(slotId);
        continue;
      }
      if (!sl) {
        diagnostics.push({
          line: i + 1,
          severity: 'warning',
          code: 'ORPHAN_TEMPLATE_MARKER',
          message: `第 ${i + 1} 行：template.md 中存在未在 meta.slots 声明的占位符 <!-- slot:${slotId} -->。`,
        });
      }
    }

    const opened = checkNormalFenceOpen(line);
    if (opened) {
      normalFence = opened;
    }
    staticLines.push(line);
  }

  flushStatic();

  // meta.slots 中存在但 template.md 未放置标记的槽位按原顺序追加
  for (const sl of slots) {
    if (!emitted.has(sl.slot_id)) {
      blocks.push({
        kind: 'slot',
        key: `slot_${sl.slot_id}`,
        emitHeading: true,
        headingLevel: 2,
        slot: cloneSlotDefinition(sl),
      });
      emitted.add(sl.slot_id);
      diagnostics.push({
        line: 1,
        severity: 'warning',
        code: 'MISSING_TEMPLATE_MARKER',
        message: `槽位 "${sl.slot_id}" 未在 template.md 中放置标记，已自动追加到末尾。`,
      });
    }
  }

  return { blueprint: { blocks }, diagnostics };
}

/**
 * 将 DocBlueprint 编译回 (template.md, slots[])。
 */
export function compileFromBlueprint(blueprint: DocBlueprint): {
  templateMD: string;
  slots: SlotDefinition[];
} {
  let out = '';
  const slots: SlotDefinition[] = [];

  for (const blk of blueprint.blocks) {
    if (blk.kind === 'static') {
      const cleaned = cleanStaticMarkdown(blk.markdown);
      if (cleaned !== '') {
        out = out === '' ? cleaned : `${out}\n\n${cleaned}`;
      }
      continue;
    }
    const sl = cloneSlotDefinition(blk.slot);
    slots.push(sl);
    const segment = blk.emitHeading
      ? `${'#'.repeat(blk.headingLevel)} ${sl.title.trim()}\n<!-- slot:${sl.slot_id} -->`
      : `<!-- slot:${sl.slot_id} -->`;
    if (out === '') {
      out = segment;
    } else if (!blk.emitHeading && blk.leadingBlank === false) {
      out = `${out}\n${segment}`;
    } else {
      out = `${out}\n\n${segment}`;
    }
  }

  const templateMD = out !== '' ? `${out}\n` : '';
  return { templateMD, slots };
}

export interface BlueprintPreviewOptions {
  /** 是否以高亮占位块替换 <!-- slot:xxx --> */
  withSlotPlaceholders?: boolean;
}

export function formatBlueprintTemplatePreview(
  blueprint: DocBlueprint,
  options?: BlueprintPreviewOptions,
): string {
  const { templateMD, slots } = compileFromBlueprint(blueprint);
  if (options?.withSlotPlaceholders === false) {
    return templateMD;
  }
  const slotMap = new Map(slots.map((s) => [s.slot_id, s]));
  const markerGlobal = new RegExp(`^\\s*<!--\\s*slot:([a-z][a-z0-9_]{1,48})\\s*-->\\s*$`, 'gm');
  return templateMD.replace(markerGlobal, (_m, slotId: string) => {
    const sl = slotMap.get(slotId);
    if (!sl) return _m;
    const criteriaCount = sl.acceptance_criteria?.length ?? 0;
    const globCount = sl.focus_globs?.length ?? 0;
    return `> **[AI 章节槽位: \`${sl.slot_id}\` · ${sl.ownership}${sl.required ? ' · 必填' : ''}${globCount ? ` · ${globCount} 个关注路径` : ''}${criteriaCount ? ` · ${criteriaCount} 条审阅清单` : ''}]**`;
  });
}

function computeFenceForContent(text: string): string {
  const matches = text.match(/`+/g);
  let maxLen = 2;
  if (matches) {
    for (const seq of matches) {
      if (seq.length > maxLen) maxLen = seq.length;
    }
  }
  return '`'.repeat(Math.max(3, maxLen + 1));
}

function encodeDSLString(val: string): string {
  if (/[:#[\]{},"'&*!|>%@`]|^\s|\s$/.test(val) || val === '') {
    return JSON.stringify(val);
  }
  return val;
}

function decodeDSLString(raw: string): string {
  const trimmed = raw.trim();
  if (trimmed.startsWith('"') && trimmed.endsWith('"') && trimmed.length >= 2) {
    try {
      const parsed = JSON.parse(trimmed) as unknown;
      if (typeof parsed === 'string') return parsed;
    } catch {
      return trimmed.slice(1, -1);
    }
  }
  if (trimmed.startsWith("'") && trimmed.endsWith("'") && trimmed.length >= 2) {
    return trimmed.slice(1, -1);
  }
  return trimmed;
}

/**
 * 将 DocBlueprint 序列化为规范化的参数化源码 DSL v2 文本（字节级幂等）。
 */
export function serializeBlueprintToDSL(blueprint: DocBlueprint): string {
  const chunks: string[] = [];

  for (const block of blueprint.blocks) {
    if (block.kind === 'static') {
      const cleaned = cleanStaticMarkdown(block.markdown);
      if (cleaned !== '') {
        chunks.push(cleaned);
      }
      continue;
    }

    const sl = block.slot;
    const instr = normalizeLF(sl.instruction ?? '');
    const fence = computeFenceForContent(instr);
    const bodyLines: string[] = [];

    if (!block.emitHeading) {
      bodyLines.push(`title: ${encodeDSLString(sl.title.trim())}`);
    }
    bodyLines.push(`ownership: ${sl.ownership}`);
    bodyLines.push(`required: ${sl.required ? 'true' : 'false'}`);
    if (typeof sl.min_chars === 'number' && sl.min_chars > 0) {
      bodyLines.push(`min_chars: ${sl.min_chars}`);
    }
    if (Array.isArray(sl.focus_globs) && sl.focus_globs.length > 0) {
      bodyLines.push(`focus_globs: ${JSON.stringify(sl.focus_globs)}`);
    }
    if (instr !== '') {
      if (instr.includes('\n')) {
        bodyLines.push('instruction: |');
        for (const il of instr.split('\n')) {
          bodyLines.push(`  ${il}`);
        }
      } else {
        bodyLines.push(`instruction: ${encodeDSLString(instr)}`);
      }
    }
    if (Array.isArray(sl.acceptance_criteria) && sl.acceptance_criteria.length > 0) {
      bodyLines.push('acceptance_criteria:');
      for (const ac of sl.acceptance_criteria) {
        bodyLines.push(`  - ${encodeDSLString(ac)}`);
      }
    }

    const slotBlockText = `${fence}slot ${sl.slot_id}\n${bodyLines.join('\n')}\n${fence}`;
    if (block.emitHeading) {
      const hashes = '#'.repeat(block.headingLevel);
      chunks.push(`${hashes} ${sl.title.trim()}\n\n${slotBlockText}`);
    } else {
      chunks.push(slotBlockText);
    }
  }

  return chunks.length > 0 ? `${chunks.join('\n\n')}\n` : '';
}

function parseStrictBool(raw: string): boolean | null {
  if (raw === 'true') return true;
  if (raw === 'false') return false;
  return null;
}

function parseStringArrayInline(raw: string): string[] | null {
  const trimmed = raw.trim();
  if (!trimmed.startsWith('[') || !trimmed.endsWith(']')) {
    return null;
  }
  try {
    const parsed = JSON.parse(trimmed) as unknown;
    if (Array.isArray(parsed) && parsed.every((x) => typeof x === 'string')) {
      return parsed.map((x) => x.trim()).filter((x) => x !== '');
    }
  } catch {
    // 兼容无引号简易列表 [a/**, b/**]
    const inner = trimmed.slice(1, -1).trim();
    if (!inner) return [];
    return inner
      .split(',')
      .map((s) => decodeDSLString(s.trim()))
      .filter((s) => s !== '');
  }
  return null;
}

/**
 * 严格解析参数化源码 DSL v2，输出 DocBlueprint 与精确到行号的诊断信息。
 */
export function parseDSLToBlueprint(source: string): {
  blueprint: DocBlueprint | null;
  diagnostics: BlueprintDiagnostic[];
} {
  const normalized = normalizeLF(source);
  const lines = normalized.split('\n');
  if (lines.length > 0 && lines[lines.length - 1] === '') {
    lines.pop();
  }

  const blocks: BlueprintBlock[] = [];
  const diagnostics: BlueprintDiagnostic[] = [];
  const staticBuffer: string[] = [];
  const seenSlotIds = new Set<string>();
  let slotCount = 0;

  const flushStatic = () => {
    const cleaned = trimBlankEdges(staticBuffer);
    staticBuffer.length = 0;
    if (cleaned !== '') {
      blocks.push({
        kind: 'static',
        key: nextBlueprintKey('static'),
        markdown: cleaned,
      });
    }
  };

  let normalFence: NormalFenceState | null = null;
  let idx = 0;

  while (idx < lines.length) {
    const line = lines[idx];
    const lineNum = idx + 1;

    if (normalFence) {
      staticBuffer.push(line);
      if (isNormalFenceClose(line, normalFence)) {
        normalFence = null;
      }
      idx += 1;
      continue;
    }

    const slotOpen = line.match(DSL_SLOT_FENCE_OPEN_PATTERN);
    if (slotOpen) {
      const fenceLen = slotOpen[1].length;
      const rawSlotId = (slotOpen[2] ?? '').trim();
      const closeFence: NormalFenceState = { char: '`', length: fenceLen };

      let closeIdx = -1;
      for (let j = idx + 1; j < lines.length; j += 1) {
        if (isNormalFenceClose(lines[j], closeFence)) {
          closeIdx = j;
          break;
        }
      }
      if (closeIdx < 0) {
        diagnostics.push({
          line: lineNum,
          severity: 'error',
          code: 'UNCLOSED_SLOT_FENCE',
          message: `第 ${lineNum} 行：\`\`\`slot 围栏未找到匹配的闭合围栏。`,
        });
        break;
      }

      // 检查紧邻的 ##~#### 标题绑定
      let emitHeading = false;
      let headingLevel: BlueprintHeadingLevel = 2;
      let headingTitle: string | undefined;
      let back = staticBuffer.length - 1;
      while (back >= 0 && staticBuffer[back].trim() === '') {
        back -= 1;
      }
      if (back >= 0) {
        const hm = staticBuffer[back].match(HEADING_LINE_PATTERN);
        if (hm) {
          emitHeading = true;
          headingLevel = hm[1].length as BlueprintHeadingLevel;
          headingTitle = hm[2].trim();
          staticBuffer.splice(back);
        }
      }
      flushStatic();

      if (!rawSlotId) {
        diagnostics.push({
          line: lineNum,
          severity: 'error',
          code: 'MISSING_SLOT_ID',
          message: `第 ${lineNum} 行：\`\`\`slot 围栏头缺少 slot_id（须匹配 ^[a-z][a-z0-9_]{1,48}$）。`,
        });
      } else if (!SLOT_ID_PATTERN.test(rawSlotId)) {
        diagnostics.push({
          line: lineNum,
          severity: 'error',
          code: 'INVALID_SLOT_ID',
          message: `第 ${lineNum} 行：slot_id "${rawSlotId}" 非法，须匹配 ^[a-z][a-z0-9_]{1,48}$。`,
        });
      } else if (seenSlotIds.has(rawSlotId)) {
        diagnostics.push({
          line: lineNum,
          severity: 'error',
          code: 'DUPLICATE_SLOT_ID',
          message: `第 ${lineNum} 行：存在重复的 slot_id "${rawSlotId}"。`,
        });
      } else {
        seenSlotIds.add(rawSlotId);
      }

      const bodyLines = lines.slice(idx + 1, closeIdx);
      const parsedFields = parseSlotBody(bodyLines, idx + 2, diagnostics);

      const effectiveTitle = parsedFields.title ?? headingTitle ?? '';
      if (!effectiveTitle) {
        diagnostics.push({
          line: lineNum,
          severity: 'error',
          code: 'MISSING_SLOT_TITLE',
          message: `第 ${lineNum} 行：无紧邻 ##~#### 标题的槽位必须显式填写 title: 字段。`,
        });
      }

      const slotObj: SlotDefinition = {
        slot_id: rawSlotId,
        title: effectiveTitle,
        ownership: parsedFields.ownership ?? 'auto',
        required: parsedFields.required ?? true,
      };
      if (parsedFields.minChars !== undefined && parsedFields.minChars > 0) {
        slotObj.min_chars = parsedFields.minChars;
      }
      if (parsedFields.focusGlobs !== undefined && parsedFields.focusGlobs.length > 0) {
        slotObj.focus_globs = parsedFields.focusGlobs;
      }
      if (parsedFields.instruction !== undefined && parsedFields.instruction !== '') {
        slotObj.instruction = parsedFields.instruction;
      }
      if (
        parsedFields.acceptanceCriteria !== undefined &&
        parsedFields.acceptanceCriteria.length > 0
      ) {
        slotObj.acceptance_criteria = parsedFields.acceptanceCriteria;
      }

      blocks.push({
        kind: 'slot',
        key: rawSlotId ? `slot_${rawSlotId}` : nextBlueprintKey('slot'),
        emitHeading,
        headingLevel,
        slot: slotObj,
      });
      slotCount += 1;
      idx = closeIdx + 1;
      continue;
    }

    const normalOpen = checkNormalFenceOpen(line);
    if (normalOpen) {
      normalFence = normalOpen;
    }
    staticBuffer.push(line);
    idx += 1;
  }

  flushStatic();

  if (slotCount === 0 && !diagnostics.some((d) => d.severity === 'error')) {
    diagnostics.push({
      line: 1,
      severity: 'error',
      code: 'NO_SLOTS_DEFINED',
      message: '第 1 行：文档蓝图中至少需要定义 1 个 ```slot <slot_id> 章节槽位。',
    });
  }

  if (diagnostics.some((d) => d.severity === 'error')) {
    return { blueprint: null, diagnostics };
  }
  return { blueprint: { blocks }, diagnostics };
}

interface ParsedSlotBodyResult {
  title?: string;
  ownership?: SectionOwnership;
  required?: boolean;
  minChars?: number;
  focusGlobs?: string[];
  instruction?: string;
  acceptanceCriteria?: string[];
}

function parseSlotBody(
  bodyLines: string[],
  startLineNum: number,
  diagnostics: BlueprintDiagnostic[],
): ParsedSlotBodyResult {
  const result: ParsedSlotBodyResult = {};
  const seenKeys = new Set<string>();

  let i = 0;
  while (i < bodyLines.length) {
    const rawLine = bodyLines[i];
    const lineNum = startLineNum + i;
    if (rawLine.trim() === '') {
      i += 1;
      continue;
    }

    const kvMatch = rawLine.match(/^\s*([a-zA-Z0-9_-]+)\s*:(.*)$/);
    if (!kvMatch) {
      diagnostics.push({
        line: lineNum,
        severity: 'error',
        code: 'INVALID_DSL_SYNTAX',
        message: `第 ${lineNum} 行：无法识别的槽位配置语句 "${rawLine.trim()}"，预期为 "key: value" 格式。`,
      });
      i += 1;
      continue;
    }

    const rawKey = kvMatch[1];
    const rawVal = kvMatch[2].trim();
    const canonicalKey = DSL_KEY_ALIASES[rawKey];

    if (!canonicalKey) {
      diagnostics.push({
        line: lineNum,
        severity: 'error',
        code: 'UNKNOWN_DSL_KEY',
        message: `第 ${lineNum} 行：未知或已退役键 "${rawKey}"。ADR-15 v2 合法键为：${KNOWN_DSL_KEYS.join(', ')}。`,
      });
      i += 1;
      continue;
    }

    if (seenKeys.has(canonicalKey)) {
      diagnostics.push({
        line: lineNum,
        severity: 'error',
        code: 'DUPLICATE_DSL_KEY',
        message: `第 ${lineNum} 行：槽位内重复声明了键 "${rawKey}"。`,
      });
      i += 1;
      continue;
    }
    seenKeys.add(canonicalKey);

    switch (canonicalKey) {
      case 'title': {
        const decoded = decodeDSLString(rawVal);
        if (!decoded) {
          diagnostics.push({
            line: lineNum,
            severity: 'error',
            code: 'INVALID_TITLE',
            message: `第 ${lineNum} 行：title 不能为空。`,
          });
        } else if (Array.from(decoded).length > 120) {
          diagnostics.push({
            line: lineNum,
            severity: 'error',
            code: 'INVALID_TITLE',
            message: `第 ${lineNum} 行：title 长度不能超过 120 个字符。`,
          });
        } else {
          result.title = decoded;
        }
        i += 1;
        break;
      }

      case 'ownership': {
        if (rawVal !== 'auto' && rawVal !== 'hybrid' && rawVal !== 'locked') {
          diagnostics.push({
            line: lineNum,
            severity: 'error',
            code: 'INVALID_OWNERSHIP',
            message: `第 ${lineNum} 行：ownership "${rawVal}" 非法，仅支持 auto | hybrid | locked。`,
          });
        } else {
          result.ownership = rawVal;
        }
        i += 1;
        break;
      }

      case 'required': {
        const b = parseStrictBool(rawVal);
        if (b === null) {
          diagnostics.push({
            line: lineNum,
            severity: 'error',
            code: 'INVALID_BOOLEAN',
            message: `第 ${lineNum} 行：required 必须为 true 或 false（当前为 "${rawVal}"）。`,
          });
        } else {
          result.required = b;
        }
        i += 1;
        break;
      }

      case 'min_chars': {
        const parsed = parseStrictInt(rawVal);
        if (parsed === null || parsed < 0 || parsed > 100000) {
          diagnostics.push({
            line: lineNum,
            severity: 'error',
            code: 'INVALID_MIN_CHARS',
            message: `第 ${lineNum} 行：min_chars 必须为 0~100000 之间的整数（当前为 "${rawVal}"）。`,
          });
        } else {
          result.minChars = parsed;
        }
        i += 1;
        break;
      }

      case 'focus_globs': {
        const list: string[] = [];
        if (rawVal === '') {
          let j = i + 1;
          while (j < bodyLines.length) {
            const itemMatch = bodyLines[j].match(/^\s+-\s+(.*)$/);
            if (!itemMatch) break;
            list.push(decodeDSLString(itemMatch[1]));
            j += 1;
          }
          i = j;
        } else {
          const inline = parseStringArrayInline(rawVal);
          if (inline === null) {
            diagnostics.push({
              line: lineNum,
              severity: 'error',
              code: 'INVALID_FOCUS_GLOBS',
              message: `第 ${lineNum} 行：focus_globs 必须为相对路径字符串数组（如 ["handlers/**", "proto/**"]）。`,
            });
            i += 1;
            break;
          }
          list.push(...inline);
          i += 1;
        }
        for (const glob of list) {
          const errMsg = validateFocusGlob(glob);
          if (errMsg) {
            diagnostics.push({
              line: lineNum,
              severity: 'error',
              code: 'INVALID_FOCUS_GLOB',
              message: `第 ${lineNum} 行：${errMsg}。`,
            });
          }
        }
        result.focusGlobs = list;
        break;
      }

      case 'acceptance_criteria': {
        const list: string[] = [];
        if (rawVal === '') {
          let j = i + 1;
          while (j < bodyLines.length) {
            const itemMatch = bodyLines[j].match(/^\s+-\s+(.*)$/);
            if (!itemMatch) break;
            const decoded = decodeDSLString(itemMatch[1]);
            if (decoded) list.push(decoded);
            j += 1;
          }
          i = j;
        } else {
          const inline = parseStringArrayInline(rawVal);
          if (inline === null) {
            diagnostics.push({
              line: lineNum,
              severity: 'error',
              code: 'INVALID_ACCEPTANCE_CRITERIA',
              message: `第 ${lineNum} 行：acceptance_criteria 必须为列表格式。`,
            });
            i += 1;
            break;
          }
          list.push(...inline);
          i += 1;
        }
        result.acceptanceCriteria = list;
        break;
      }

      case 'instruction': {
        if (rawVal === '|') {
          const blockLines: string[] = [];
          let j = i + 1;
          while (j < bodyLines.length) {
            const sub = bodyLines[j];
            if (sub.startsWith('  ')) {
              blockLines.push(sub.slice(2));
              j += 1;
            } else if (sub.trim() === '') {
              blockLines.push('');
              j += 1;
            } else {
              break;
            }
          }
          while (blockLines.length > 0 && blockLines[blockLines.length - 1] === '') {
            blockLines.pop();
          }
          const joined = blockLines.join('\n');
          if (Array.from(joined).length > 2000) {
            diagnostics.push({
              line: lineNum,
              severity: 'error',
              code: 'INSTRUCTION_TOO_LONG',
              message: `第 ${lineNum} 行：instruction 长度不能超过 2000 个字符。`,
            });
          } else {
            result.instruction = joined;
          }
          i = j;
        } else {
          const decoded = decodeDSLString(rawVal);
          if (Array.from(decoded).length > 2000) {
            diagnostics.push({
              line: lineNum,
              severity: 'error',
              code: 'INSTRUCTION_TOO_LONG',
              message: `第 ${lineNum} 行：instruction 长度不能超过 2000 个字符。`,
            });
          } else {
            result.instruction = decoded;
          }
          i += 1;
        }
        break;
      }
    }
  }

  return result;
}

/**
 * 检测当前槽位列表中缺失（被删或改名）且尚未确认的既有 persistedSlotIds。
 */
export function detectUnconfirmedMissingSlotIds(
  persistedSlotIds: ReadonlySet<string>,
  currentSlots: readonly SlotDefinition[],
  confirmedSlotIds?: ReadonlySet<string>,
): string[] {
  const currentSet = new Set(currentSlots.map((s) => s.slot_id));
  const missing: string[] = [];
  for (const pid of persistedSlotIds) {
    if (!currentSet.has(pid) && !(confirmedSlotIds?.has(pid) ?? false)) {
      missing.push(pid);
    }
  }
  return missing;
}
