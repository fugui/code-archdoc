import { AUTH_TOKEN_KEY } from '@code/common';
import type {
  BatchGenerateTaskPayload,
  CancelTaskResponse,
  EnginesResponse,
  GenSlotTaskVO,
  GenTaskDetailVO,
  GenerateTaskPayload,
  GenerateTaskSubmitResponse,
  RetryTaskPayload,
  TaskEventVO,
  TaskListQuery,
  TaskListResponse,
  TaskStreamEventType,
} from '../types';
import { apiRequest, getApiBaseUrl } from './client';

export async function listEngines(): Promise<EnginesResponse> {
  return apiRequest<EnginesResponse>('/engines');
}

export async function triggerGenerateTask(
  payload: GenerateTaskPayload,
): Promise<GenerateTaskSubmitResponse> {
  return apiRequest<GenerateTaskSubmitResponse>('/tasks/generate', {
    method: 'POST',
    bodyData: payload,
  });
}

export async function triggerBatchGenerateTask(
  payload: BatchGenerateTaskPayload,
): Promise<GenTaskDetailVO> {
  return apiRequest<GenTaskDetailVO>('/tasks/generate-batch', {
    method: 'POST',
    bodyData: payload,
  });
}

export async function listTasks(query: TaskListQuery = {}): Promise<TaskListResponse> {
  const qs = new URLSearchParams();
  if (query.page) qs.set('page', String(query.page));
  if (query.pageSize) qs.set('page_size', String(query.pageSize));
  if (query.repoId) qs.set('repo_id', String(query.repoId));
  if (query.subdirectory !== undefined) qs.set('subdirectory', query.subdirectory);
  if (query.status && query.status !== 'all') qs.set('status', query.status);
  if (query.taskKind && query.taskKind !== 'all') qs.set('task_kind', query.taskKind);
  if (query.engine && query.engine !== 'all') qs.set('engine', query.engine);
  if (query.mine) qs.set('mine', 'true');
  if (query.topLevelOnly) qs.set('top_level_only', 'true');

  const suffix = qs.toString() ? `?${qs.toString()}` : '';
  return apiRequest<TaskListResponse>(`/tasks${suffix}`);
}

export async function getTaskDetail(taskId: number): Promise<GenTaskDetailVO> {
  return apiRequest<GenTaskDetailVO>(`/tasks/${taskId}`);
}

export async function cancelTask(taskId: number): Promise<CancelTaskResponse> {
  return apiRequest<CancelTaskResponse>(`/tasks/${taskId}/cancel`, {
    method: 'POST',
  });
}

export async function retryTask(
  taskId: number,
  payload?: RetryTaskPayload,
): Promise<GenerateTaskSubmitResponse> {
  return apiRequest<GenerateTaskSubmitResponse>(`/tasks/${taskId}/retry`, {
    method: 'POST',
    bodyData: payload ?? {},
  });
}

export async function retrySlotTask(taskId: number, slotTaskId: number): Promise<GenSlotTaskVO> {
  return apiRequest<GenSlotTaskVO>(`/tasks/${taskId}/slots/${slotTaskId}/retry`, {
    method: 'POST',
  });
}

export interface StreamTaskEventsOptions {
  taskId: number;
  signal?: AbortSignal;
  onSnapshot?: (detail: GenTaskDetailVO) => void;
  onEvent?: (ev: TaskEventVO) => void;
}

/**
 * 订阅运行中任务的实时步骤、只读工具调用摘要与槽位进度 SSE 事件流（GET /api/tasks/:task_id/events）。
 * 通过 Authorization Bearer 头携带 JWT，严禁经 URL Query 传递 Token。
 */
export async function streamTaskEvents(options: StreamTaskEventsOptions): Promise<void> {
  const { taskId, signal, onSnapshot, onEvent } = options;
  const token = typeof localStorage !== 'undefined' ? localStorage.getItem(AUTH_TOKEN_KEY) : null;
  const headers: Record<string, string> = {
    Accept: 'text/event-stream',
  };
  if (token) {
    headers.Authorization = `Bearer ${token}`;
  }
  const resp = await fetch(`${getApiBaseUrl()}/tasks/${taskId}/events`, {
    method: 'GET',
    headers,
    signal,
  });
  if (!resp.ok || !resp.body) {
    throw new Error(`订阅任务事件流失败 (HTTP ${resp.status})`);
  }

  const reader = resp.body.getReader();
  const decoder = new TextDecoder();
  let buffer = '';

  const dispatchBlock = (block: string) => {
    const trimmed = block.trim();
    if (!trimmed) return;
    let eventName = 'message';
    const dataLines: string[] = [];
    for (const rawLine of trimmed.split(/\r?\n/)) {
      if (rawLine.startsWith('event:')) {
        eventName = rawLine.slice(6).trim();
      } else if (rawLine.startsWith('data:')) {
        dataLines.push(rawLine.slice(5).trim());
      }
    }
    if (dataLines.length === 0) return;
    try {
      const parsed = JSON.parse(dataLines.join('\n')) as unknown;
      if (eventName === 'snapshot' && onSnapshot) {
        onSnapshot(parsed as GenTaskDetailVO);
        return;
      }
      if (onEvent && parsed && typeof parsed === 'object') {
        const rec = parsed as Partial<TaskEventVO>;
        onEvent({
          task_id: typeof rec.task_id === 'number' ? rec.task_id : taskId,
          type: (rec.type ?? eventName) as TaskStreamEventType,
          slot_id: rec.slot_id,
          tool_name: rec.tool_name,
          summary: rec.summary,
          completed_slots: rec.completed_slots,
          total_slots: rec.total_slots,
          timestamp: rec.timestamp ?? new Date().toISOString(),
        });
      }
    } catch {
      // 忽略异常 SSE 帧，保持流消费稳定
    }
  };

  for (;;) {
    const { done, value } = await reader.read();
    if (done) break;
    buffer += decoder.decode(value, { stream: true }).replace(/\r\n/g, '\n');
    let sep = buffer.indexOf('\n\n');
    while (sep >= 0) {
      dispatchBlock(buffer.slice(0, sep));
      buffer = buffer.slice(sep + 2);
      sep = buffer.indexOf('\n\n');
    }
  }
  if (buffer.trim()) {
    dispatchBlock(buffer);
  }
}
