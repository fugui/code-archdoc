import { describe, it } from 'node:test';
import assert from 'node:assert/strict';
import type { GenTaskDetailVO, GenerateTaskSubmitResponse } from '../types/domain.ts';
import { ArchdocApiError, formatApiError, formatSlotFailureHint, formatUnverifiedRefMessage } from './errorMessages.ts';
import {
  formatEngineLabel,
  getNonTerminalTaskIds,
  getSubmitButtonLabel,
  getTaskRetryActionMeta,
  hasActiveSlotTasks,
  isTaskMonitoringActive,
  normalizeSubmittedTasks,
  summarizeSplitTasks,
} from './taskSubmitUtils.ts';

function makeTask(id: number, docType: string, status: GenTaskDetailVO['status'], progress: number): GenTaskDetailVO {
  return {
    id,
    repo_id: 1,
    subdirectory: '',
    ref_name: 'main',
    task_kind: 'generate',
    engine: 'opencode',
    priority: 'interactive',
    doc_types: [docType],
    status,
    progress_percent: progress,
    estimated_tokens: 0,
    triggered_by: 1,
    started_at: null,
    finished_at: null,
    created_at: '2026-01-01T00:00:00Z',
  };
}

describe('ADR-15 单运行时提交按钮文案', () => {
  it('按单篇、多篇拆单、批量编排精确生成提交按钮文案', () => {
    assert.equal(getSubmitButtonLabel(false, 1), '开始生成 (1 篇)');
    assert.equal(getSubmitButtonLabel(false, 3), '创建 3 个文档生成任务');
    assert.equal(getSubmitButtonLabel(true, 3), '提交批量编排任务');
  });
});

describe('T-ADR08-15：多文档拆单规范化与增量非终态轮询汇聚', () => {
  it('优先拆解后端 tasks[]，缺失时兼容降级为单任务数组', () => {
    const t1 = makeTask(101, 'system-architecture', 'generating', 40);
    const t2 = makeTask(102, 'ops-and-config', 'ready', 100);
    const splitResp: GenerateTaskSubmitResponse = {
      ...t1,
      created_count: 2,
      tasks: [t1, t2],
    };
    const normalized = normalizeSubmittedTasks(splitResp);
    assert.equal(normalized.length, 2);
    assert.deepEqual(
      normalized.map((t) => t.id),
      [101, 102],
    );

    const legacyResp: GenerateTaskSubmitResponse = { ...t1 };
    const normalizedLegacy = normalizeSubmittedTasks(legacyResp);
    assert.equal(normalizedLegacy.length, 1);
    assert.equal(normalizedLegacy[0].id, 101);
  });

  it('仅过滤非终态任务 ID 并正确聚合拆单总体进度', () => {
    const tActive1 = makeTask(101, 'system-architecture', 'generating', 50);
    const tActive2 = makeTask(102, 'api-and-protocol', 'pending', 10);
    const tDone = makeTask(103, 'ops-and-config', 'ready', 100);
    const tFail = makeTask(104, 'agents-context', 'failed', 40);

    assert.deepEqual(getNonTerminalTaskIds([tActive1, tDone, tFail, tActive2]), [101, 102]);
    const summaryMid = summarizeSplitTasks([tActive1, tActive2, tDone, tFail]);
    assert.equal(summaryMid.total, 4);
    assert.equal(summaryMid.readyCount, 1);
    assert.equal(summaryMid.failedCount, 1);
    assert.equal(summaryMid.activeCount, 2);
    assert.equal(summaryMid.allTerminal, false);
    assert.equal(summaryMid.overallPercent, 65); // (50 + 10 + 100 + 100) / 4 = 65

    const summaryDone = summarizeSplitTasks([tDone, tFail]);
    assert.equal(summaryDone.allTerminal, true);
    assert.equal(summaryDone.overallPercent, 100);
  });
});

describe('ADR-15：ENGINE_UNAVAILABLE 错误映射与 OpenCode 运行时标签归一化', () => {
  it('正确格式化 ENGINE_UNAVAILABLE 中文标题与降级提示且默认回退 OpenCode', () => {
    const err = new ArchdocApiError(400, {
      code: 'ENGINE_UNAVAILABLE',
      error: '未检测到 opencode 二进制',
    });
    const formatted = formatApiError(err);
    assert.equal(formatted.title, 'OpenCode 生成运行时不可用');
    assert.equal(formatted.message, '未检测到 opencode 二进制');
    assert.equal(formatted.code, 'ENGINE_UNAVAILABLE');

    const fallbackFormatted = formatApiError(
      new ArchdocApiError(400, {
        code: 'ENGINE_UNAVAILABLE',
        error: '',
      }),
    );
    assert.match(fallbackFormatted.message, /OpenCode/);
    assert.match(fallbackFormatted.message, /浏览/);
    assert.match(fallbackFormatted.message, /参考文档精修/);
    assert.doesNotMatch(fallbackFormatted.message, /Native/);

    assert.equal(formatEngineLabel('opencode'), 'OpenCode');
    assert.equal(formatEngineLabel(''), 'OpenCode');
    assert.equal(formatEngineLabel(undefined), 'OpenCode');
  });
});

describe('任务中心重试与重新生成动作元数据推导 (getTaskRetryActionMeta)', () => {
  it('失败与取消任务展示「重试」，其中失败任务高亮主按钮，无写权限或非终态不可操作', () => {
    const failedTask: GenTaskDetailVO = {
      ...makeTask(201, 'system-architecture', 'failed', 40),
      repo_name: 'order-service',
      can_write: true,
    };
    const failMeta = getTaskRetryActionMeta(failedTask);
    assert.equal(failMeta.canRetry, true);
    assert.equal(failMeta.isFailureRetry, true);
    assert.equal(failMeta.label, '重试');
    assert.equal(failMeta.modalLabel, '重试任务');
    assert.equal(failMeta.buttonVariant, 'btn-primary');
    assert.deepEqual(failMeta.payload, {});

    const canceledMeta = getTaskRetryActionMeta({
      ...failedTask,
      status: 'canceled',
    });
    assert.equal(canceledMeta.canRetry, true);
    assert.equal(canceledMeta.isFailureRetry, true);
    assert.equal(canceledMeta.label, '重试');
    assert.equal(canceledMeta.buttonVariant, 'btn-outline');

    const noPermMeta = getTaskRetryActionMeta({ ...failedTask, can_write: false });
    assert.equal(noPermMeta.canRetry, false);

    const runningMeta = getTaskRetryActionMeta({
      ...failedTask,
      status: 'generating',
      can_write: true,
    });
    assert.equal(runningMeta.canRetry, false);
  });

  it('已完成单任务与增量刷新任务展示「重新生成」并推导对应请求负载', () => {
    const readyTask: GenTaskDetailVO = {
      ...makeTask(202, 'data-and-contract', 'ready', 100),
      repo_name: 'order-service',
      can_write: true,
    };
    const readyMeta = getTaskRetryActionMeta(readyTask);
    assert.equal(readyMeta.canRetry, true);
    assert.equal(readyMeta.isFailureRetry, false);
    assert.equal(readyMeta.label, '重新生成');
    assert.equal(readyMeta.buttonVariant, 'btn-outline');
    assert.deepEqual(readyMeta.payload, { mode: 'regenerate' });

    const incReadyMeta = getTaskRetryActionMeta({
      ...readyTask,
      task_kind: 'incremental_refresh',
    });
    assert.equal(incReadyMeta.canRetry, true);
    assert.equal(incReadyMeta.label, '重新生成');
    assert.deepEqual(incReadyMeta.payload, {});
  });

  it('批量任务存在失败或取消子任务时展示「重试」并传 only_failed=true，全成功时展示「重新生成」', () => {
    const batchPartialFail: GenTaskDetailVO = {
      ...makeTask(301, 'system-architecture', 'ready', 100),
      task_kind: 'batch',
      can_write: true,
      batch_summary: {
        total_children: 3,
        completed_children: 2,
        failed_children: 1,
        canceled_children: 0,
        running_children: 0,
      },
    };
    const partialMeta = getTaskRetryActionMeta(batchPartialFail);
    assert.equal(partialMeta.canRetry, true);
    assert.equal(partialMeta.isFailureRetry, true);
    assert.equal(partialMeta.label, '重试');
    assert.equal(partialMeta.modalLabel, '重试失败子任务');
    assert.equal(partialMeta.buttonVariant, 'btn-primary');
    assert.deepEqual(partialMeta.payload, { only_failed: true });

    const batchAllReady: GenTaskDetailVO = {
      ...batchPartialFail,
      batch_summary: {
        total_children: 3,
        completed_children: 3,
        failed_children: 0,
        canceled_children: 0,
        running_children: 0,
      },
    };
    const fullRegenMeta = getTaskRetryActionMeta(batchAllReady);
    assert.equal(fullRegenMeta.canRetry, true);
    assert.equal(fullRegenMeta.isFailureRetry, false);
    assert.equal(fullRegenMeta.label, '重新生成');
    assert.equal(fullRegenMeta.buttonVariant, 'btn-outline');
    assert.deepEqual(fullRegenMeta.payload, { mode: 'regenerate', only_failed: false });
  });
});

describe('单槽位重试监控活跃态与失败诊断建议', () => {
  it('主任务 ready 但存在 pending/running 槽位时判定为监控活跃态', () => {
    const base = makeTask(401, 'data-and-contract', 'ready', 100);
    assert.equal(hasActiveSlotTasks(base), false);
    assert.equal(isTaskMonitoringActive(base), false);

    const withFailedOnly: GenTaskDetailVO = {
      ...base,
      slot_tasks: [
        {
          id: 1,
          doc_type_slug: 'data-and-contract',
          doc_type_revision_id: 1,
          slot_id: 'contract_invariants',
          document_id: 10,
          status: 'failed',
          attempt_count: 1,
          model_name: 'm1',
          error_message: '',
          started_at: null,
          finished_at: null,
        },
      ],
    };
    assert.equal(hasActiveSlotTasks(withFailedOnly), false);
    assert.equal(isTaskMonitoringActive(withFailedOnly), false);

    const withRunningSlot: GenTaskDetailVO = {
      ...base,
      slot_tasks: [
        {
          id: 1,
          doc_type_slug: 'data-and-contract',
          doc_type_revision_id: 1,
          slot_id: 'contract_invariants',
          document_id: 10,
          status: 'running',
          attempt_count: 2,
          model_name: 'm1',
          error_message: '',
          started_at: null,
          finished_at: null,
        },
      ],
    };
    assert.equal(hasActiveSlotTasks(withRunningSlot), true);
    assert.equal(isTaskMonitoringActive(withRunningSlot), true);
  });

  it('formatSlotFailureHint 对空信息、锁定、超时、Gate 4、JSON 缺失与默认错误输出可读诊断', () => {
    const emptyHint = formatSlotFailureHint({ slot_id: 'contract_invariants', status: 'failed', error_message: '' });
    assert.match(emptyHint.reason, /未记录具体错误详情/);
    assert.match(emptyHint.suggestion, /重试槽位/);

    const lockedHint = formatSlotFailureHint({
      slot_id: 'contract_invariants',
      status: 'failed',
      error_message: '该章节已处于人工锁定状态且存在既有正文',
    });
    assert.match(lockedHint.suggestion, /解锁/);

    const timeoutHint = formatSlotFailureHint({
      slot_id: 'service_interfaces',
      status: 'failed',
      error_message: '模型长时间无响应（看门狗超时）',
    });
    assert.match(timeoutHint.suggestion, /切换/);

    const secretHint = formatSlotFailureHint({
      slot_id: 'data_storage_models',
      status: 'failed',
      error_message: '输出命中安全凭据保护门禁（Gate 4）被阻断',
    });
    assert.match(secretHint.suggestion, /脱敏/);

    const jsonHint = formatSlotFailureHint({
      slot_id: 'contract_invariants',
      status: 'failed',
      error_message: '模型未返回槽位有效 JSON 章节输出',
    });
    assert.match(jsonHint.suggestion, /重试槽位/);

    const defaultHint = formatSlotFailureHint({
      slot_id: 'contract_invariants',
      status: 'failed',
      error_message: '未知上游网络抖动',
    });
    assert.equal(defaultHint.reason, '未知上游网络抖动');
    assert.match(defaultHint.suggestion, /手工补充/);
  });

  it('formatUnverifiedRefMessage 优先透传 message，其次映射 reason，最后兼容旧修订按 ref_kind 兜底', () => {
    assert.equal(
      formatUnverifiedRefMessage({
        slot_id: 's1',
        ref_kind: 'symbol',
        value: 'Foo',
        severity: 'error',
        reason: 'unauthorized_repo_scope',
        message: '跨模块路径不在授权白名单内',
      }),
      '跨模块路径不在授权白名单内',
    );
    assert.match(
      formatUnverifiedRefMessage({
        slot_id: 's1',
        ref_kind: 'symbol',
        value: 'Dup',
        severity: 'warning',
        reason: 'ambiguous_multiple_matches',
      }),
      /多处/,
    );
    assert.match(
      formatUnverifiedRefMessage({
        slot_id: 's1',
        ref_kind: 'ref_doc',
        value: 'ref_doc:15@v1#sec-2',
        severity: 'error',
      }),
      /参考文档引用未对齐/,
    );
    assert.match(
      formatUnverifiedRefMessage({
        slot_id: 's1',
        ref_kind: 'external_term',
        value: 'SIL-2',
        severity: 'warning',
      }),
      /外部术语/,
    );
    assert.match(
      formatUnverifiedRefMessage({
        slot_id: 's1',
        ref_kind: 'symbol',
        value: 'Bar',
        severity: 'warning',
      }),
      /唯一精确匹配/,
    );
  });
});
