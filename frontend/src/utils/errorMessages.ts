import type { ApiErrorBody, GenSlotTaskVO, UnverifiedRef, VerifierReport } from '../types';

export interface FormattedApiError {
  title: string;
  message: string;
  code: string;
  status: number;
  currentRevisionNo?: number;
  currentVersion?: number;
  verifierReport?: VerifierReport;
  retryAfterSeconds?: number;
}

/**
 * 统一语义化 API 错误类，保留 HTTP 状态码、机器可读 code 与结构化 details。
 */
export class ArchdocApiError extends Error {
  public readonly status: number;
  public readonly code: string;
  public readonly details?: Record<string, unknown>;
  public readonly rawMessage: string;

  constructor(status: number, body: Partial<ApiErrorBody> | null | undefined, fallbackMessage = '请求失败，请稍后重试') {
    const serverMsg = typeof body?.error === 'string' ? body.error.trim() : '';
    super(serverMsg || fallbackMessage);
    this.name = 'ArchdocApiError';
    this.status = status;
    this.code = typeof body?.code === 'string' && body.code.trim() ? body.code.trim() : inferCodeFromStatus(status);
    this.details = body?.details && typeof body.details === 'object' ? body.details : undefined;
    this.rawMessage = serverMsg;
  }
}

function inferCodeFromStatus(status: number): string {
  switch (status) {
    case 400:
      return 'INVALID_PARAM';
    case 401:
      return 'UNAUTHORIZED';
    case 403:
      return 'FORBIDDEN';
    case 404:
      return 'NOT_FOUND';
    case 409:
      return 'CONFLICT';
    case 422:
      return 'VERIFIER_BLOCKED';
    case 429:
      return 'QUEUE_FULL';
    default:
      return status >= 500 ? 'INTERNAL_ERROR' : 'UNKNOWN_ERROR';
  }
}

function extractVerifierReport(details?: Record<string, unknown>): VerifierReport | undefined {
  if (!details) return undefined;
  const candidate = details.verifier_report;
  if (!candidate || typeof candidate !== 'object') return undefined;
  const rec = candidate as Record<string, unknown>;
  if (typeof rec.can_approve === 'boolean' && typeof rec.blocker_count === 'number') {
    return candidate as VerifierReport;
  }
  return undefined;
}

function extractNumberDetail(details: Record<string, unknown> | undefined, key: string): number | undefined {
  if (!details) return undefined;
  const val = details[key];
  return typeof val === 'number' && Number.isFinite(val) ? val : undefined;
}

/**
 * 将后端错误码与任务失败码映射为对研发友好的中文提示与结构化辅助字段。
 */
export function formatApiError(err: unknown, fallback = '操作失败，请稍后重试'): FormattedApiError {
  if (err instanceof ArchdocApiError) {
    const currentRevisionNo = extractNumberDetail(err.details, 'current_revision_no');
    const currentVersion = extractNumberDetail(err.details, 'current_version');
    const verifierReport = extractVerifierReport(err.details);
    const retryAfterSeconds = extractNumberDetail(err.details, 'retry_after_seconds');

    switch (err.code) {
      case 'OPTIMISTIC_LOCK_CONFLICT': {
        const revHint =
          currentRevisionNo !== undefined
            ? `服务端当前已更新至 v${currentRevisionNo}`
            : '服务端文档已产生新修订';
        return {
          title: '版本冲突（乐观锁拦截）',
          message: `${revHint}，当前编辑草稿已过期，请刷新最新内容后再提交保存。`,
          code: err.code,
          status: err.status,
          currentRevisionNo,
        };
      }
      case 'VERIFIER_BLOCKED': {
        const blockerCount = verifierReport?.blocker_count ?? 0;
        const errorCount = verifierReport?.error_count ?? 0;
        const reason =
          blockerCount > 0
            ? `检出 ${blockerCount} 项阻断性安全风险（如明文凭据/私钥泄漏），请先清除敏感内容后重试。`
            : errorCount > 0
              ? `存在 ${errorCount} 项必填槽位或校验错误，请完善后再发布。`
              : err.rawMessage;
        return {
          title: '发布被 Verifier 硬门禁拦截',
          message: reason,
          code: err.code,
          status: err.status,
          verifierReport,
        };
      }
      case 'PATH_ESCAPE':
        return {
          title: '非法路径访问被拦截',
          message: '目标源码路径超出仓库沙箱边界（包含目录穿越或越界符号链接），系统已拒绝读取。',
          code: err.code,
          status: err.status,
        };
      case 'DRAFT_ACCESS_DENIED':
        return {
          title: '无权查看未发布草稿',
          message: '仅该仓库/子目录负责人或管理员可查看未发布草稿与修订历史，普通用户仅可访问已发布版本。',
          code: err.code,
          status: err.status,
        };
      case 'DOC_REPO_NOT_CONFIGURED':
        return {
          title: '尚未配置文档仓',
          message: err.rawMessage || '当前架构作用域及其上级均未绑定 Git 文档仓，请先在参考文档抽屉中配置。',
          code: err.code,
          status: err.status,
        };
      case 'GIT_AUTH_NOT_CONFIGURED':
        return {
          title: '未配置 CodeArts 写授权',
          message: err.rawMessage || '请先配置平台统一 CodeArts Token，或在「运行与存储运维」中为目标仓库绑定独立授权。',
          code: err.code,
          status: err.status,
        };
      case 'GIT_PROVIDER_ERROR':
        return {
          title: 'CodeArts 平台接口异常',
          message: err.rawMessage || '调用 CodeArts 建分支、提交或创建 MR 接口失败，请检查 Token 权限与网络连通性。',
          code: err.code,
          status: err.status,
        };
      case 'FORBIDDEN':
        return {
          title: '操作权限不足',
          message: err.rawMessage || '您没有当前仓库/子目录的写入或治理权限。',
          code: err.code,
          status: err.status,
        };
      case 'INVALID_SUBDIR':
        return {
          title: '子目录参数非法',
          message: '子目录路径禁止包含 ".."、反斜杠或绝对路径前缀，请修正后重试。',
          code: err.code,
          status: err.status,
        };
      case 'DOC_TYPE_INACTIVE':
        return {
          title: '文档类型已停用',
          message: err.rawMessage || '所选文档类型已停用或不存在，请刷新后重新选择。',
          code: err.code,
          status: err.status,
        };
      case 'ENGINE_UNAVAILABLE':
        return {
          title: 'OpenCode 生成运行时不可用',
          message:
            err.rawMessage ||
            'OpenCode 智能体运行时当前不可用，请联系管理员检查 OpenCode 服务环境。文档浏览、人工直编、发布与参考文档精修不受影响。',
          code: err.code,
          status: err.status,
        };
      case 'MIGRATION_CONFLICT':
        return {
          title: '目标子目录已存在同类型文档（迁移冲突）',
          message:
            err.rawMessage ||
            '目标子目录与源子目录存在同类型文档冲突，请先清理冲突文档或更换目标子目录后重试。',
          code: err.code,
          status: err.status,
        };
      case 'REMOTE_BRANCH_FETCH_FAILED':
        return {
          title: '获取远端分支列表失败',
          message:
            err.rawMessage ||
            '无法连接远端 Git 仓库获取分支信息，请检查仓库远端地址、认证凭证或网络连通性后重试。',
          code: err.code,
          status: err.status,
        };
      case 'QUEUE_FULL': {
        const waitHint = retryAfterSeconds ? `，建议约 ${retryAfterSeconds} 秒后重试` : '';
        return {
          title: '任务队列已满',
          message: `当前并发生成任务较多${waitHint}。`,
          code: err.code,
          status: err.status,
          retryAfterSeconds,
        };
      }
      case 'UNAUTHORIZED':
        return {
          title: '登录会话已失效',
          message: '您的登录凭证已过期或无效，请重新登录。',
          code: err.code,
          status: err.status,
        };
      case 'NOT_FOUND':
        return {
          title: '目标资源不存在',
          message: err.rawMessage || '请求的仓库、文档、修订或源码文件不存在。',
          code: err.code,
          status: err.status,
        };
      case 'HOME_BINDING_PROTECTED':
        return {
          title: '受保护的主归属绑定',
          message:
            err.rawMessage || '活跃参考文档的唯一主归属绑定受防孤儿保护，请先转移归属作用域或归档后再删除。',
          code: err.code,
          status: err.status,
        };
      case 'VERSION_CONFLICT': {
        const verHint =
          currentVersion !== undefined
            ? `服务端参考文档已更新至 v${currentVersion}`
            : '服务端参考文档已更新至新版本';
        return {
          title: '参考文档版本冲突',
          message: err.rawMessage || `${verHint}，请对比最新内容后再合并保存。`,
          code: err.code,
          status: err.status,
          currentVersion,
        };
      }
      case 'ALREADY_BOUND':
        return {
          title: '作用域重复绑定',
          message: err.rawMessage || '该参考文档已绑定到当前目标作用域，无需重复绑定。',
          code: err.code,
          status: err.status,
        };
      case 'PAYLOAD_TOO_LARGE':
        return {
          title: '文档体积超出上限',
          message: err.rawMessage || '参考文档单篇正文大小超出服务端配置上限（默认 512KB），请精简后重试。',
          code: err.code,
          status: err.status,
        };
      case 'INLINE_BASE64_IMAGE':
        return {
          title: '禁止内联大体积 Base64 图片',
          message: err.rawMessage || '参考文档正文包含超大 Base64 Data URI，请改用外链或精简图表文本。',
          code: err.code,
          status: err.status,
        };
      case 'SECRET_DETECTED':
        return {
          title: '检出高危明文凭据（已硬阻断）',
          message:
            err.rawMessage || '参考文档包含私钥、固定前缀令牌或带密码 URL 等高危明文凭据，请手工彻底脱敏后重新保存。',
          code: err.code,
          status: err.status,
        };
      case 'SECRET_CONFIRM_REQUIRED':
        return {
          title: '检测到疑似敏感片段，请确认处理方式',
          message:
            err.rawMessage || '文本包含疑似密钥赋值或高熵字符串，可点击“自动脱敏并保存”或手动清理后提交。',
          code: err.code,
          status: err.status,
        };
      case 'PREGEN_SECRET_BLOCKED':
        return {
          title: '输入命中 Gate 4 凭据防泄漏门禁',
          message:
            err.rawMessage || '写作说明或回答中包含疑似明文私钥、Token 或高熵凭据，请先脱敏移除后再提交。',
          code: err.code,
          status: err.status,
        };
      case 'INVALID_PREGEN_PARAM':
      case 'INVALID_TASK_PARAM':
        return {
          title: '任务或写作说明参数非法',
          message: err.rawMessage || '请检查目标说明长度、关注路径或所选模板组合后重试。',
          code: err.code,
          status: err.status,
        };
      case 'PREGEN_BUSY_CONFLICT':
        return {
          title: '会话正在执行中',
          message: err.rawMessage || '当前引导共创会话正在分析或汇总中，请等待当前步骤完成或点击中断后再操作。',
          code: err.code,
          status: err.status,
        };
      case 'PREGEN_MAX_ROUNDS_EXCEEDED':
        return {
          title: '已达到追问轮次上限',
          message: err.rawMessage || '当前会话已完成全部追问轮次，请直接整理生成写作蓝图。',
          code: err.code,
          status: err.status,
        };
      default:
        return {
          title: '请求执行失败',
          message: err.rawMessage || fallback,
          code: err.code,
          status: err.status,
        };
    }
  }

  if (err instanceof Error && err.message.trim()) {
    return {
      title: '操作失败',
      message: err.message.trim(),
      code: 'UNKNOWN_ERROR',
      status: 0,
    };
  }

  return {
    title: '操作失败',
    message: fallback,
    code: 'UNKNOWN_ERROR',
    status: 0,
  };
}

/**
 * 将异步任务的 error_code 映射为友好中文标题与建议说明（用于 GenerateTaskModal 展示）。
 */
export function formatTaskErrorCode(errorCode?: string, fallbackMessage?: string): { title: string; message: string } {
  const code = (errorCode || '').trim().toUpperCase();
  if (!code) {
    return {
      title: '任务执行失败',
      message: fallbackMessage || '任务执行过程中发生异常，可查看失败槽位并尝试单槽位重试。',
    };
  }
  const formatted = formatApiError(new ArchdocApiError(400, { code, error: fallbackMessage || '' }));
  return {
    title: formatted.title,
    message: formatted.message,
  };
}

export interface SlotFailureHint {
  reason: string;
  suggestion: string;
}

/**
 * 将槽位失败信息归一化为清晰的「失败原因」与「处理建议」，兼容历史 error_message 为空的脏记录。
 */
export function formatSlotFailureHint(
  slot: Pick<GenSlotTaskVO, 'slot_id' | 'status' | 'error_message'>,
): SlotFailureHint {
  const raw = (slot.error_message || '').trim();
  if (!raw) {
    return {
      reason: '未记录具体错误详情（可能因模型未返回该槽位内容或触发锁定章节跳过规则）',
      suggestion: '可点击右侧「重试槽位」查看上方实时执行流定位原因，或直接进入工作台手工补充该章节。',
    };
  }
  if (raw.includes('人工锁定') || raw.includes('锁定状态')) {
    return {
      reason: raw,
      suggestion: '请先进入工作台将该章节解锁为 auto / hybrid 后再重试，或直接在工作台手工编辑。',
    };
  }
  if (raw.includes('超时') || /timeout/i.test(raw)) {
    return {
      reason: raw,
      suggestion: '可点击「重试槽位」单独重跑；若持续超时，请切换响应更快的模型后点击「重新生成」。',
    };
  }
  if (raw.includes('凭据') || raw.includes('Gate 4')) {
    return {
      reason: raw,
      suggestion: '请先排查对应源码中是否存在疑似明文密钥或私钥，脱敏后再重试或进入工作台手工编写该章节。',
    };
  }
  if (raw.includes('JSON') || raw.includes('未返回') || raw.includes('解析')) {
    return {
      reason: raw,
      suggestion: '模型输出格式异常，可点击「重试槽位」单独重跑；若持续失败，请切换模型或进入工作台手工补充。',
    };
  }
  if (raw.includes('未初始化') || raw.includes('不可用')) {
    return {
      reason: raw,
      suggestion: '请检查宿主机 OpenCode 运行时状态，或联系管理员在运维页面排查服务连通性后再重试。',
    };
  }
  return {
    reason: raw,
    suggestion: '可点击右侧「重试槽位」单独重跑并观察上方实时执行流，或进入工作台手工补充该章节。',
  };
}

const UNVERIFIED_REASON_LABELS: Record<string, string> = {
  unauthorized_repo_scope: '跨模块路径不在当前模块授权白名单内',
  module_doc_not_found: '未找到目标子模块的已归档摘要',
  path_escape: '路径包含非法目录穿越或越界符号链接',
  missing_file_path: '仅声明了符号，未提供对应源码文件路径',
  file_not_found: '当前代码快照中未找到对应文件',
  empty_file: '目标文件内容为空，无法验证符号',
  line_range_out_of_bounds: '声明的行号区间超出文件实际行数',
  text_not_found_in_range: '声明的行号区间内未找到对应符号',
  ambiguous_multiple_matches: '文件中存在多处同名匹配，请补充精确行号区间',
  text_not_found: '目标文件中未找到对应符号',
  declared_external_term: '命中参考文档声明的外部领域术语（非本仓定义）',
  ref_doc_invalid_format: '参考文档引用格式非法（应为 ref_doc:<id>@v<ver>）',
  ref_doc_section_fallback: '未找到精确章节 ID，已自动降级为整篇文档引用',
  ref_doc_stale: '参考文档已解绑或为历史版本，仅作提示不阻断发布',
  ref_doc_not_bound: '参考文档未绑定或不存在于当前任务快照中',
};

/**
 * 格式化 Verifier 未验证引用的具体失败原因，兼容历史已落库且无 message/reason 字段的旧修订。
 */
export function formatUnverifiedRefMessage(ref: UnverifiedRef): string {
  const direct = (ref.message || '').trim();
  if (direct) return direct;
  const reasonKey = (ref.reason || '').trim();
  if (reasonKey && UNVERIFIED_REASON_LABELS[reasonKey]) {
    return UNVERIFIED_REASON_LABELS[reasonKey];
  }
  switch (ref.ref_kind) {
    case 'ref_doc':
      return '参考文档引用未对齐（请检查文档编号或章节 ID）';
    case 'external_term':
      return '属于参考文档声明的外部术语';
    default:
      return '未在当前快照源码或契约中找到唯一精确匹配';
  }
}
