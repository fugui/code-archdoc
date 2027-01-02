import type {
  PreGenAnswer,
  PreGenQuestion,
  PreGenQuestionPriority,
  PreGenRound,
  PreGenSessionVO,
  PreGenStatus,
} from '../types';

export type PreGenWizardStep = 1 | 2 | 3;

const PRIORITY_RANK: Record<PreGenQuestionPriority, number> = {
  core_decision: 1,
  boundary: 2,
  detail: 3,
};

/**
 * 将后端 PreGenSession 状态映射为三步向导当前激活步骤。
 */
export function derivePreGenStep(status?: PreGenStatus | null): PreGenWizardStep {
  switch (status) {
    case 'analyzing':
    case 'awaiting_answers':
      return 2;
    case 'synthesizing':
    case 'blueprint_ready':
    case 'confirmed':
      return 3;
    case 'draft':
    case 'failed':
    case 'canceled':
    case 'expired':
    default:
      return 1;
  }
}

export function getPreGenStepLabel(status?: PreGenStatus | null): string {
  const step = derivePreGenStep(status);
  switch (step) {
    case 1:
      return 'Step 1 · 明确范围与想法';
    case 2:
      return 'Step 2 · 预分析与澄清问答';
    case 3:
      return 'Step 3 · 确认蓝图并生成';
  }
}

export function getQuestionPriorityLabel(priority: PreGenQuestionPriority): string {
  switch (priority) {
    case 'core_decision':
      return '核心决策';
    case 'boundary':
      return '边界确认';
    case 'detail':
      return '细节补充';
  }
}

/**
 * 按优先级（core_decision > boundary > detail）排序单轮问题卡片，保持原数组不变。
 */
export function sortPreGenQuestions(questions: PreGenQuestion[]): PreGenQuestion[] {
  return [...questions].sort((a, b) => {
    const ra = PRIORITY_RANK[a.priority] ?? 9;
    const rb = PRIORITY_RANK[b.priority] ?? 9;
    return ra - rb;
  });
}

/**
 * 收集所有轮次的问题列表（按轮次顺序，每轮内按优先级排序）。
 */
export function collectAllPreGenQuestions(rounds: PreGenRound[]): PreGenQuestion[] {
  const out: PreGenQuestion[] = [];
  for (const r of rounds ?? []) {
    out.push(...sortPreGenQuestions(r.questions ?? []));
  }
  return out;
}

/**
 * 从会话已落库的 rounds[] 恢复前端作答映射表。
 */
export function buildInitialAnswerMap(rounds: PreGenRound[]): Record<string, PreGenAnswer> {
  const map: Record<string, PreGenAnswer> = {};
  for (const r of rounds ?? []) {
    for (const ans of r.answers ?? []) {
      if (ans?.question_id) {
        map[ans.question_id] = {
          question_id: ans.question_id,
          selected_option_ids: [...(ans.selected_option_ids ?? [])],
          custom_text: ans.custom_text ?? '',
          skipped: Boolean(ans.skipped),
        };
      }
    }
  }
  return map;
}

/**
 * 判断单个问题是否已明确作答（未跳过，且勾选至少 1 个选项或填写了非空自定义说明）。
 */
export function isQuestionAnswered(answer?: PreGenAnswer): boolean {
  if (!answer || answer.skipped) return false;
  const hasSelection = Array.isArray(answer.selected_option_ids) && answer.selected_option_ids.length > 0;
  const hasCustom = typeof answer.custom_text === 'string' && answer.custom_text.trim().length > 0;
  return hasSelection || hasCustom;
}

/**
 * 检测全部轮次中尚未作答（或显式跳过）的问题，用于 Step 2 提交前展示「待确认假设」提示。
 */
export function findUnansweredQuestions(
  rounds: PreGenRound[],
  answerMap: Record<string, PreGenAnswer>,
): PreGenQuestion[] {
  const all = collectAllPreGenQuestions(rounds);
  return all.filter((q) => !isQuestionAnswered(answerMap[q.id]));
}

/**
 * 「一键采纳全部推荐」纯函数：为所有问题填充推荐选项（保留用户已填写的自定义说明）。
 */
export function adoptAllRecommendedAnswers(
  rounds: PreGenRound[],
  current: Record<string, PreGenAnswer>,
): Record<string, PreGenAnswer> {
  const next: Record<string, PreGenAnswer> = { ...current };
  for (const q of collectAllPreGenQuestions(rounds)) {
    const rec = q.options.find((opt) => opt.recommended) ?? q.options[0];
    if (!rec) continue;
    const prev = next[q.id];
    next[q.id] = {
      question_id: q.id,
      selected_option_ids: [rec.id],
      custom_text: prev?.custom_text ?? '',
      skipped: false,
    };
  }
  return next;
}

/**
 * 将作答映射序列化为后端 PreGenAnswer[] 提交数组。
 */
export function serializeAnswerMap(
  rounds: PreGenRound[],
  answerMap: Record<string, PreGenAnswer>,
): PreGenAnswer[] {
  const out: PreGenAnswer[] = [];
  for (const q of collectAllPreGenQuestions(rounds)) {
    const ans = answerMap[q.id];
    if (!ans) continue;
    out.push({
      question_id: q.id,
      selected_option_ids: ans.selected_option_ids ?? [],
      custom_text: (ans.custom_text ?? '').trim() || undefined,
      skipped: Boolean(ans.skipped),
    });
  }
  return out;
}

/**
 * 将多行/逗号分隔的 focus_hints 输入规范化为去重相对路径数组。
 */
export function parseFocusHintsInput(raw: string): string[] {
  const parts = raw
    .split(/[\r\n,]+/)
    .map((s) => s.trim())
    .filter(Boolean);
  return Array.from(new Set(parts));
}

/**
 * 前端侧快速校验 focus_hints 路径安全性（与后端 ValidateSafeRelativePath 对齐）。
 */
export function validateFocusHintsClient(hints: string[]): string | null {
  if (hints.length > 10) {
    return '重点关注路径最多填写 10 条';
  }
  for (const h of hints) {
    if (h.startsWith('/') || h.startsWith('~') || h.includes('\\') || h.includes('\0')) {
      return `非法路径 "${h}"：仅允许相对路径且禁止反斜杠`;
    }
    if (h.split('/').some((seg) => seg === '..')) {
      return `非法路径 "${h}"：禁止包含 ".." 路径穿越`;
    }
    const lower = h.toLowerCase();
    if (/(^|\/)\.?env($|\.)|\.env($|\.)/.test(lower)) {
      return `禁止引用敏感环境文件路径 "${h}"`;
    }
  }
  return null;
}

/**
 * 从活跃草稿会话构造 ModeSwitchCards 恢复横幅摘要。
 */
export function buildActiveDraftSummary(sess: PreGenSessionVO): {
  id: number;
  docTypeDisplayName: string;
  refName: string;
  stepLabel: string;
  contextDrift: boolean;
} {
  return {
    id: sess.id,
    docTypeDisplayName: sess.doc_type_display_name || sess.doc_type_slug,
    refName: sess.ref_name,
    stepLabel: getPreGenStepLabel(sess.status),
    contextDrift: Boolean(sess.context_drift),
  };
}
