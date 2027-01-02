import { AUTH_TOKEN_KEY } from '@code/common';
import type {
  ActivePreGenQuery,
  AnalyzePreGenPayload,
  ApiErrorBody,
  ConfirmPreGenPayload,
  CreatePreGenSessionPayload,
  PreGenConfirmVO,
  PreGenSessionVO,
  PreGenToolTraceItem,
  SynthesizePreGenPayload,
  UpdatePreGenDraftPayload,
} from '../types';
import { ArchdocApiError } from '../utils/errorMessages';
import { apiRequest, getApiBaseUrl } from './client';

export async function getActivePreGenSession(
  query: ActivePreGenQuery,
): Promise<PreGenSessionVO | null> {
  const qs = new URLSearchParams();
  qs.set('repo_id', String(query.repo_id));
  if (query.subdirectory !== undefined) qs.set('subdirectory', query.subdirectory);
  if (query.ref_name) qs.set('ref_name', query.ref_name);
  if (query.doc_type_slug) qs.set('doc_type_slug', query.doc_type_slug);

  const res = await apiRequest<{ session: PreGenSessionVO | null }>(
    `/pregen-sessions/active?${qs.toString()}`,
  );
  return res.session ?? null;
}

export async function createPreGenSession(
  payload: CreatePreGenSessionPayload,
): Promise<PreGenSessionVO> {
  return apiRequest<PreGenSessionVO>('/pregen-sessions', {
    method: 'POST',
    bodyData: payload,
  });
}

export async function getPreGenSession(id: number): Promise<PreGenSessionVO> {
  return apiRequest<PreGenSessionVO>(`/pregen-sessions/${id}`);
}

export async function patchPreGenSession(
  id: number,
  payload: UpdatePreGenDraftPayload,
): Promise<PreGenSessionVO> {
  return apiRequest<PreGenSessionVO>(`/pregen-sessions/${id}`, {
    method: 'PATCH',
    bodyData: payload,
  });
}

export async function confirmPreGenSession(
  id: number,
  payload: ConfirmPreGenPayload = {},
): Promise<PreGenConfirmVO> {
  return apiRequest<PreGenConfirmVO>(`/pregen-sessions/${id}/confirm`, {
    method: 'POST',
    bodyData: payload,
  });
}

export async function cancelPreGenSession(id: number): Promise<PreGenSessionVO> {
  return apiRequest<PreGenSessionVO>(`/pregen-sessions/${id}/cancel`, {
    method: 'POST',
  });
}

export interface PreGenSSEHandlers {
  onStage?: (stage: string, round: number) => void;
  onToolCall?: (item: PreGenToolTraceItem) => void;
  onResult?: (session: PreGenSessionVO) => void;
  onDone?: (payload: { session_id: number; status: string; latency_ms?: number }) => void;
  onError?: (code: string, message: string) => void;
}

async function streamPreGenEndpoint(
  path: string,
  payload: unknown,
  handlers: PreGenSSEHandlers,
  signal?: AbortSignal,
): Promise<void> {
  const token = typeof localStorage !== 'undefined' ? localStorage.getItem(AUTH_TOKEN_KEY) : null;
  const headers: Record<string, string> = {
    'Content-Type': 'application/json',
    Accept: 'text/event-stream',
  };
  if (token) {
    headers.Authorization = `Bearer ${token}`;
  }

  const resp = await fetch(`${getApiBaseUrl()}${path}`, {
    method: 'POST',
    headers,
    body: JSON.stringify(payload ?? {}),
    signal,
  });

  if (!resp.ok) {
    let errBody: Partial<ApiErrorBody> | null = null;
    try {
      errBody = (await resp.json()) as Partial<ApiErrorBody>;
    } catch {
      errBody = null;
    }
    throw new ArchdocApiError(resp.status, errBody, `引导共创请求失败 (HTTP ${resp.status})`);
  }
  if (!resp.body) {
    throw new Error('服务端未返回有效 SSE 响应流');
  }

  const reader = resp.body.getReader();
  const decoder = new TextDecoder();
  let buffer = '';

  const dispatchBlock = (block: string) => {
    const trimmed = block.trim();
    if (!trimmed || trimmed.startsWith(':')) return;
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
    const rawData = dataLines.join('\n');
    try {
      const parsed = JSON.parse(rawData) as Record<string, unknown>;
      switch (eventName) {
        case 'stage':
          handlers.onStage?.(
            typeof parsed.stage === 'string' ? parsed.stage : '',
            typeof parsed.round === 'number' ? parsed.round : 1,
          );
          break;
        case 'tool_call':
          handlers.onToolCall?.({
            round: typeof parsed.round === 'number' ? parsed.round : 1,
            tool_name: typeof parsed.tool_name === 'string' ? parsed.tool_name : 'tool',
            summary: typeof parsed.summary === 'string' ? parsed.summary : '',
          });
          break;
        case 'result':
          handlers.onResult?.(parsed as unknown as PreGenSessionVO);
          break;
        case 'done':
          handlers.onDone?.({
            session_id: typeof parsed.session_id === 'number' ? parsed.session_id : 0,
            status: typeof parsed.status === 'string' ? parsed.status : '',
            latency_ms: typeof parsed.latency_ms === 'number' ? parsed.latency_ms : undefined,
          });
          break;
        case 'error':
          handlers.onError?.(
            typeof parsed.code === 'string' ? parsed.code : 'AGENT_RUN_FAILED',
            typeof parsed.message === 'string' ? parsed.message : '推理过程出现异常',
          );
          break;
      }
    } catch {
      // 忽略无法解析的 SSE 注释或碎片
    }
  };

  let streamDone = false;
  while (!streamDone) {
    const { done, value } = await reader.read();
    if (done) {
      streamDone = true;
      break;
    }
    buffer += decoder.decode(value, { stream: true }).replace(/\r\n/g, '\n');
    let idx = buffer.indexOf('\n\n');
    while (idx >= 0) {
      const block = buffer.slice(0, idx);
      buffer = buffer.slice(idx + 2);
      dispatchBlock(block);
      idx = buffer.indexOf('\n\n');
    }
  }
  if (buffer.trim()) {
    dispatchBlock(buffer);
  }
}

export async function streamAnalyzePreGenSession(
  id: number,
  payload: AnalyzePreGenPayload,
  handlers: PreGenSSEHandlers,
  signal?: AbortSignal,
): Promise<void> {
  return streamPreGenEndpoint(`/pregen-sessions/${id}/analyze`, payload, handlers, signal);
}

export async function streamSynthesizePreGenSession(
  id: number,
  payload: SynthesizePreGenPayload,
  handlers: PreGenSSEHandlers,
  signal?: AbortSignal,
): Promise<void> {
  return streamPreGenEndpoint(`/pregen-sessions/${id}/synthesize`, payload, handlers, signal);
}
