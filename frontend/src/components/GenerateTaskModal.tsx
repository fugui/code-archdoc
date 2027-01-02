import React, { useCallback, useEffect, useMemo, useRef, useState } from 'react';
import {
  AlertTriangle,
  ArrowLeft,
  ChevronDown,
  ChevronRight,
  Cpu,
  ExternalLink,
  FolderTree,
  Loader2,
  Play,
  RefreshCw,
  RotateCcw,
  Square,
} from 'lucide-react';
import { Modal, StatusTag, useConfirm, useToast, type StatusType } from '@code/common';
import RefDocFrozenSummary from './coverage/RefDocFrozenSummary';
import RefDocSelectionTree from './coverage/RefDocSelectionTree';
import ModeSwitchCards from './pregen/ModeSwitchCards';
import PreGenStepBlueprint from './pregen/PreGenStepBlueprint';
import PreGenStepBrief from './pregen/PreGenStepBrief';
import PreGenStepQA from './pregen/PreGenStepQA';
import { getOpenCodeModels } from '../api/opencode';
import {
  cancelPreGenSession,
  confirmPreGenSession,
  createPreGenSession,
  getActivePreGenSession,
  patchPreGenSession,
  streamAnalyzePreGenSession,
  streamSynthesizePreGenSession,
} from '../api/pregen';
import { getEffectiveRefDocs } from '../api/refDocs';
import { listRepoModules, refreshRepoModules } from '../api/repos';
import {
  cancelTask,
  getTaskDetail,
  retrySlotTask,
  retryTask,
  streamTaskEvents,
  triggerBatchGenerateTask,
  triggerGenerateTask,
} from '../api/tasks';
import type {
  DocTypeSummaryVO,
  EffectiveRefDocVO,
  FrozenBlueprint,
  GenSlotTaskVO,
  GenTaskDetailVO,
  IntentKind,
  InteractionMode,
  OpenCodeModelCatalogVO,
  PreGenAnswer,
  PreGenSessionVO,
  PreGenToolTraceItem,
  RepoModuleVO,
  SlotTaskStatus,
  SwitchRepoBranchVO,
  TaskEventVO,
  TaskStatus,
  UserBriefPayload,
} from '../types';
import { formatApiError, formatSlotFailureHint, formatTaskErrorCode } from '../utils/errorMessages';
import { isBatchTaskKind } from '../utils/moduleUtils';
import { buildExcludedRefDocIds } from '../utils/refDocUtils';
import {
  adoptAllRecommendedAnswers,
  buildActiveDraftSummary,
  buildInitialAnswerMap,
  derivePreGenStep,
  parseFocusHintsInput,
  resolveInitialModalDocTypeSelection,
  serializeAnswerMap,
  validateFocusHintsClient,
  type PreGenWizardStep,
} from '../utils/pregenUtils';
import {
  formatEngineLabel,
  getNonTerminalTaskIds,
  getSubmitButtonLabel,
  getTaskRetryActionMeta,
  hasActiveSlotTasks,
  isTaskMonitoringActive,
  normalizeSubmittedTasks,
  summarizeSplitTasks,
} from '../utils/taskSubmitUtils';
import { shortSha } from '../utils/urlQuery';
import RepoBranchSelector from './RepoBranchSelector';

export interface GenerateTaskScope {
  repoId: number;
  repoName: string;
  subdirectory: string;
  archElementId?: number;
  branch: string;
  defaultBranch?: string;
  isBranchOverridden?: boolean;
  canSwitchBranch?: boolean;
  canWrite: boolean;
}

export interface GenerateTaskModalProps {
  open: boolean;
  scope: GenerateTaskScope | null;
  docTypes: DocTypeSummaryVO[];
  initialDocTypeSlugs?: string[];
  initialMode?: 'generate' | 'regenerate';
  initialTaskId?: number | null;
  batchMode?: boolean;
  initialSelectedModules?: string[];
  onClose: () => void;
  onTaskCompleted?: () => void;
  onModulesRefreshed?: () => void;
  onBranchChanged?: (res: SwitchRepoBranchVO) => void;
  onOpenStudio?: (repoId: number, docId?: number, subdirectory?: string) => void;
  onOpenTaskCenter?: () => void;
}

const TERMINAL_STATUSES = new Set<TaskStatus>(['ready', 'failed', 'canceled']);

const STAGE_ORDER: Array<{ key: TaskStatus; label: string }> = [
  { key: 'pending', label: '1. 排队入队' },
  { key: 'extracting', label: '2. RepoMap 构建' },
  { key: 'generating', label: '3. OpenCode 章节生成' },
  { key: 'verifying', label: '4. Verifier 校验' },
  { key: 'ready', label: '5. 生成就绪' },
];

function taskStatusMeta(status: TaskStatus): { label: string; tag: StatusType } {
  switch (status) {
    case 'pending':
      return { label: '排队中', tag: 'pending' };
    case 'extracting':
      return { label: 'RepoMap 构建中', tag: 'running' };
    case 'generating':
      return { label: 'OpenCode 生成中', tag: 'running' };
    case 'verifying':
      return { label: 'Verifier 校验中', tag: 'running' };
    case 'ready':
      return { label: '已完成', tag: 'success' };
    case 'failed':
      return { label: '执行失败', tag: 'failed' };
    case 'canceled':
      return { label: '已取消', tag: 'neutral' };
  }
}

function slotStatusMeta(status: SlotTaskStatus): { label: string; tag: StatusType } {
  switch (status) {
    case 'pending':
      return { label: '待执行', tag: 'pending' };
    case 'running':
      return { label: '生成中', tag: 'running' };
    case 'completed':
      return { label: '已完成', tag: 'success' };
    case 'failed':
      return { label: '失败', tag: 'failed' };
    case 'skipped_locked':
      return { label: '锁定豁免', tag: 'warning' };
    case 'canceled':
      return { label: '已取消', tag: 'neutral' };
  }
}

function stageIndex(status: TaskStatus): number {
  const idx = STAGE_ORDER.findIndex((s) => s.key === status);
  return idx >= 0 ? idx : 0;
}

export const GenerateTaskModal: React.FC<GenerateTaskModalProps> = ({
  open,
  scope,
  docTypes,
  initialDocTypeSlugs,
  initialMode = 'generate',
  initialTaskId = null,
  batchMode = false,
  initialSelectedModules,
  onClose,
  onTaskCompleted,
  onModulesRefreshed,
  onBranchChanged,
  onOpenStudio,
  onOpenTaskCenter,
}) => {
  const { showToast } = useToast();
  const confirm = useConfirm();

  const activeDocTypes = useMemo(() => docTypes.filter((d) => d.is_active), [docTypes]);
  const docTypeDisplayMap = useMemo(
    () => new Map(docTypes.map((dt) => [dt.slug, dt.display_name])),
    [docTypes],
  );

  const [selectedSlugs, setSelectedSlugs] = useState<string[]>([]);
  const [mode, setMode] = useState<'generate' | 'regenerate'>(initialMode);
  const [submitting, setSubmitting] = useState<boolean>(false);
  const [canceling, setCanceling] = useState<boolean>(false);
  const [retryingSlotId, setRetryingSlotId] = useState<number | null>(null);
  const [retryingTaskId, setRetryingTaskId] = useState<number | null>(null);
  const [taskDetail, setTaskDetail] = useState<GenTaskDetailVO | null>(null);
  const [splitTasks, setSplitTasks] = useState<GenTaskDetailVO[]>([]);
  const [drilldownTaskId, setDrilldownTaskId] = useState<number | null>(null);
  const [pollError, setPollError] = useState<string>('');
  const [liveEvents, setLiveEvents] = useState<TaskEventVO[]>([]);
  const [sseConnected, setSseConnected] = useState<boolean>(false);
  const [sseEpoch, setSseEpoch] = useState<number>(0);

  const monitoringTaskId = taskDetail?.id ?? null;
  const hasActiveSlot = hasActiveSlotTasks(taskDetail);
  const isMonitoringActive = isTaskMonitoringActive(taskDetail);
  const isMonitoringTerminal = Boolean(taskDetail && !isMonitoringActive);
  const isTerminalRef = useRef<boolean>(false);
  isTerminalRef.current = isMonitoringTerminal;
  const activeStreamTaskRef = useRef<number | null>(null);
  const activeSseRef = useRef<boolean>(false);
  const seenEventKeysRef = useRef<Set<string>>(new Set());
  const sseListRef = useRef<HTMLDivElement | null>(null);

  useEffect(() => {
    const el = sseListRef.current;
    if (!el || liveEvents.length === 0) return;
    if (el.scrollHeight - el.scrollTop - el.clientHeight < 36) {
      el.scrollTop = el.scrollHeight;
    }
  }, [liveEvents]);

  // 监测到活跃重试槽位且当前无 SSE 连接时，自动触发重连（不清空既有历史事件）
  useEffect(() => {
    if (!open || !monitoringTaskId || !hasActiveSlot || activeSseRef.current) {
      return;
    }
    setSseEpoch((prev) => prev + 1);
  }, [open, monitoringTaskId, hasActiveSlot, sseConnected]);

  useEffect(() => {
    if (!open || !monitoringTaskId) {
      activeStreamTaskRef.current = null;
      activeSseRef.current = false;
      setLiveEvents([]);
      setSseConnected(false);
      seenEventKeysRef.current.clear();
      return;
    }

    let disposed = false;
    let reconnectTimer: number | null = null;
    const ctrl = new AbortController();
    // 仅在切换监控任务 ID 时清空历史事件；同任务重试重连保留历史并通过 seq 去重无缝追加
    if (activeStreamTaskRef.current !== monitoringTaskId) {
      activeStreamTaskRef.current = monitoringTaskId;
      setLiveEvents([]);
      seenEventKeysRef.current.clear();
    }
    setSseConnected(false);

    const makeEventKey = (ev: TaskEventVO): string =>
      typeof ev.seq === 'number' && ev.seq > 0
        ? `seq:${ev.seq}`
        : `k:${ev.timestamp}|${ev.type}|${ev.slot_id ?? ''}|${ev.tool_name ?? ''}|${ev.summary ?? ''}`;

    const appendEvent = (ev: TaskEventVO) => {
      if (ev.type === 'delta' || ev.type === 'usage') {
        return;
      }
      const key = makeEventKey(ev);
      if (seenEventKeysRef.current.has(key)) {
        return;
      }
      seenEventKeysRef.current.add(key);
      setLiveEvents((prev) => [...prev.slice(-99), ev]);
    };

    const connect = () => {
      if (disposed || ctrl.signal.aborted) return;
      activeSseRef.current = true;
      setSseConnected(true);
      let sawTaskTerminal = false;
      void streamTaskEvents({
        taskId: monitoringTaskId,
        signal: ctrl.signal,
        onSnapshot: (snap) => {
          setTaskDetail(snap);
          if (!isTaskMonitoringActive(snap)) {
            isTerminalRef.current = true;
            sawTaskTerminal = true;
          } else {
            isTerminalRef.current = false;
            sawTaskTerminal = false;
          }
        },
        onEvent: (ev) => {
          appendEvent(ev);
          if (
            ev.type === 'slot_done' ||
            ev.type === 'slot_failed' ||
            ev.type === 'succeeded' ||
            ev.type === 'failed' ||
            ev.type === 'interrupted'
          ) {
            if (ev.type === 'succeeded' || ev.type === 'failed' || ev.type === 'interrupted') {
              sawTaskTerminal = true;
              isTerminalRef.current = true;
            }
            void getTaskDetail(monitoringTaskId)
              .then((fresh) => {
                setTaskDetail(fresh);
                isTerminalRef.current = !isTaskMonitoringActive(fresh);
              })
              .catch(() => {});
          }
        },
      })
        .catch(() => {
          // SSE 异常断开时由定时轮询兜底并在非终态下自动重连
        })
        .finally(() => {
          activeSseRef.current = false;
          if (disposed || ctrl.signal.aborted) return;
          setSseConnected(false);
          if (!sawTaskTerminal && !isTerminalRef.current) {
            reconnectTimer = window.setTimeout(() => {
              connect();
            }, 2000);
          }
        });
    };

    connect();

    return () => {
      disposed = true;
      activeSseRef.current = false;
      if (reconnectTimer !== null) {
        window.clearTimeout(reconnectTimer);
      }
      ctrl.abort();
      setSseConnected(false);
    };
  }, [open, monitoringTaskId, sseEpoch]);

  // 单仓活动分支状态（允许在配置态内直接切换，切换后立即更新后续提交入参）
  const [activeBranch, setActiveBranch] = useState<string>(scope?.branch || 'master');
  const [activeDefaultBranch, setActiveDefaultBranch] = useState<string | undefined>(scope?.defaultBranch);
  const [activeIsOverridden, setActiveIsOverridden] = useState<boolean>(Boolean(scope?.isBranchOverridden));
  const [branchRescanHint, setBranchRescanHint] = useState<boolean>(false);

  // 批量模式状态（F-31）
  const [repoModules, setRepoModules] = useState<RepoModuleVO[]>([]);
  const [loadingModules, setLoadingModules] = useState<boolean>(false);
  const [scanningModules, setScanningModules] = useState<boolean>(false);
  const [allModules, setAllModules] = useState<boolean>(true);
  const [selectedModules, setSelectedModules] = useState<string[]>([]);
  const [includeRepoScope, setIncludeRepoScope] = useState<boolean>(true);

  // ADR-10：生效架构参考文档预览与当次勾选排除
  const [effectiveRefDocs, setEffectiveRefDocs] = useState<EffectiveRefDocVO[]>([]);
  const [loadingRefDocs, setLoadingRefDocs] = useState<boolean>(false);
  const [checkedRefDocIds, setCheckedRefDocIds] = useState<Set<number>>(new Set());
  const [refDocsRollup, setRefDocsRollup] = useState<boolean>(false);

  // OpenCode 实时模型目录与当次可选覆盖
  const [modelCatalog, setModelCatalog] = useState<OpenCodeModelCatalogVO | null>(null);
  const [selectedModel, setSelectedModel] = useState<string>('');

  // ADR-16 Wave 1 & Wave 2：顶层双模式切换、三步引导共创向导、草稿恢复与快捷轨写作说明
  const [interactionMode, setInteractionMode] = useState<InteractionMode>('direct');
  const [briefExpanded, setBriefExpanded] = useState<boolean>(false);
  const [briefGoal, setBriefGoal] = useState<string>('');
  const [briefConstraints, setBriefConstraints] = useState<string>('');
  const [briefNonGoals, setBriefNonGoals] = useState<string>('');
  const [briefFocusHintsRaw, setBriefFocusHintsRaw] = useState<string>('');
  const [intentKind, setIntentKind] = useState<IntentKind>('reverse_focus');

  // Wave 2 引导共创会话状态
  const [activeDraftSession, setActiveDraftSession] = useState<PreGenSessionVO | null>(null);
  const [discardingDraft, setDiscardingDraft] = useState<boolean>(false);
  const [preGenSession, setPreGenSession] = useState<PreGenSessionVO | null>(null);
  const [preGenStep, setPreGenStep] = useState<PreGenWizardStep>(1);
  const [preGenStreaming, setPreGenStreaming] = useState<boolean>(false);
  const [preGenStage, setPreGenStage] = useState<string>('');
  const [preGenTraces, setPreGenTraces] = useState<PreGenToolTraceItem[]>([]);
  const [preGenAnswerMap, setPreGenAnswerMap] = useState<Record<string, PreGenAnswer>>({});
  const [preGenFollowUpHint, setPreGenFollowUpHint] = useState<string>('');
  const [preGenBlueprint, setPreGenBlueprint] = useState<FrozenBlueprint | null>(null);
  const [preGenConfirming, setPreGenConfirming] = useState<boolean>(false);
  const preGenAbortRef = useRef<AbortController | null>(null);
  const preGenPatchTimerRef = useRef<number | null>(null);

  const notifiedReadyRef = useRef<number | null>(null);
  const notifiedReadyIdsRef = useRef<Set<number>>(new Set());

  const scopeRepoId = scope?.repoId ?? 0;
  const scopeBranch = scope?.branch || 'master';
  const scopeDefaultBranch = scope?.defaultBranch;
  const scopeIsBranchOverridden = Boolean(scope?.isBranchOverridden);

  useEffect(() => {
    if (!open || !scopeRepoId) return;
    setActiveBranch(scopeBranch);
    setActiveDefaultBranch(scopeDefaultBranch);
    setActiveIsOverridden(scopeIsBranchOverridden);
  }, [open, scopeRepoId, scopeBranch, scopeDefaultBranch, scopeIsBranchOverridden]);

  useEffect(() => {
    if (!open) {
      setBranchRescanHint(false);
    }
  }, [open, scopeRepoId]);

  // 批量模式打开时加载活跃子模块清单（支持预选特定目录）
  useEffect(() => {
    if (!open || !batchMode || !scopeRepoId || initialTaskId) return;
    let active = true;
    const presetList = initialSelectedModules ? [...initialSelectedModules] : [];
    const hasPreset = presetList.length > 0;
    setLoadingModules(true);
    setAllModules(!hasPreset);
    setIncludeRepoScope(true);
    setSelectedModules(hasPreset ? presetList : []);
    void listRepoModules(scopeRepoId)
      .then((res) => {
        if (!active) return;
        const actives = (res.modules || []).filter((m) => m.status === 'active');
        setRepoModules(actives);
        if (hasPreset) {
          const activeSet = new Set(actives.map((m) => m.subdirectory));
          setSelectedModules(
            activeSet.size > 0 ? presetList.filter((sub) => activeSet.has(sub)) : presetList,
          );
        } else {
          setSelectedModules(actives.map((m) => m.subdirectory));
        }
      })
      .catch(() => {
        if (active) setRepoModules([]);
      })
      .finally(() => {
        if (active) setLoadingModules(false);
      });
    return () => {
      active = false;
    };
  }, [open, batchMode, scopeRepoId, initialTaskId, initialSelectedModules]);

  // 打开弹窗时初始化选中状态、双引擎探测或加载既有任务
  useEffect(() => {
    if (!open) return;
    setPollError('');
    setMode(initialMode);
    setSplitTasks([]);
    setDrilldownTaskId(null);
    notifiedReadyIdsRef.current.clear();
    notifiedReadyRef.current = null;

    if (initialTaskId && initialTaskId > 0) {
      setTaskDetail(null);
      void getTaskDetail(initialTaskId)
        .then((detail) => setTaskDetail(detail))
        .catch((err: unknown) => {
          setPollError(formatApiError(err, '加载任务状态失败').message);
        });
      return;
    }

    setTaskDetail(null);
    setSelectedModel('');
    setBriefExpanded(false);
    setBriefGoal('');
    setBriefConstraints('');
    setBriefNonGoals('');
    setBriefFocusHintsRaw('');
    setPreGenSession(null);
    setActiveDraftSession(null);
    setPreGenStep(1);
    setPreGenStreaming(false);
    setPreGenStage('');
    setPreGenTraces([]);
    setPreGenAnswerMap({});
    setPreGenFollowUpHint('');
    setPreGenBlueprint(null);
    const initialSel = resolveInitialModalDocTypeSelection(activeDocTypes, {
      batchMode,
      initialDocTypeSlugs,
    });
    setSelectedSlugs(initialSel.slugs);
    setInteractionMode(initialSel.interactionMode);
    setIntentKind(initialSel.intentKind);
  }, [open, batchMode, initialTaskId, initialDocTypeSlugs, initialMode, activeDocTypes]);

  // 关闭弹窗时立即中止进行中的预分析/汇总 SSE 与防抖定时器
  useEffect(() => {
    if (open) return;
    preGenAbortRef.current?.abort();
    preGenAbortRef.current = null;
    if (preGenPatchTimerRef.current !== null) {
      window.clearTimeout(preGenPatchTimerRef.current);
      preGenPatchTimerRef.current = null;
    }
  }, [open]);

  // ADR-16 OQ-4：非批量打开弹窗或切换分支时精确查询本人未完成引导共创草稿
  useEffect(() => {
    if (!open || batchMode || initialTaskId || !scopeRepoId) {
      return;
    }
    let active = true;
    const exactDocType =
      initialDocTypeSlugs && initialDocTypeSlugs.length === 1 ? initialDocTypeSlugs[0] : undefined;
    void getActivePreGenSession({
      repo_id: scopeRepoId,
      subdirectory: scope?.subdirectory ?? '',
      ref_name: activeBranch || scopeBranch,
      doc_type_slug: exactDocType,
    })
      .then((draft) => {
        if (active) setActiveDraftSession(draft);
      })
      .catch(() => {
        if (active) setActiveDraftSession(null);
      });
    return () => {
      active = false;
    };
  }, [open, batchMode, initialTaskId, scopeRepoId, scope?.subdirectory, activeBranch, scopeBranch, initialDocTypeSlugs]);

  // 引导模式下已有草稿会话时，修改想法或回答按 800ms 防抖静默暂存（PATCH 免写审计）
  const schedulePreGenDraftPatch = useCallback(
    (sessionId: number, patchFn: () => Promise<void>) => {
      if (!sessionId) return;
      if (preGenPatchTimerRef.current !== null) {
        window.clearTimeout(preGenPatchTimerRef.current);
      }
      preGenPatchTimerRef.current = window.setTimeout(() => {
        preGenPatchTimerRef.current = null;
        void patchFn().catch(() => {
          // 防抖暂存失败不打断输入体验
        });
      }, 800);
    },
    [],
  );

  const scopeSubdir = scope?.subdirectory ?? '';
  const scopeArchElementId = scope?.archElementId;
  const singleDocTypeFilter = selectedSlugs.length === 1 ? selectedSlugs[0] : undefined;

  useEffect(() => {
    if (!open || initialTaskId || !scopeRepoId) {
      return;
    }
    let active = true;
    setLoadingRefDocs(true);
    void getOpenCodeModels()
      .then((catalog) => {
        if (active) setModelCatalog(catalog);
      })
      .catch(() => {
        if (active) setModelCatalog(null);
      });
    void getEffectiveRefDocs({
      arch_element_id: scopeArchElementId,
      repo_id: scopeRepoId,
      subdirectory: scopeSubdir,
      doc_type_slug: singleDocTypeFilter,
    })
      .then((res) => {
        if (!active) return;
        const list = res.items ?? [];
        setEffectiveRefDocs(list);
        setRefDocsRollup(Boolean(res.is_whole_repo_rollup));
        setCheckedRefDocIds(new Set(list.map((d) => d.doc_id)));
      })
      .catch(() => {
        if (!active) return;
        setEffectiveRefDocs([]);
        setRefDocsRollup(false);
        setCheckedRefDocIds(new Set());
      })
      .finally(() => {
        if (active) setLoadingRefDocs(false);
      });
    return () => {
      active = false;
    };
  }, [open, initialTaskId, scopeRepoId, scopeSubdir, scopeArchElementId, singleDocTypeFilter]);

  // 轮询任务详情（支持单任务与多文档拆单增量局部轮询）
  const isSplitMonitor = splitTasks.length > 1 && drilldownTaskId === null;
  const splitSummary = useMemo(() => summarizeSplitTasks(splitTasks), [splitTasks]);
  const activeTaskId = taskDetail?.id ?? drilldownTaskId ?? initialTaskId ?? null;
  const isTerminal = taskDetail ? TERMINAL_STATUSES.has(taskDetail.status) : false;

  const refreshTask = useCallback(
    async (taskId: number) => {
      try {
        const latest = await getTaskDetail(taskId);
        setTaskDetail(latest);
        setSplitTasks((prev) =>
          prev.length > 0 ? prev.map((t) => (t.id === latest.id ? latest : t)) : prev,
        );
        setPollError('');
        if (latest.status === 'ready' && !hasActiveSlotTasks(latest) && notifiedReadyRef.current !== latest.id) {
          notifiedReadyRef.current = latest.id;
          notifiedReadyIdsRef.current.add(latest.id);
          onTaskCompleted?.();
        }
      } catch (err: unknown) {
        setPollError(formatApiError(err, '轮询任务状态失败').message);
      }
    },
    [onTaskCompleted],
  );

  useEffect(() => {
    if (!open || isSplitMonitor || !activeTaskId || !isMonitoringActive) return;
    const timer = window.setInterval(() => {
      void refreshTask(activeTaskId);
    }, 1500);
    return () => window.clearInterval(timer);
  }, [open, isSplitMonitor, activeTaskId, isMonitoringActive, refreshTask]);

  useEffect(() => {
    if (!open || !isSplitMonitor || splitSummary.activeCount === 0) return;
    const timer = window.setInterval(() => {
      const pendingIds = getNonTerminalTaskIds(splitTasks);
      if (pendingIds.length === 0) return;
      void Promise.allSettled(pendingIds.map((id) => getTaskDetail(id))).then((results) => {
        const updatedMap = new Map<number, GenTaskDetailVO>();
        results.forEach((result) => {
          if (result.status === 'fulfilled' && result.value) {
            updatedMap.set(result.value.id, result.value);
            if (result.value.status === 'ready' && !notifiedReadyIdsRef.current.has(result.value.id)) {
              notifiedReadyIdsRef.current.add(result.value.id);
              onTaskCompleted?.();
            }
          }
        });
        if (updatedMap.size > 0) {
          setSplitTasks((prev) => prev.map((item) => updatedMap.get(item.id) ?? item));
          setPollError('');
        }
      });
    }, 1500);
    return () => window.clearInterval(timer);
  }, [open, isSplitMonitor, splitSummary.activeCount, splitTasks, onTaskCompleted]);

  const toggleSlug = (slug: string) => {
    setSelectedSlugs((prev) => {
      const next = prev.includes(slug) ? prev.filter((item) => item !== slug) : [...prev, slug];
      if (!batchMode) {
        if (next.length === 1) {
          const dt = activeDocTypes.find((d) => d.slug === next[0]);
          if (dt?.default_intent_kind === 'feature_design') {
            setIntentKind('feature_design');
          } else {
            setIntentKind('reverse_focus');
          }
          if (!prev.includes(slug) && dt?.default_interaction_mode === 'guided') {
            setInteractionMode('guided');
          }
        } else if (next.length > 1) {
          setIntentKind('reverse_focus');
        }
      }
      return next;
    });
  };

  const toggleModuleSubdir = (subdir: string) => {
    setSelectedModules((prev) =>
      prev.includes(subdir) ? prev.filter((item) => item !== subdir) : [...prev, subdir],
    );
  };

  const handleScanModulesInBatch = async () => {
    if (!scope) return;
    setScanningModules(true);
    try {
      const res = await refreshRepoModules(scope.repoId);
      const actives = (res.modules || []).filter((m) => m.status === 'active');
      setRepoModules(actives);
      setSelectedModules(actives.map((m) => m.subdirectory));
      if (actives.length > 0) {
        setAllModules(false);
        showToast(
          `已完成静态扫描（${shortSha(res.commit_sha)}），发现 ${actives.length} 个一级目录模块，可自由勾选生成`,
          'success',
        );
      } else {
        showToast(
          `已完成静态扫描（${shortSha(res.commit_sha)}），未发现独立一级业务子目录，可直接勾选整仓总览生成`,
          'info',
        );
      }
      setBranchRescanHint(false);
      onModulesRefreshed?.();
    } catch (err: unknown) {
      showToast(formatApiError(err, '扫描仓库一级目录失败').message, 'error');
    } finally {
      setScanningModules(false);
    }
  };

  const focusHintsParsed = useMemo(() => parseFocusHintsInput(briefFocusHintsRaw), [briefFocusHintsRaw]);
  const focusHintsError = useMemo(
    () => validateFocusHintsClient(focusHintsParsed),
    [focusHintsParsed],
  );
  const guidedDocTypeSlug = selectedSlugs[0] || activeDocTypes[0]?.slug || '';
  const isGuidedConfig = !batchMode && interactionMode === 'guided' && !isSplitMonitor && !taskDetail && !initialTaskId;

  const handleModeChange = (next: InteractionMode) => {
    if (batchMode) {
      setInteractionMode('direct');
      return;
    }
    setInteractionMode(next);
    if (next === 'guided' && selectedSlugs.length > 1) {
      setSelectedSlugs([selectedSlugs[0]]);
    }
  };

  const applyPreGenSessionToState = useCallback((sess: PreGenSessionVO) => {
    setPreGenSession(sess);
    setActiveDraftSession(sess.status === 'confirmed' || sess.status === 'canceled' ? null : sess);
    setSelectedSlugs([sess.doc_type_slug]);
    setMode(sess.mode);
    setIntentKind(sess.intent_kind);
    setSelectedModel(sess.model_override || '');
    setBriefGoal(sess.user_brief?.goal || '');
    setBriefConstraints(sess.user_brief?.constraints || '');
    setBriefNonGoals(sess.user_brief?.non_goals || '');
    setBriefFocusHintsRaw((sess.user_brief?.focus_hints ?? []).join(', '));
    setPreGenAnswerMap(buildInitialAnswerMap(sess.rounds ?? []));
    setPreGenBlueprint(sess.frozen_blueprint ?? null);
    setPreGenStep(derivePreGenStep(sess.status));
  }, []);

  const handleResumeDraft = () => {
    if (!activeDraftSession) return;
    setInteractionMode('guided');
    applyPreGenSessionToState(activeDraftSession);
  };

  const handleDiscardDraft = async () => {
    if (!activeDraftSession) return;
    setDiscardingDraft(true);
    try {
      await cancelPreGenSession(activeDraftSession.id);
      if (preGenSession?.id === activeDraftSession.id) {
        setPreGenSession(null);
        setPreGenStep(1);
      }
      setActiveDraftSession(null);
      showToast('已丢弃未完成的引导共创草稿', 'info');
    } catch (err: unknown) {
      showToast(formatApiError(err, '丢弃草稿失败').message, 'error');
    } finally {
      setDiscardingDraft(false);
    }
  };

  const handleAbortPreGenStream = () => {
    preGenAbortRef.current?.abort();
    preGenAbortRef.current = null;
    setPreGenStreaming(false);
  };

  const handleStartPreGenAnalyze = async (isFollowUp = false) => {
    if (!scope || !guidedDocTypeSlug) {
      showToast('请先选择 1 个文档类型', 'warning');
      return;
    }
    if (briefGoal.trim().length < 10) {
      showToast('核心目标至少需要填写 10 个字', 'warning');
      return;
    }
    if (focusHintsError) {
      showToast(focusHintsError, 'warning');
      return;
    }

    const excludeRefDocIds = buildExcludedRefDocIds(effectiveRefDocs, checkedRefDocIds);
    const briefPayload: UserBriefPayload = {
      goal: briefGoal.trim(),
      constraints: briefConstraints.trim() || undefined,
      non_goals: briefNonGoals.trim() || undefined,
      focus_hints: focusHintsParsed.length > 0 ? focusHintsParsed : undefined,
    };

    setPreGenStreaming(true);
    setPreGenStage('preparing_workspace');
    if (!isFollowUp) {
      setPreGenTraces([]);
    }
    setPreGenStep(2);

    const ctrl = new AbortController();
    preGenAbortRef.current = ctrl;

    try {
      let targetSession = preGenSession;
      // 非追问场景（首轮启动、从 Step 2 返回修改想法后重跑、或基线漂移点击「重新分析」）若原会话已有轮次或漂移，
      // 必须归档旧草稿并新建干净会话重新执行第 1 轮，避免命中 max_rounds 上限或把新分析混入旧基线轮次。
      if (
        !targetSession ||
        targetSession.doc_type_slug !== guidedDocTypeSlug ||
        targetSession.ref_name !== activeBranch ||
        targetSession.status === 'confirmed' ||
        targetSession.status === 'canceled' ||
        targetSession.status === 'expired' ||
        (!isFollowUp && (targetSession.round_count > 0 || Boolean(targetSession.context_drift)))
      ) {
        if (
          targetSession &&
          targetSession.status !== 'confirmed' &&
          targetSession.status !== 'canceled' &&
          targetSession.status !== 'expired'
        ) {
          await cancelPreGenSession(targetSession.id).catch(() => undefined);
        }
        targetSession = await createPreGenSession({
          repo_id: scope.repoId,
          subdirectory: scope.subdirectory,
          ref_name: activeBranch,
          doc_type_slug: guidedDocTypeSlug,
          arch_element_id: scope.archElementId,
          mode,
          intent_kind: intentKind,
          model: selectedModel || undefined,
          exclude_ref_doc_ids: excludeRefDocIds,
          user_brief: briefPayload,
        });
        setPreGenSession(targetSession);
        setPreGenAnswerMap({});
        setPreGenBlueprint(null);
      }

      const priorAnswers = isFollowUp
        ? serializeAnswerMap(targetSession.rounds ?? [], preGenAnswerMap)
        : undefined;

      await streamAnalyzePreGenSession(
        targetSession.id,
        {
          user_brief: briefPayload,
          intent_kind: intentKind,
          mode,
          model: selectedModel || undefined,
          exclude_ref_doc_ids: excludeRefDocIds,
          prior_answers: priorAnswers,
          follow_up_hint: isFollowUp ? preGenFollowUpHint.trim() || undefined : undefined,
        },
        {
          onStage: (st) => setPreGenStage(st),
          onToolCall: (item) => setPreGenTraces((prev) => [...prev.slice(-49), item]),
          onResult: (updated) => {
            applyPreGenSessionToState(updated);
            setPreGenFollowUpHint('');
          },
          onError: (_code, msg) => {
            showToast(msg, 'error');
            if (!isFollowUp && (!targetSession?.rounds || targetSession.rounds.length === 0)) {
              setPreGenStep(1);
            }
          },
        },
        ctrl.signal,
      );
    } catch (err: unknown) {
      if ((err as { name?: string })?.name === 'AbortError') {
        showToast('已中断预分析探索', 'info');
        if (!isFollowUp && (!preGenSession?.rounds || preGenSession.rounds.length === 0)) {
          setPreGenStep(1);
        }
      } else {
        const formatted = formatApiError(err, '预分析执行失败');
        showToast(`${formatted.title}：${formatted.message}`, 'error');
        if (!isFollowUp && (!preGenSession?.rounds || preGenSession.rounds.length === 0)) {
          setPreGenStep(1);
        }
      }
    } finally {
      preGenAbortRef.current = null;
      setPreGenStreaming(false);
    }
  };

  const handleSynthesizeBlueprint = async () => {
    if (!preGenSession) return;
    const answers = serializeAnswerMap(preGenSession.rounds ?? [], preGenAnswerMap);

    setPreGenStreaming(true);
    setPreGenStage('synthesizing_blueprint');
    setPreGenStep(3);

    const ctrl = new AbortController();
    preGenAbortRef.current = ctrl;

    try {
      await streamSynthesizePreGenSession(
        preGenSession.id,
        { answers },
        {
          onStage: (st) => setPreGenStage(st),
          onToolCall: (item) => setPreGenTraces((prev) => [...prev.slice(-49), item]),
          onResult: (updated) => {
            applyPreGenSessionToState(updated);
          },
          onError: (_code, msg) => {
            showToast(msg, 'error');
            setPreGenStep(2);
          },
        },
        ctrl.signal,
      );
    } catch (err: unknown) {
      if ((err as { name?: string })?.name === 'AbortError') {
        showToast('已中断蓝图汇总，问答内容已保留', 'info');
        setPreGenStep(2);
      } else {
        const formatted = formatApiError(err, '整理写作蓝图失败');
        showToast(`${formatted.title}：${formatted.message}`, 'error');
        setPreGenStep(2);
      }
    } finally {
      preGenAbortRef.current = null;
      setPreGenStreaming(false);
    }
  };

  const handleConfirmBlueprint = async () => {
    if (!preGenSession || !preGenBlueprint) return;
    setPreGenConfirming(true);
    try {
      const res = await confirmPreGenSession(preGenSession.id, {
        frozen_blueprint: preGenBlueprint,
        mode,
        model: selectedModel || undefined,
      });
      setPreGenSession(res.session);
      setActiveDraftSession(null);
      setSplitTasks([]);
      setDrilldownTaskId(null);
      setTaskDetail(res.task);
      notifiedReadyRef.current = null;
      showToast(`蓝图已冻结，已创建文档生成任务 #${res.task.id}`, 'success');
    } catch (err: unknown) {
      const formatted = formatApiError(err, '确认蓝图并创建任务失败');
      showToast(`${formatted.title}：${formatted.message}`, 'error');
    } finally {
      setPreGenConfirming(false);
    }
  };

  const handleSkipQAAndGenerateDirectly = async () => {
    if (!scope || !guidedDocTypeSlug) return;
    if (focusHintsError) {
      showToast(focusHintsError, 'warning');
      return;
    }
    setSubmitting(true);
    try {
      if (preGenSession && preGenSession.status !== 'confirmed' && preGenSession.status !== 'canceled') {
        await cancelPreGenSession(preGenSession.id).catch(() => undefined);
      }
      const excludeRefDocIds = buildExcludedRefDocIds(effectiveRefDocs, checkedRefDocIds);
      const userBriefPayload: UserBriefPayload | undefined =
        briefGoal.trim() || briefConstraints.trim() || briefNonGoals.trim() || focusHintsParsed.length > 0
          ? {
              goal: briefGoal.trim() || undefined,
              constraints: briefConstraints.trim() || undefined,
              non_goals: briefNonGoals.trim() || undefined,
              focus_hints: focusHintsParsed.length > 0 ? focusHintsParsed : undefined,
            }
          : undefined;
      const submitResp = await triggerGenerateTask({
        repo_id: scope.repoId,
        subdirectory: scope.subdirectory,
        ref_name: activeBranch,
        doc_types: [guidedDocTypeSlug],
        mode,
        model: selectedModel || undefined,
        arch_element_id: scope.archElementId,
        exclude_ref_doc_ids: excludeRefDocIds.length > 0 ? excludeRefDocIds : undefined,
        user_brief: userBriefPayload,
        intent_kind: intentKind,
      });
      const tasks = normalizeSubmittedTasks(submitResp);
      setPreGenSession(null);
      setActiveDraftSession(null);
      setSplitTasks([]);
      setDrilldownTaskId(null);
      setTaskDetail(tasks[0]);
      notifiedReadyRef.current = null;
      showToast(`已跳过问答并提交生成任务 #${tasks[0].id}`, 'success');
    } catch (err: unknown) {
      const formatted = formatApiError(err, '直接提交生成任务失败');
      showToast(`${formatted.title}：${formatted.message}`, 'error');
    } finally {
      setSubmitting(false);
    }
  };

  const handleSubmitGenerate = async () => {
    if (!scope) return;
    if (selectedSlugs.length === 0) {
      showToast('请至少选择 1 个文档类型', 'warning');
      return;
    }

    if (batchMode && !allModules && selectedModules.length === 0 && !includeRepoScope) {
      showToast('请至少选择 1 个子模块或勾选整仓总览文档', 'warning');
      return;
    }

    setSubmitting(true);
    setPollError('');
    try {
      const excludeRefDocIds = buildExcludedRefDocIds(effectiveRefDocs, checkedRefDocIds);
      const trimmedGoal = briefGoal.trim();
      const trimmedConstraints = briefConstraints.trim();
      const trimmedNonGoals = briefNonGoals.trim();
      const userBriefPayload: UserBriefPayload | undefined =
        trimmedGoal || trimmedConstraints || trimmedNonGoals
          ? {
              goal: trimmedGoal || undefined,
              constraints: trimmedConstraints || undefined,
              non_goals: trimmedNonGoals || undefined,
            }
          : undefined;
      if (batchMode) {
        const created = await triggerBatchGenerateTask({
          repo_id: scope.repoId,
          ref_name: activeBranch,
          all_modules: allModules,
          subdirectories: allModules ? undefined : selectedModules,
          include_repo_scope: includeRepoScope,
          doc_types: selectedSlugs,
          mode,
          model: selectedModel || undefined,
          exclude_ref_doc_ids: excludeRefDocIds.length > 0 ? excludeRefDocIds : undefined,
          user_brief: userBriefPayload,
        });
        notifiedReadyRef.current = null;
        setSplitTasks([]);
        setDrilldownTaskId(null);
        setTaskDetail(created);
        showToast(`已提交批量文档生成编排任务 #${created.id}`, 'success');
      } else {
        const submitResp = await triggerGenerateTask({
          repo_id: scope.repoId,
          subdirectory: scope.subdirectory,
          ref_name: activeBranch,
          doc_types: selectedSlugs,
          mode,
          model: selectedModel || undefined,
          arch_element_id: scope.archElementId,
          exclude_ref_doc_ids: excludeRefDocIds.length > 0 ? excludeRefDocIds : undefined,
          user_brief: userBriefPayload,
          intent_kind: selectedSlugs.length === 1 ? intentKind : undefined,
        });
        const tasks = normalizeSubmittedTasks(submitResp);
        notifiedReadyRef.current = null;
        notifiedReadyIdsRef.current.clear();
        if (tasks.length > 1) {
          setSplitTasks(tasks);
          setDrilldownTaskId(null);
          setTaskDetail(null);
          showToast(`已创建 ${tasks.length} 个独立文档生成任务`, 'success');
        } else {
          setSplitTasks([]);
          setDrilldownTaskId(null);
          setTaskDetail(tasks[0]);
          showToast(`已提交文档反推任务 #${tasks[0].id}`, 'success');
        }
      }
    } catch (err: unknown) {
      const formatted = formatApiError(err, '提交生成任务失败');
      showToast(`${formatted.title}：${formatted.message}`, 'error');
    } finally {
      setSubmitting(false);
    }
  };

  const handleDrilldownSplitTask = (taskId: number) => {
    const cached = splitTasks.find((item) => item.id === taskId) ?? null;
    setDrilldownTaskId(taskId);
    setTaskDetail(cached);
    void refreshTask(taskId);
  };

  const handleCancelSplitRow = async (taskId: number) => {
    const ok = await confirm({
      title: '确认取消生成任务',
      content: `即将取消子文档任务 #${taskId}，系统将立即中断当前模型调用，是否继续？`,
      confirmText: '确认取消',
      cancelText: '继续运行',
      type: 'warning',
    });
    if (!ok) return;
    try {
      await cancelTask(taskId);
      showToast(`任务 #${taskId} 已取消`, 'info');
      const latest = await getTaskDetail(taskId);
      setSplitTasks((prev) => prev.map((item) => (item.id === taskId ? latest : item)));
      onTaskCompleted?.();
    } catch (err: unknown) {
      showToast(formatApiError(err, '取消任务失败').message, 'error');
    }
  };

  const handleCancelTask = async () => {
    if (!taskDetail) return;
    const ok = await confirm({
      title: '确认取消生成任务',
      content: `即将取消任务 #${taskDetail.id}，系统将立即中断 LLM 请求与底层 Git 进程，是否继续？`,
      confirmText: '确认取消',
      cancelText: '继续运行',
      type: 'warning',
    });
    if (!ok) return;

    setCanceling(true);
    try {
      await cancelTask(taskDetail.id);
      showToast(`任务 #${taskDetail.id} 已取消`, 'info');
      await refreshTask(taskDetail.id);
      onTaskCompleted?.();
    } catch (err: unknown) {
      showToast(formatApiError(err, '取消任务失败').message, 'error');
    } finally {
      setCanceling(false);
    }
  };

  const handleRetrySlot = async (slot: GenSlotTaskVO) => {
    if (!taskDetail) return;
    setRetryingSlotId(slot.id);
    try {
      await retrySlotTask(taskDetail.id, slot.id);
      showToast(`已发起槽位「${slot.slot_id}」独立重试`, 'success');
      notifiedReadyRef.current = null;
      isTerminalRef.current = false;
      await refreshTask(taskDetail.id);
      setSseEpoch((prev) => prev + 1);
    } catch (err: unknown) {
      showToast(formatApiError(err, '触发单槽位重试失败').message, 'error');
    } finally {
      setRetryingSlotId(null);
    }
  };

  const handleRetryTaskAction = async (
    target: GenTaskDetailVO,
    options?: { replaceInSplitList?: boolean },
  ) => {
    const meta = getTaskRetryActionMeta(target, scope?.canWrite);
    if (!meta.canRetry) return;
    const ok = await confirm({
      title: meta.confirmTitle,
      content: meta.confirmContent,
      confirmText: meta.confirmText,
      cancelText: '取消',
      type: 'info',
    });
    if (!ok) return;

    setRetryingTaskId(target.id);
    setPollError('');
    try {
      const created = await retryTask(target.id, meta.payload);
      const newTask = normalizeSubmittedTasks(created)[0] ?? created;
      showToast(
        `已提交${meta.isFailureRetry ? '重试' : '重新生成'}任务 #${newTask.id}`,
        'success',
      );
      notifiedReadyRef.current = null;
      notifiedReadyIdsRef.current.delete(newTask.id);
      if (options?.replaceInSplitList) {
        setSplitTasks((prev) => prev.map((item) => (item.id === target.id ? newTask : item)));
      } else {
        setSplitTasks([]);
        setDrilldownTaskId(null);
        setTaskDetail(newTask);
      }
      onTaskCompleted?.();
    } catch (err: unknown) {
      const formatted = formatApiError(err, `发起${meta.label}失败`);
      showToast(`${formatted.title}：${formatted.message}`, 'error');
    } finally {
      setRetryingTaskId(null);
    }
  };

  const taskRetryMeta = useMemo(
    () => (taskDetail ? getTaskRetryActionMeta(taskDetail, scope?.canWrite) : null),
    [taskDetail, scope?.canWrite],
  );

  const firstGeneratedDocId = useMemo(() => {
    if (!taskDetail?.slot_tasks) return undefined;
    const found = taskDetail.slot_tasks.find((s) => typeof s.document_id === 'number' && s.document_id > 0);
    return found?.document_id ?? undefined;
  }, [taskDetail]);

  const failedSlots = useMemo(
    () => (taskDetail?.slot_tasks ?? []).filter((s) => s.status === 'failed'),
    [taskDetail?.slot_tasks],
  );

  const progressPct = Math.max(0, Math.min(100, taskDetail?.progress_percent ?? 0));
  const currentStageIdx = taskDetail ? stageIndex(taskDetail.status) : 0;
  const taskErrorDisplay = taskDetail?.status === 'failed'
    ? formatTaskErrorCode(taskDetail.error_code, taskDetail.error_message)
    : null;

  return (
    <Modal
      open={open}
      onClose={onClose}
      title={
        isSplitMonitor
          ? `多文档独立反推监控 · ${splitTasks.length} 篇`
          : taskDetail
            ? `${isBatchTaskKind(taskDetail.task_kind) ? '批量任务监控' : '生成任务监控'} · #${taskDetail.id}`
            : batchMode
              ? '批量生成多模块 + 整仓分层文档'
              : '代码文档生成与设计起草'
      }
      subtitle={
        scope
          ? `${scope.repoName}${scope.subdirectory ? ` / ${scope.subdirectory}` : ' (整仓)'} · 分支 ${activeBranch}`
          : undefined
      }
      width={isGuidedConfig ? 'xl' : 'lg'}
      destroyOnClose
      footer={
        <div className="code-archdoc-modal-footer">
          {!isSplitMonitor && taskDetail && !isTerminal && scope?.canWrite && (
            <button
              type="button"
              className="btn btn-danger btn-small"
              onClick={() => void handleCancelTask()}
              disabled={canceling}
            >
              <Square size={14} />
              <span>{canceling ? '取消中...' : '取消任务'}</span>
            </button>
          )}

          <div className="code-archdoc-modal-footer-right">
            {splitTasks.length > 1 && drilldownTaskId !== null && (
              <button
                type="button"
                className="btn btn-text btn-small"
                onClick={() => {
                  setDrilldownTaskId(null);
                  setTaskDetail(null);
                }}
              >
                <ArrowLeft size={14} />
                <span>返回多文档进度列表</span>
              </button>
            )}

            {(taskDetail || isSplitMonitor) && onOpenTaskCenter && (
              <button
                type="button"
                className="btn btn-text btn-small"
                onClick={() => {
                  onClose();
                  onOpenTaskCenter();
                }}
              >
                前往任务中心
              </button>
            )}

            {!isSplitMonitor && taskDetail?.parent_task_id && (
              <button
                type="button"
                className="btn btn-text btn-small"
                onClick={() => void refreshTask(taskDetail.parent_task_id!)}
              >
                返回批量父任务 #{taskDetail.parent_task_id}
              </button>
            )}

            <button type="button" className="btn btn-secondary" onClick={onClose}>
              {(isSplitMonitor && !splitSummary.allTerminal) || (taskDetail && !isTerminal)
                ? '后台运行并关闭'
                : '关闭'}
            </button>

            {!isSplitMonitor && !taskDetail && !initialTaskId && !isGuidedConfig && (
              <button
                type="button"
                className="btn btn-primary"
                onClick={() => void handleSubmitGenerate()}
                disabled={submitting || selectedSlugs.length === 0 || !scope?.canWrite}
              >
                {submitting ? <Loader2 size={15} className="code-archdoc-spin" /> : <Play size={15} />}
                <span>
                  {submitting ? '提交中...' : getSubmitButtonLabel(batchMode, selectedSlugs.length)}
                </span>
              </button>
            )}

            {isGuidedConfig && preGenStep === 1 && (
              <>
                <button
                  type="button"
                  className="btn btn-secondary"
                  disabled={submitting || preGenStreaming || !guidedDocTypeSlug || !scope?.canWrite}
                  onClick={() => void handleSkipQAAndGenerateDirectly()}
                >
                  跳过问答，带此说明直接生成
                </button>
                <button
                  type="button"
                  className="btn btn-primary"
                  disabled={
                    preGenStreaming ||
                    submitting ||
                    !guidedDocTypeSlug ||
                    briefGoal.trim().length < 10 ||
                    Boolean(focusHintsError) ||
                    !scope?.canWrite
                  }
                  onClick={() => void handleStartPreGenAnalyze(false)}
                >
                  {preGenStreaming ? <Loader2 size={15} className="code-archdoc-spin" /> : <Play size={15} />}
                  <span>开始代码预分析与提问 →</span>
                </button>
              </>
            )}

            {isGuidedConfig && preGenStep === 2 && (
              <>
                <button
                  type="button"
                  className="btn btn-secondary"
                  disabled={preGenStreaming}
                  onClick={() => setPreGenStep(1)}
                >
                  ← 返回修改想法
                </button>
                <button
                  type="button"
                  className="btn btn-primary"
                  disabled={
                    preGenStreaming ||
                    !preGenSession ||
                    (preGenSession.rounds?.length ?? 0) === 0 ||
                    !scope?.canWrite
                  }
                  onClick={() => void handleSynthesizeBlueprint()}
                >
                  {preGenStreaming ? <Loader2 size={15} className="code-archdoc-spin" /> : <Play size={15} />}
                  <span>整理生成写作蓝图 →</span>
                </button>
              </>
            )}

            {isGuidedConfig && preGenStep === 3 && (
              <>
                <button
                  type="button"
                  className="btn btn-secondary"
                  disabled={preGenStreaming || preGenConfirming}
                  onClick={() => setPreGenStep(2)}
                >
                  ← 返回调整问答
                </button>
                <button
                  type="button"
                  className="btn btn-primary"
                  disabled={
                    preGenStreaming ||
                    preGenConfirming ||
                    !preGenBlueprint ||
                    !preGenBlueprint.goal.trim() ||
                    !scope?.canWrite
                  }
                  onClick={() => void handleConfirmBlueprint()}
                >
                  {preGenConfirming ? (
                    <Loader2 size={15} className="code-archdoc-spin" />
                  ) : (
                    <Play size={15} />
                  )}
                  <span>{preGenConfirming ? '提交中...' : '确认蓝图并开始正式生成'}</span>
                </button>
              </>
            )}

            {!isSplitMonitor && taskDetail && taskRetryMeta?.canRetry && (
              <button
                type="button"
                className={`btn ${taskRetryMeta.buttonVariant}`}
                disabled={retryingTaskId === taskDetail.id}
                onClick={() => void handleRetryTaskAction(taskDetail)}
                title={taskRetryMeta.tooltip}
              >
                {retryingTaskId === taskDetail.id ? (
                  <Loader2 size={15} className="code-archdoc-spin" />
                ) : (
                  <RotateCcw size={15} />
                )}
                <span>{retryingTaskId === taskDetail.id ? '提交中...' : taskRetryMeta.modalLabel}</span>
              </button>
            )}

            {!isSplitMonitor && taskDetail && taskDetail.status === 'ready' && scope && onOpenStudio && (
              <button
                type="button"
                className={`btn ${
                  taskRetryMeta?.canRetry && taskRetryMeta.buttonVariant === 'btn-primary'
                    ? 'btn-secondary'
                    : 'btn-primary'
                }`}
                onClick={() => {
                  onClose();
                  onOpenStudio(scope.repoId, firstGeneratedDocId, scope.subdirectory);
                }}
              >
                <ExternalLink size={15} />
                <span>进入工作台审校</span>
              </button>
            )}
          </div>
        </div>
      }
    >
      <div className="code-archdoc-task-modal">
        {scope && (
          <div className="code-archdoc-task-scope">
            <div>
              <span className="code-archdoc-task-scope-label">代码仓</span>
              <span className="code-archdoc-task-scope-val">{scope.repoName}</span>
            </div>
            <div>
              <span className="code-archdoc-task-scope-label">范围</span>
              <span className="code-archdoc-mono">{scope.subdirectory || '整仓 (Root)'}</span>
            </div>
            <div>
              <span className="code-archdoc-task-scope-label">分支</span>
              {!taskDetail && !initialTaskId ? (
                <RepoBranchSelector
                  repoId={scope.repoId}
                  repoName={scope.repoName}
                  currentBranch={activeBranch}
                  defaultBranch={activeDefaultBranch}
                  isOverridden={activeIsOverridden}
                  canSwitch={Boolean(scope.canSwitchBranch ?? scope.canWrite)}
                  disabled={submitting}
                  size="sm"
                  onSwitched={(res) => {
                    setActiveBranch(res.current_branch);
                    setActiveDefaultBranch(res.default_branch);
                    setActiveIsOverridden(res.is_overridden);
                    if (batchMode) {
                      setBranchRescanHint(true);
                    }
                    onBranchChanged?.(res);
                  }}
                />
              ) : (
                <span className="code-archdoc-mono">
                  {taskDetail?.ref_name || activeBranch}
                </span>
              )}
            </div>
            {taskDetail?.commit_sha && (
              <div>
                <span className="code-archdoc-task-scope-label">Commit</span>
                <span className="code-archdoc-mono">{shortSha(taskDetail.commit_sha)}</span>
              </div>
            )}
          </div>
        )}

        {/* 配置态：双模式切换卡 + 直接反推 / 三步引导共创向导 */}
        {!isSplitMonitor && !taskDetail && !initialTaskId && (
          <>
            <ModeSwitchCards
              mode={interactionMode}
              batchMode={batchMode}
              onChangeMode={handleModeChange}
              activeDraft={
                activeDraftSession && activeDraftSession.id !== preGenSession?.id
                  ? buildActiveDraftSummary(activeDraftSession)
                  : null
              }
              onResumeDraft={handleResumeDraft}
              onDiscardDraft={() => void handleDiscardDraft()}
              discardingDraft={discardingDraft}
            />

            {isGuidedConfig ? (
              <div className="code-archdoc-pregen-wizard">
                <div className="code-archdoc-pregen-stepper" aria-label="引导共创三步进度">
                  {[
                    { num: 1 as const, label: '1. 明确范围与想法' },
                    { num: 2 as const, label: '2. 预分析与澄清问答' },
                    { num: 3 as const, label: '3. 确认蓝图并生成' },
                  ].map((st) => (
                    <div
                      key={st.num}
                      className={`code-archdoc-pregen-stepper-item ${
                        preGenStep === st.num
                          ? 'code-archdoc-pregen-stepper-item--active'
                          : preGenStep > st.num
                            ? 'code-archdoc-pregen-stepper-item--done'
                            : ''
                      }`}
                    >
                      <span className="code-archdoc-pregen-stepper-dot">{st.num}</span>
                      <span>{st.label}</span>
                    </div>
                  ))}
                </div>

                {preGenStep === 1 && (
                  <>
                    <div className="code-archdoc-task-mode-row">
                      <span className="text-secondary">生成策略：</span>
                      <label className="code-archdoc-radio-label">
                        <input
                          type="radio"
                          name="archdoc-pregen-mode"
                          checked={mode === 'generate'}
                          onChange={() => setMode('generate')}
                        />
                        <span>常规生成（保留人工锁定章节）</span>
                      </label>
                      <label className="code-archdoc-radio-label">
                        <input
                          type="radio"
                          name="archdoc-pregen-mode"
                          checked={mode === 'regenerate'}
                          onChange={() => setMode('regenerate')}
                        />
                        <span>重新生成（刷新全部非锁槽位）</span>
                      </label>
                    </div>

                    <div className="code-archdoc-task-mode-row">
                      <span className="text-secondary">生成模型：</span>
                      <select
                        className="code-archdoc-select"
                        aria-label="选择引导共创与生成模型"
                        value={selectedModel}
                        onChange={(e) => setSelectedModel(e.target.value)}
                      >
                        <option value="">
                          跟随默认模型
                          {modelCatalog?.effective_default
                            ? `（${modelCatalog.effective_default}）`
                            : ''}
                        </option>
                        {(modelCatalog?.models ?? []).map((m) => (
                          <option key={m.id} value={m.id}>
                            {m.id}
                            {m.name && m.name !== m.model_id ? ` — ${m.name}` : ''}
                            {m.is_default ? '（系统默认）' : ''}
                          </option>
                        ))}
                      </select>
                    </div>

                    <RefDocSelectionTree
                      docs={effectiveRefDocs}
                      checkedIds={checkedRefDocIds}
                      loading={loadingRefDocs}
                      isWholeRepoRollup={refDocsRollup}
                      onChangeCheckedIds={setCheckedRefDocIds}
                    />

                    <PreGenStepBrief
                      activeDocTypes={activeDocTypes}
                      selectedSlug={guidedDocTypeSlug}
                      onSelectSlug={(slug) => {
                        setSelectedSlugs([slug]);
                        const dt = activeDocTypes.find((d) => d.slug === slug);
                        setIntentKind(
                          dt?.default_intent_kind === 'feature_design'
                            ? 'feature_design'
                            : 'reverse_focus',
                        );
                      }}
                      intentKind={intentKind}
                      onChangeIntentKind={(nextIntent) => {
                        setIntentKind(nextIntent);
                        if (preGenSession && preGenSession.doc_type_slug === guidedDocTypeSlug) {
                          schedulePreGenDraftPatch(preGenSession.id, async () => {
                            await patchPreGenSession(preGenSession.id, {
                              intent_kind: nextIntent,
                            });
                          });
                        }
                      }}
                      goal={briefGoal}
                      constraints={briefConstraints}
                      nonGoals={briefNonGoals}
                      focusHintsRaw={briefFocusHintsRaw}
                      focusHintsError={focusHintsError}
                      onChangeGoal={(val) => {
                        setBriefGoal(val);
                        if (preGenSession && preGenSession.doc_type_slug === guidedDocTypeSlug) {
                          schedulePreGenDraftPatch(preGenSession.id, async () => {
                            await patchPreGenSession(preGenSession.id, {
                              user_brief: {
                                goal: val.trim(),
                                constraints: briefConstraints.trim() || undefined,
                                non_goals: briefNonGoals.trim() || undefined,
                                focus_hints: focusHintsParsed,
                              },
                            });
                          });
                        }
                      }}
                      onChangeConstraints={(val) => {
                        setBriefConstraints(val);
                        if (preGenSession && preGenSession.doc_type_slug === guidedDocTypeSlug) {
                          schedulePreGenDraftPatch(preGenSession.id, async () => {
                            await patchPreGenSession(preGenSession.id, {
                              user_brief: {
                                goal: briefGoal.trim(),
                                constraints: val.trim() || undefined,
                                non_goals: briefNonGoals.trim() || undefined,
                                focus_hints: focusHintsParsed,
                              },
                            });
                          });
                        }
                      }}
                      onChangeNonGoals={(val) => {
                        setBriefNonGoals(val);
                        if (preGenSession && preGenSession.doc_type_slug === guidedDocTypeSlug) {
                          schedulePreGenDraftPatch(preGenSession.id, async () => {
                            await patchPreGenSession(preGenSession.id, {
                              user_brief: {
                                goal: briefGoal.trim(),
                                constraints: briefConstraints.trim() || undefined,
                                non_goals: val.trim() || undefined,
                                focus_hints: focusHintsParsed,
                              },
                            });
                          });
                        }
                      }}
                      onChangeFocusHintsRaw={(val) => {
                        setBriefFocusHintsRaw(val);
                        const nextHints = parseFocusHintsInput(val);
                        if (
                          preGenSession &&
                          preGenSession.doc_type_slug === guidedDocTypeSlug &&
                          !validateFocusHintsClient(nextHints)
                        ) {
                          schedulePreGenDraftPatch(preGenSession.id, async () => {
                            await patchPreGenSession(preGenSession.id, {
                              user_brief: {
                                goal: briefGoal.trim(),
                                constraints: briefConstraints.trim() || undefined,
                                non_goals: briefNonGoals.trim() || undefined,
                                focus_hints: nextHints,
                              },
                            });
                          });
                        }
                      }}
                      disabled={preGenStreaming || submitting}
                    />
                  </>
                )}

                {preGenStep === 2 && (
                  <PreGenStepQA
                    session={preGenSession}
                    analyzing={preGenStreaming}
                    currentStage={preGenStage}
                    toolTraces={preGenTraces}
                    answerMap={preGenAnswerMap}
                    followUpHint={preGenFollowUpHint}
                    onChangeFollowUpHint={setPreGenFollowUpHint}
                    onChangeAnswer={(qid, ans) => {
                      setPreGenAnswerMap((prev) => {
                        const next = { ...prev, [qid]: ans };
                        if (preGenSession) {
                          const serialized = serializeAnswerMap(preGenSession.rounds ?? [], next);
                          schedulePreGenDraftPatch(preGenSession.id, async () => {
                            await patchPreGenSession(preGenSession.id, { draft_answers: serialized });
                          });
                        }
                        return next;
                      });
                    }}
                    onAdoptAllRecommended={() => {
                      if (!preGenSession) return;
                      const next = adoptAllRecommendedAnswers(preGenSession.rounds ?? [], preGenAnswerMap);
                      setPreGenAnswerMap(next);
                      const serialized = serializeAnswerMap(preGenSession.rounds ?? [], next);
                      schedulePreGenDraftPatch(preGenSession.id, async () => {
                        await patchPreGenSession(preGenSession.id, { draft_answers: serialized });
                      });
                    }}
                    onTriggerFollowUp={() => void handleStartPreGenAnalyze(true)}
                    onReanalyze={() => void handleStartPreGenAnalyze(false)}
                    onAbort={handleAbortPreGenStream}
                  />
                )}

                {preGenStep === 3 && (
                  <PreGenStepBlueprint
                    session={preGenSession}
                    synthesizing={preGenStreaming}
                    blueprint={preGenBlueprint}
                    intentKind={intentKind}
                    onChangeBlueprint={(nextBp) => {
                      setPreGenBlueprint(nextBp);
                      if (preGenSession) {
                        schedulePreGenDraftPatch(preGenSession.id, async () => {
                          await patchPreGenSession(preGenSession.id, { frozen_blueprint: nextBp });
                        });
                      }
                    }}
                    onAbort={handleAbortPreGenStream}
                  />
                )}
              </div>
            ) : (
              <>
            {batchMode && branchRescanHint && (
              <div className="code-archdoc-branch-hint-banner">
                <span>
                  已切换至分支 <code className="code-archdoc-mono">{activeBranch}</code>，建议重新扫描一次一级目录模块以匹配新分支源码结构。
                </span>
                {scope?.canWrite && (
                  <button
                    type="button"
                    className="btn btn-secondary btn-small"
                    disabled={scanningModules}
                    onClick={() => void handleScanModulesInBatch()}
                  >
                    {scanningModules ? (
                      <Loader2 size={12} className="code-archdoc-spin" />
                    ) : (
                      <RefreshCw size={12} />
                    )}
                    <span>{scanningModules ? '扫描中...' : '立即重新扫描'}</span>
                  </button>
                )}
              </div>
            )}
            {batchMode && (
              <div className="code-archdoc-batch-panel">
                <div className="code-archdoc-batch-panel-head">
                  <span className="code-archdoc-field-label">批量目标范围（先并发生成子模块，再汇总整仓）</span>
                  <div className="code-archdoc-batch-toggles">
                    <label className="code-archdoc-radio-label">
                      <input
                        type="checkbox"
                        checked={allModules}
                        onChange={(e) => setAllModules(e.target.checked)}
                      />
                      <span>全部活跃子模块 ({repoModules.length})</span>
                    </label>
                    <label className="code-archdoc-radio-label">
                      <input
                        type="checkbox"
                        checked={includeRepoScope}
                        onChange={(e) => setIncludeRepoScope(e.target.checked)}
                      />
                      <span>子模块完成后同步生成整仓总览文档</span>
                    </label>
                  </div>
                </div>
                {loadingModules ? (
                  <div className="text-secondary">正在读取活跃模块清单...</div>
                ) : repoModules.length === 0 ? (
                  <div className="code-archdoc-batch-empty">
                    <div className="code-archdoc-batch-empty-text">
                      <span>尚未扫描出该仓库的一级目录模块。</span>
                      <span className="text-muted">
                        保持勾选「全部活跃子模块」提交时后端将自动扫描；也可先立即扫描预览并自由勾选目录。
                      </span>
                    </div>
                    {scope?.canWrite && (
                      <button
                        type="button"
                        className="btn btn-secondary btn-small"
                        disabled={scanningModules}
                        onClick={() => void handleScanModulesInBatch()}
                      >
                        {scanningModules ? (
                          <Loader2 size={13} className="code-archdoc-spin" />
                        ) : (
                          <FolderTree size={13} />
                        )}
                        <span>{scanningModules ? '扫描中...' : '立即扫描一级目录'}</span>
                      </button>
                    )}
                  </div>
                ) : allModules ? (
                  <div className="code-archdoc-batch-preview-list">
                    <span className="text-muted">即将包含：</span>
                    {repoModules.map((mod) => (
                      <span key={mod.id} className="code-badge code-badge--muted">
                        {mod.subdirectory}
                      </span>
                    ))}
                    <button
                      type="button"
                      className="btn btn-text btn-small"
                      onClick={() => {
                        setAllModules(false);
                        setSelectedModules(repoModules.map((m) => m.subdirectory));
                      }}
                    >
                      按目录自选
                    </button>
                  </div>
                ) : (
                  <div className="code-archdoc-batch-select-wrap">
                    <div className="code-archdoc-batch-select-actions">
                      <button
                        type="button"
                        className="btn btn-text btn-small"
                        onClick={() => setSelectedModules(repoModules.map((m) => m.subdirectory))}
                      >
                        全选 ({repoModules.length})
                      </button>
                      <button
                        type="button"
                        className="btn btn-text btn-small"
                        onClick={() => setSelectedModules([])}
                      >
                        清空
                      </button>
                    </div>
                    <div className="code-archdoc-batch-module-chips">
                      {repoModules.map((mod) => {
                        const checked = selectedModules.includes(mod.subdirectory);
                        return (
                          <label
                            key={mod.id}
                            className={`code-archdoc-batch-chip ${
                              checked ? 'code-archdoc-batch-chip--checked' : ''
                            }`}
                          >
                            <input
                              type="checkbox"
                              checked={checked}
                              onChange={() => toggleModuleSubdir(mod.subdirectory)}
                            />
                            <code className="code-archdoc-mono">{mod.subdirectory}</code>
                            <span className="text-muted">({mod.effective_files} 文件)</span>
                          </label>
                        );
                      })}
                    </div>
                  </div>
                )}
              </div>
            )}

            <div className="code-archdoc-engine-panel">
              <div className="code-archdoc-engine-hint">
                <Cpu size={14} className="code-archdoc-inline-icon" />{' '}
                统一由常驻 OpenCode 只读引擎探索源码并逐槽位生成，零业务 Token/文件配额限制（默认 2 小时总时长硬上限与无进展看门狗），全程保留 Verifier 四重门禁与锁定章节保护。
              </div>
            </div>

            <div className="code-archdoc-task-mode-row">
              <span className="text-secondary">生成策略：</span>
              <label className="code-archdoc-radio-label">
                <input
                  type="radio"
                  name="archdoc-gen-mode"
                  checked={mode === 'generate'}
                  onChange={() => setMode('generate')}
                />
                <span>常规生成（保留人工锁定章节）</span>
              </label>
              <label className="code-archdoc-radio-label">
                <input
                  type="radio"
                  name="archdoc-gen-mode"
                  checked={mode === 'regenerate'}
                  onChange={() => setMode('regenerate')}
                />
                <span>重新生成（基于最新提交全量刷新非锁槽位）</span>
              </label>
            </div>

            <div className="code-archdoc-task-mode-row">
              <span className="text-secondary">生成模型：</span>
              <select
                className="code-archdoc-select"
                aria-label="选择本次生成模型"
                value={selectedModel}
                onChange={(e) => setSelectedModel(e.target.value)}
              >
                <option value="">
                  跟随默认模型
                  {modelCatalog?.effective_default
                    ? `（${modelCatalog.effective_default}）`
                    : ''}
                </option>
                {(modelCatalog?.models ?? []).map((m) => (
                  <option key={m.id} value={m.id}>
                    {m.id}
                    {m.name && m.name !== m.model_id ? ` — ${m.name}` : ''}
                    {m.is_default ? '（系统默认）' : ''}
                  </option>
                ))}
              </select>
            </div>

            <RefDocSelectionTree
              docs={effectiveRefDocs}
              checkedIds={checkedRefDocIds}
              loading={loadingRefDocs}
              isWholeRepoRollup={refDocsRollup}
              onChangeCheckedIds={setCheckedRefDocIds}
            />

            <div className="code-archdoc-brief-collapse">
              <button
                type="button"
                className="code-archdoc-brief-collapse-toggle"
                onClick={() => setBriefExpanded((prev) => !prev)}
                aria-expanded={briefExpanded}
              >
                {briefExpanded ? <ChevronDown size={14} /> : <ChevronRight size={14} />}
                <span>补充关注点 / 写作说明（可选）</span>
                {(briefGoal.trim() || briefConstraints.trim() || briefNonGoals.trim()) && (
                  <span className="code-badge code-badge--primary">已填写</span>
                )}
              </button>
              {briefExpanded && (
                <div className="code-archdoc-brief-collapse-body">
                  <div className="code-archdoc-brief-field">
                    <label className="code-archdoc-field-label" htmlFor="archdoc-direct-brief-goal">
                      核心目标 / 重点关注说明（最多 2000 字）
                    </label>
                    <textarea
                      id="archdoc-direct-brief-goal"
                      className="code-archdoc-textarea"
                      rows={3}
                      maxLength={2000}
                      placeholder="例如：重点剖析订单超时取消状态机、幂等防重锁机制与异常恢复链路..."
                      value={briefGoal}
                      onChange={(e) => setBriefGoal(e.target.value)}
                    />
                  </div>
                  <div className="code-archdoc-brief-grid-2">
                    <div className="code-archdoc-brief-field">
                      <label className="code-archdoc-field-label" htmlFor="archdoc-direct-brief-constraints">
                        已知约束（选填，最多 1000 字）
                      </label>
                      <textarea
                        id="archdoc-direct-brief-constraints"
                        className="code-archdoc-textarea"
                        rows={2}
                        maxLength={1000}
                        placeholder="例如：需关注 2ms 延迟约束或兼容旧接口..."
                        value={briefConstraints}
                        onChange={(e) => setBriefConstraints(e.target.value)}
                      />
                    </div>
                    <div className="code-archdoc-brief-field">
                      <label className="code-archdoc-field-label" htmlFor="archdoc-direct-brief-nongoals">
                        明确不做 / Non-Goals（选填，最多 1000 字）
                      </label>
                      <textarea
                        id="archdoc-direct-brief-nongoals"
                        className="code-archdoc-textarea"
                        rows={2}
                        maxLength={1000}
                        placeholder="例如：本期不展开底层驱动帧格式细节..."
                        value={briefNonGoals}
                        onChange={(e) => setBriefNonGoals(e.target.value)}
                      />
                    </div>
                  </div>
                </div>
              )}
            </div>

            <div className="code-archdoc-doctype-grid">
              {activeDocTypes.map((dt) => {
                const checked = selectedSlugs.includes(dt.slug);
                return (
                  <label
                    key={dt.slug}
                    className={`code-archdoc-doctype-option ${checked ? 'code-archdoc-doctype-option--checked' : ''}`}
                  >
                    <input
                      type="checkbox"
                      checked={checked}
                      onChange={() => toggleSlug(dt.slug)}
                    />
                    <div className="code-archdoc-doctype-option-main">
                      <span className="code-archdoc-doctype-option-title">{dt.display_name}</span>
                      <span className="code-archdoc-doctype-option-desc">{dt.description}</span>
                      <div className="code-archdoc-doctype-option-meta">
                        {dt.category && (
                          <span className="code-badge code-badge--purple">{dt.category}</span>
                        )}
                        {dt.exclude_from_baseline_coverage && (
                          <span
                            className="code-badge code-badge--warning"
                            title="专项设计类模板，不计入基线文档覆盖率分母，默认推荐引导共创"
                          >
                            专项方案
                          </span>
                        )}
                        <span className="code-badge code-badge--muted">{dt.slug}</span>
                        <span
                          className={`code-badge ${
                            dt.preferred_model ? 'code-badge--primary' : 'code-badge--muted'
                          }`}
                        >
                          {dt.preferred_model || '默认模型'}
                        </span>
                        <span className="code-badge code-badge--muted">{dt.slot_count} 个槽位</span>
                      </div>
                    </div>
                  </label>
                );
              })}
            </div>
              </>
            )}
          </>
        )}

        {/* 多文档拆单聚合监控视图 */}
        {isSplitMonitor && (
          <div className="code-archdoc-split-monitor">
            <div className="code-archdoc-progress-block">
              <div className="code-archdoc-progress-header">
                <div className="flex-center gap-sm">
                  <span className="code-archdoc-engine-badge code-archdoc-engine-badge--opencode">
                    {formatEngineLabel(splitTasks[0]?.engine || 'opencode')}
                  </span>
                  <span className="text-secondary">
                    已完成 {splitSummary.readyCount}/{splitSummary.total} 篇
                    {splitSummary.failedCount > 0 ? ` · ${splitSummary.failedCount} 篇失败` : ''}
                  </span>
                </div>
                <span className="code-archdoc-mono">{splitSummary.overallPercent}%</span>
              </div>
              <div className="code-archdoc-progress-track">
                <div
                  className={`code-archdoc-progress-fill ${
                    splitSummary.failedCount > 0 && splitSummary.allTerminal
                      ? 'code-archdoc-progress-fill--failed'
                      : splitSummary.allTerminal
                        ? 'code-archdoc-progress-fill--ready'
                        : ''
                  }`}
                  style={{ width: `${splitSummary.overallPercent}%` }}
                />
              </div>
            </div>

            <div className="code-archdoc-split-list">
              {splitTasks.map((item) => {
                const sm = taskStatusMeta(item.status);
                const slug = item.doc_types?.[0] || '';
                const docDisplayName = docTypeDisplayMap.get(slug) || slug || `任务 #${item.id}`;
                const itemTerminal = TERMINAL_STATUSES.has(item.status);
                const itemDocId = item.slot_tasks?.find((s) => s.document_id)?.document_id ?? undefined;
                return (
                  <div key={item.id} className="code-archdoc-split-row">
                    <div className="code-archdoc-split-row-main">
                      <div className="code-archdoc-split-row-title">
                        <code className="code-archdoc-mono">#{item.id}</code>
                        <span>{docDisplayName}</span>
                        <span className="code-badge code-badge--muted">{slug}</span>
                      </div>
                      {item.error_message && (
                        <div className="code-archdoc-split-row-err">{item.error_message}</div>
                      )}
                    </div>
                    <div className="code-archdoc-split-row-meta">
                      <StatusTag status={sm.tag} text={sm.label} size="sm" />
                      <span className="code-archdoc-mono">{item.progress_percent}%</span>
                      <button
                        type="button"
                        className="btn btn-text btn-small"
                        onClick={() => handleDrilldownSplitTask(item.id)}
                      >
                        查看槽位
                      </button>
                      {item.status === 'ready' && scope && onOpenStudio && (
                        <button
                          type="button"
                          className="btn btn-secondary btn-small"
                          onClick={() => {
                            onClose();
                            onOpenStudio(scope.repoId, itemDocId, scope.subdirectory);
                          }}
                        >
                          进入 Studio
                        </button>
                      )}
                      {!itemTerminal && scope?.canWrite && (
                        <button
                          type="button"
                          className="btn btn-text btn-small"
                          onClick={() => void handleCancelSplitRow(item.id)}
                        >
                          取消
                        </button>
                      )}
                      {(item.status === 'failed' || item.status === 'canceled') && scope?.canWrite && (
                        <button
                          type="button"
                          className="btn btn-outline btn-small"
                          disabled={retryingTaskId === item.id}
                          onClick={() => void handleRetryTaskAction(item, { replaceInSplitList: true })}
                          title="基于原配置重新提交该失败文档任务"
                        >
                          {retryingTaskId === item.id ? (
                            <Loader2 size={13} className="code-archdoc-spin" />
                          ) : (
                            <RotateCcw size={13} />
                          )}
                          <span>重试</span>
                        </button>
                      )}
                    </div>
                  </div>
                );
              })}
            </div>
          </div>
        )}

        {/* 单任务 / 下钻详情监控态：实时进度、阶段、预算熔断与槽位子任务 */}
        {!isSplitMonitor && taskDetail && (
          <>
            <div className="code-archdoc-progress-block">
              <div className="code-archdoc-progress-header">
                <div className="flex-center gap-sm">
                  <StatusTag
                    status={taskStatusMeta(taskDetail.status).tag}
                    text={taskStatusMeta(taskDetail.status).label}
                    size="sm"
                  />
                  <span className="code-archdoc-engine-badge code-archdoc-engine-badge--opencode">
                    {formatEngineLabel(taskDetail.engine || 'opencode')}
                  </span>
                </div>
                <span className="code-archdoc-mono">{progressPct}%</span>
              </div>

              <div className="code-archdoc-progress-track">
                <div
                  className={`code-archdoc-progress-fill ${
                    taskDetail.status === 'failed'
                      ? 'code-archdoc-progress-fill--failed'
                      : taskDetail.status === 'ready'
                        ? 'code-archdoc-progress-fill--ready'
                        : ''
                  }`}
                  style={{ width: `${progressPct}%` }}
                />
              </div>

              <div className="code-archdoc-stage-steps">
                {STAGE_ORDER.map((step, idx) => {
                  const isDone =
                    taskDetail.status === 'ready' ||
                    (taskDetail.status !== 'failed' && taskDetail.status !== 'canceled' && idx < currentStageIdx);
                  const isActive = taskDetail.status === step.key && taskDetail.status !== 'ready';
                  return (
                    <div
                      key={step.key}
                      className={`code-archdoc-stage-step ${
                        isDone
                          ? 'code-archdoc-stage-step--done'
                          : isActive
                            ? 'code-archdoc-stage-step--active'
                            : ''
                      }`}
                    >
                      {step.label}
                    </div>
                  );
                })}
              </div>
            </div>

            {(liveEvents.length > 0 || hasActiveSlot) && (
              <div className="code-archdoc-sse-panel">
                <div className="code-archdoc-sse-head">
                  <span className="text-secondary">
                    实时执行流（OpenCode SSE，最近 {liveEvents.length} 条）
                  </span>
                  <span
                    className={`code-badge ${
                      isMonitoringTerminal
                        ? 'code-badge--muted'
                        : sseConnected
                          ? 'code-badge--success'
                          : 'code-badge--warning'
                    }`}
                  >
                    {isMonitoringTerminal ? '已结束' : sseConnected ? '实时连接中' : '重连中'}
                  </span>
                </div>
                <div ref={sseListRef} className="code-archdoc-sse-list">
                  {liveEvents.length === 0 ? (
                    <div className="code-archdoc-mono code-archdoc-sse-row text-muted">
                      等待槽位重试事件推送...
                    </div>
                  ) : (
                    liveEvents.map((ev, i) => {
                      const timeLabel = ev.timestamp
                        ? new Date(ev.timestamp).toLocaleTimeString('zh-CN', { hour12: false })
                        : '';
                      const text =
                        ev.summary ||
                        (ev.completed_slots && ev.total_slots
                          ? `已完成 ${ev.completed_slots}/${ev.total_slots}`
                          : ev.tool_name
                            ? `调用工具 ${ev.tool_name}`
                            : ev.type);
                      const badgeCls =
                        ev.type === 'slot_failed' || ev.type === 'failed'
                          ? 'code-badge--danger'
                          : ev.type === 'slot_done' || ev.type === 'succeeded'
                            ? 'code-badge--success'
                            : ev.type === 'interrupted'
                              ? 'code-badge--warning'
                              : 'code-badge--muted';
                      return (
                        <div
                          key={ev.seq ? `seq-${ev.seq}` : `${ev.timestamp}-${i}`}
                          className="code-archdoc-mono code-archdoc-sse-row"
                        >
                          {timeLabel && <span className="code-archdoc-sse-time">{timeLabel}</span>}{' '}
                          <span className={`code-badge ${badgeCls}`}>{ev.type}</span>{' '}
                          {ev.tool_name ? `[${ev.tool_name}] ` : ''}
                          {ev.slot_id ? `(${ev.slot_id}) ` : ''}
                          {text}
                        </div>
                      );
                    })
                  )}
                </div>
              </div>
            )}

            {pollError && (
              <div className="code-archdoc-alert code-archdoc-alert--warning">
                <AlertTriangle size={16} />
                <div className="code-archdoc-alert-body">{pollError}</div>
              </div>
            )}

            {taskErrorDisplay && (
              <div className="code-archdoc-alert code-archdoc-alert--danger">
                <AlertTriangle size={16} />
                <div className="code-archdoc-alert-body">
                  <div className="code-archdoc-alert-title">{taskErrorDisplay.title}</div>
                  <div>{taskErrorDisplay.message}</div>
                </div>
              </div>
            )}

            {taskDetail.reference_docs && taskDetail.reference_docs.length > 0 && (
              <RefDocFrozenSummary key={taskDetail.id} docs={taskDetail.reference_docs} />
            )}

            {/* 批量父任务聚合摘要与子任务列表（F-31） */}
            {taskDetail.batch_summary && (
              <div className="code-archdoc-batch-summary">
                <span className="code-badge code-badge--muted">
                  总子任务 {taskDetail.batch_summary.total_children}
                </span>
                <span className="code-badge code-badge--success">
                  已完成 {taskDetail.batch_summary.completed_children}
                </span>
                <span className="code-badge code-badge--primary">
                  执行中 {taskDetail.batch_summary.running_children}
                </span>
                {taskDetail.batch_summary.failed_children > 0 && (
                  <span className="code-badge code-badge--danger">
                    失败 {taskDetail.batch_summary.failed_children}
                  </span>
                )}
                {taskDetail.batch_summary.canceled_children > 0 && (
                  <span className="code-badge code-badge--muted">
                    已取消 {taskDetail.batch_summary.canceled_children}
                  </span>
                )}
              </div>
            )}

            {taskDetail.child_tasks && taskDetail.child_tasks.length > 0 && (
              <div className="code-archdoc-slot-table-wrap">
                <table className="code-table">
                  <thead>
                    <tr>
                      <th>子任务</th>
                      <th>范围</th>
                      <th>状态</th>
                      <th>进度</th>
                      <th>操作</th>
                    </tr>
                  </thead>
                  <tbody>
                    {taskDetail.child_tasks.map((child) => {
                      const cm = taskStatusMeta(child.status);
                      return (
                        <tr key={child.id}>
                          <td>
                            <div className="code-archdoc-split-row-title">
                              <code className="code-archdoc-mono">#{child.id}</code>
                              <span className="code-archdoc-engine-badge code-archdoc-engine-badge--opencode">
                                {formatEngineLabel(child.engine || 'opencode')}
                              </span>
                            </div>
                          </td>
                          <td>
                            <code className="code-archdoc-mono">
                              {child.subdirectory || '整仓 (Root)'}
                            </code>
                            {child.doc_types?.[0] && (
                              <span className="code-badge code-badge--primary code-archdoc-child-doctype-badge">
                                {docTypeDisplayMap.get(child.doc_types[0]) || child.doc_types[0]}
                              </span>
                            )}
                            {child.error_message && (
                              <div className="text-muted">{child.error_message}</div>
                            )}
                          </td>
                          <td>
                            <StatusTag status={cm.tag} text={cm.label} size="sm" />
                          </td>
                          <td>
                            <span className="code-archdoc-mono">{child.progress_percent}%</span>
                          </td>
                          <td>
                            <div className="code-archdoc-row-actions">
                              <button
                                type="button"
                                className="btn btn-text btn-small"
                                onClick={() => void refreshTask(child.id)}
                              >
                                查看明细
                              </button>
                              {(child.status === 'failed' || child.status === 'canceled') &&
                                Boolean(scope?.canWrite) && (
                                  <button
                                    type="button"
                                    className="btn btn-outline btn-small"
                                    disabled={retryingTaskId === child.id}
                                    onClick={() => void handleRetryTaskAction(child)}
                                    title="重试该失败子任务"
                                  >
                                    {retryingTaskId === child.id ? (
                                      <Loader2 size={13} className="code-archdoc-spin" />
                                    ) : (
                                      <RotateCcw size={13} />
                                    )}
                                    <span>重试</span>
                                  </button>
                                )}
                            </div>
                          </td>
                        </tr>
                      );
                    })}
                  </tbody>
                </table>
              </div>
            )}

            {/* 槽位子任务列表与单槽位独立重试 */}
            {failedSlots.length > 0 && (!hasActiveSlot || taskDetail.status === 'ready') && (
              <div className="code-archdoc-alert code-archdoc-alert--warning">
                <AlertTriangle size={16} />
                <div className="code-archdoc-alert-body">
                  <div className="code-archdoc-alert-title">
                    共有 {failedSlots.length} 个章节槽位失败：
                    {failedSlots.map((s) => s.slot_id).join('、')}
                  </div>
                  <div>
                    其余已完成章节已落盘保留。请查看下方具体失败原因与建议，可点击对应行的「重试槽位」、切换模型后「重新生成」，或直接「进入工作台审校」手工补充。
                  </div>
                </div>
              </div>
            )}

            {taskDetail.slot_tasks && taskDetail.slot_tasks.length > 0 && (
              <div className="code-archdoc-slot-table-wrap">
                <table className="code-table">
                  <thead>
                    <tr>
                      <th>文档类型</th>
                      <th>章节槽位</th>
                      <th>模型</th>
                      <th>状态</th>
                      <th>重试次数</th>
                      <th>操作</th>
                    </tr>
                  </thead>
                  <tbody>
                    {taskDetail.slot_tasks.map((slot) => {
                      const sm = slotStatusMeta(slot.status);
                      const canRetry = slot.status === 'failed' && Boolean(scope?.canWrite);
                      const failHint = slot.status === 'failed' ? formatSlotFailureHint(slot) : null;
                      return (
                        <tr key={slot.id}>
                          <td>
                            <code className="code-archdoc-mono">{slot.doc_type_slug}</code>
                          </td>
                          <td>
                            <div>{slot.slot_id}</div>
                            {failHint ? (
                              <div className="code-archdoc-slot-error">
                                <div className="code-archdoc-slot-error-reason">
                                  原因：{failHint.reason}
                                </div>
                                <div className="code-archdoc-slot-error-tip">
                                  建议：{failHint.suggestion}
                                </div>
                              </div>
                            ) : (
                              slot.error_message && (
                                <div className="text-muted">{slot.error_message}</div>
                              )
                            )}
                          </td>
                          <td>
                            <span className="code-badge code-badge--muted">{slot.model_name || '-'}</span>
                          </td>
                          <td>
                            <StatusTag status={sm.tag} text={sm.label} size="sm" />
                          </td>
                          <td>{slot.attempt_count}</td>
                          <td>
                            {canRetry ? (
                              <button
                                type="button"
                                className="btn btn-outline btn-small"
                                disabled={retryingSlotId === slot.id}
                                onClick={() => void handleRetrySlot(slot)}
                              >
                                <RefreshCw
                                  size={13}
                                  className={retryingSlotId === slot.id ? 'code-archdoc-spin' : ''}
                                />
                                <span>重试槽位</span>
                              </button>
                            ) : (
                              <span className="text-muted">-</span>
                            )}
                          </td>
                        </tr>
                      );
                    })}
                  </tbody>
                </table>
              </div>
            )}
          </>
        )}
      </div>
    </Modal>
  );
};

export default GenerateTaskModal;
