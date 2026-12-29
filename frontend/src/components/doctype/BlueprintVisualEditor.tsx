import React, { useEffect, useState } from 'react';
import {
  AlertTriangle,
  ArrowDown,
  ArrowUp,
  ChevronDown,
  ChevronRight,
  FileText,
  Lock,
  Settings2,
  Trash2,
  Unlock,
} from 'lucide-react';
import { useConfirm } from '@code/common';
import IntegerInput from '../common/IntegerInput';
import type { SectionOwnership, SlotDefinition } from '../../types';
import {
  parseAcceptanceCriteriaInput,
  parseFocusGlobsInput,
  resolveRawListDraft,
  stringArraysEqual,
  validateFocusGlob,
  type BlueprintBlock,
  type BlueprintHeadingLevel,
  type DocBlueprint,
  type SlotBlueprintBlock,
  type StaticBlueprintBlock,
} from '../../utils/docTypeBlueprint';

export interface BlueprintVisualEditorProps {
  blueprint: DocBlueprint;
  persistedSlotIds: ReadonlySet<string>;
  onChange: (next: DocBlueprint) => void;
  onStaticEdited?: (blockKey: string) => void;
  onConfirmSlotChange?: (slotId: string) => void;
}

const OWNERSHIP_OPTIONS: ReadonlyArray<{ value: SectionOwnership; label: string }> = [
  { value: 'auto', label: 'auto (AI 全托管)' },
  { value: 'hybrid', label: 'hybrid (人机融合)' },
  { value: 'locked', label: 'locked (人工锁定)' },
];

const HEADING_OPTIONS: ReadonlyArray<{ value: string; label: string }> = [
  { value: '2', label: 'H2 (##)' },
  { value: '3', label: 'H3 (###)' },
  { value: '4', label: 'H4 (####)' },
  { value: 'none', label: '无标题内嵌' },
];

export const BlueprintVisualEditor: React.FC<BlueprintVisualEditorProps> = ({
  blueprint,
  persistedSlotIds,
  onChange,
  onStaticEdited,
  onConfirmSlotChange,
}) => {
  const confirm = useConfirm();
  const [collapsedKeys, setCollapsedKeys] = useState<Record<string, boolean>>({});
  const [advancedOpenKeys, setAdvancedOpenKeys] = useState<Record<string, boolean>>({});
  const [unlockedKeys, setUnlockedKeys] = useState<Record<string, boolean>>({});
  const [criteriaDrafts, setCriteriaDrafts] = useState<Record<string, string>>({});
  const [focusGlobsDrafts, setFocusGlobsDrafts] = useState<Record<string, string>>({});

  // 外部蓝图切换（如 DSL 模式回切或加载其他 DocType）时自动清理已失效或不再匹配的输入草稿
  useEffect(() => {
    const slotMap = new Map<string, SlotDefinition>();
    for (const blk of blueprint.blocks) {
      if (blk.kind === 'slot') {
        slotMap.set(blk.key, blk.slot);
      }
    }

    setCriteriaDrafts((prev) => {
      let changed = false;
      const next: Record<string, string> = {};
      for (const [key, draft] of Object.entries(prev)) {
        const slot = slotMap.get(key);
        if (slot && stringArraysEqual(parseAcceptanceCriteriaInput(draft), slot.acceptance_criteria ?? [])) {
          next[key] = draft;
        } else {
          changed = true;
        }
      }
      return changed ? next : prev;
    });

    setFocusGlobsDrafts((prev) => {
      let changed = false;
      const next: Record<string, string> = {};
      for (const [key, draft] of Object.entries(prev)) {
        const slot = slotMap.get(key);
        if (slot && stringArraysEqual(parseFocusGlobsInput(draft), slot.focus_globs ?? [])) {
          next[key] = draft;
        } else {
          changed = true;
        }
      }
      return changed ? next : prev;
    });
  }, [blueprint]);

  const slotCount = blueprint.blocks.filter((b) => b.kind === 'slot').length;

  const updateBlock = (index: number, updater: (prev: BlueprintBlock) => BlueprintBlock) => {
    const nextBlocks = blueprint.blocks.map((blk, i) => (i === index ? updater(blk) : blk));
    onChange({ blocks: nextBlocks });
  };

  const handleMoveBlock = (index: number, dir: -1 | 1) => {
    const target = index + dir;
    if (target < 0 || target >= blueprint.blocks.length) return;
    const nextBlocks = [...blueprint.blocks];
    const [moved] = nextBlocks.splice(index, 1);
    nextBlocks.splice(target, 0, moved);
    onChange({ blocks: nextBlocks });
  };

  const handleDeleteBlock = async (index: number) => {
    const blk = blueprint.blocks[index];
    if (!blk) return;

    if (blk.kind === 'slot') {
      if (slotCount <= 1) return;
      if (persistedSlotIds.has(blk.slot.slot_id)) {
        const ok = await confirm({
          title: `确认移除既有槽位 "${blk.slot.slot_id}"？`,
          content:
            '移除已落盘的既有槽位将触发 Spec Drift；已发布文档中若该槽位被人工锁定，重生成时会自动保留至「孤立章节待处置区」。',
          confirmText: '确认移除',
          cancelText: '取消',
          type: 'warning',
        });
        if (!ok) return;
        onConfirmSlotChange?.(blk.slot.slot_id);
      }
    }

    onChange({
      blocks: blueprint.blocks.filter((_, i) => i !== index),
    });
  };

  const handleUnlockSlotId = async (blk: SlotBlueprintBlock) => {
    const ok = await confirm({
      title: `确认解锁修改既有 slot_id "${blk.slot.slot_id}"？`,
      content:
        'slot_id 是跨修订合并、人工锁定豁免与 Spec Drift 追踪的主键。修改既有 slot_id 会使历史已发布文档的原章节进入孤立章节区。确定要解锁修改吗？',
      confirmText: '了解风险，解锁修改',
      cancelText: '保持原标识',
      type: 'warning',
    });
    if (!ok) return;
    setUnlockedKeys((prev) => ({ ...prev, [blk.key]: true }));
    onConfirmSlotChange?.(blk.slot.slot_id);
  };

  const toggleCollapse = (key: string) => {
    setCollapsedKeys((prev) => ({ ...prev, [key]: !prev[key] }));
  };

  const toggleAdvanced = (key: string) => {
    setAdvancedOpenKeys((prev) => ({ ...prev, [key]: !prev[key] }));
  };

  const updateSlotField = (
    index: number,
    patch: Partial<SlotDefinition>,
    blockPatch?: Partial<Omit<SlotBlueprintBlock, 'kind' | 'key' | 'slot'>>,
  ) => {
    updateBlock(index, (prev) => {
      if (prev.kind !== 'slot') return prev;
      return {
        ...prev,
        ...blockPatch,
        slot: {
          ...prev.slot,
          ...patch,
        },
      };
    });
  };

  if (blueprint.blocks.length === 0) {
    return (
      <div className="code-archdoc-slots-empty">
        当前文档蓝图为空，请点击上方工具栏「新增章节槽位」或「插入固定文本块」。
      </div>
    );
  }

  let slotSeq = 0;

  return (
    <div className="code-archdoc-blueprint-flow">
      {blueprint.blocks.map((blk, index) => {
        if (blk.kind === 'static') {
          const staticBlk: StaticBlueprintBlock = blk;
          const isLeadH1 = index === 0 && staticBlk.markdown.trimStart().startsWith('# ');
          return (
            <div key={staticBlk.key} className="code-archdoc-blueprint-static-card">
              <div className="code-archdoc-blueprint-card-head">
                <div className="code-archdoc-blueprint-card-title-group">
                  <FileText size={14} className="code-archdoc-blueprint-static-icon" />
                  <span className="code-badge code-badge--muted">
                    {isLeadH1 ? '文首主标题 / 导语（固定 Markdown）' : '固定 Markdown 说明块'}
                  </span>
                </div>
                <div className="code-archdoc-slot-item-ops">
                  <button
                    type="button"
                    className="btn btn-text btn-small"
                    disabled={index === 0}
                    onClick={() => handleMoveBlock(index, -1)}
                    title="上移"
                    aria-label="上移固定文本块"
                  >
                    <ArrowUp size={14} />
                  </button>
                  <button
                    type="button"
                    className="btn btn-text btn-small"
                    disabled={index === blueprint.blocks.length - 1}
                    onClick={() => handleMoveBlock(index, 1)}
                    title="下移"
                    aria-label="下移固定文本块"
                  >
                    <ArrowDown size={14} />
                  </button>
                  <button
                    type="button"
                    className="btn btn-text btn-small code-archdoc-btn-danger-text"
                    onClick={() => void handleDeleteBlock(index)}
                    title="删除此固定文本块"
                    aria-label="删除固定文本块"
                  >
                    <Trash2 size={14} />
                  </button>
                </div>
              </div>
              <textarea
                className="code-archdoc-textarea code-archdoc-blueprint-static-input"
                rows={Math.min(8, Math.max(2, staticBlk.markdown.split('\n').length))}
                value={staticBlk.markdown}
                placeholder="# 文档标题 或 章节间固定声明 Markdown..."
                onChange={(e) => {
                  onStaticEdited?.(staticBlk.key);
                  const nextMarkdown = e.target.value;
                  updateBlock(index, (prev) =>
                    prev.kind === 'static' ? { ...prev, markdown: nextMarkdown } : prev,
                  );
                }}
              />
            </div>
          );
        }

        slotSeq += 1;
        const slotBlk: SlotBlueprintBlock = blk;
        const slot = slotBlk.slot;
        const isCollapsed = Boolean(collapsedKeys[slotBlk.key]);
        const isAdvancedOpen = Boolean(advancedOpenKeys[slotBlk.key]);
        const isPersistedLocked =
          persistedSlotIds.has(slot.slot_id) && !unlockedKeys[slotBlk.key];
        const isPersistedUnlocked =
          persistedSlotIds.has(slot.slot_id) && Boolean(unlockedKeys[slotBlk.key]);
        const instrLen = Array.from(slot.instruction ?? '').length;
        const criteriaText = resolveRawListDraft(
          criteriaDrafts[slotBlk.key],
          slot.acceptance_criteria,
          parseAcceptanceCriteriaInput,
          '\n',
        );
        const focusGlobs = slot.focus_globs ?? [];
        const focusGlobsText = resolveRawListDraft(
          focusGlobsDrafts[slotBlk.key],
          focusGlobs,
          parseFocusGlobsInput,
          ', ',
        );
        const focusGlobErrors = focusGlobs
          .map((g) => validateFocusGlob(g))
          .filter((msg): msg is string => msg !== null);

        return (
          <div key={slotBlk.key} className="code-archdoc-blueprint-slot-card">
            <div className="code-archdoc-blueprint-slot-head">
              <button
                type="button"
                className="code-archdoc-blueprint-collapse-btn"
                onClick={() => toggleCollapse(slotBlk.key)}
                title={isCollapsed ? '展开槽位详情' : '收起槽位详情'}
                aria-label={isCollapsed ? '展开槽位' : '收起槽位'}
              >
                {isCollapsed ? <ChevronRight size={15} /> : <ChevronDown size={15} />}
                <span className="code-badge code-badge--primary">#{slotSeq}</span>
              </button>

              <select
                className="code-archdoc-select code-archdoc-blueprint-heading-select"
                aria-label="章节标题层级"
                value={slotBlk.emitHeading ? String(slotBlk.headingLevel) : 'none'}
                onChange={(e) => {
                  const val = e.target.value;
                  updateBlock(index, (prev) => {
                    if (prev.kind !== 'slot') return prev;
                    if (val === 'none') {
                      return { ...prev, emitHeading: false };
                    }
                    const lvl = Number.parseInt(val, 10) as BlueprintHeadingLevel;
                    return { ...prev, emitHeading: true, headingLevel: lvl };
                  });
                }}
              >
                {HEADING_OPTIONS.map((opt) => (
                  <option key={opt.value} value={opt.value}>
                    {opt.label}
                  </option>
                ))}
              </select>

              <input
                type="text"
                className="code-archdoc-input code-archdoc-blueprint-title-input"
                value={slot.title}
                placeholder="章节标题（例如：1. 系统定位与模块边界）"
                onChange={(e) => updateSlotField(index, { title: e.target.value })}
              />

              <div className="code-archdoc-slot-item-ops">
                <button
                  type="button"
                  className="btn btn-text btn-small"
                  disabled={index === 0}
                  onClick={() => handleMoveBlock(index, -1)}
                  title="上移"
                  aria-label="上移槽位"
                >
                  <ArrowUp size={14} />
                </button>
                <button
                  type="button"
                  className="btn btn-text btn-small"
                  disabled={index === blueprint.blocks.length - 1}
                  onClick={() => handleMoveBlock(index, 1)}
                  title="下移"
                  aria-label="下移槽位"
                >
                  <ArrowDown size={14} />
                </button>
                <button
                  type="button"
                  className="btn btn-text btn-small code-archdoc-btn-danger-text"
                  disabled={slotCount <= 1}
                  onClick={() => void handleDeleteBlock(index)}
                  title={slotCount <= 1 ? '至少保留 1 个章节槽位' : '删除此槽位'}
                  aria-label="删除槽位"
                >
                  <Trash2 size={14} />
                </button>
              </div>
            </div>

            {isCollapsed ? (
              <div className="code-archdoc-blueprint-collapsed-summary">
                <code className="code-archdoc-mono">{slot.slot_id}</code>
                <span>· {slot.ownership}</span>
                <span>· {slot.required ? '必填' : '可选'}</span>
                {(slot.acceptance_criteria?.length ?? 0) > 0 && (
                  <span>· 审阅清单 {slot.acceptance_criteria?.length} 条</span>
                )}
                {focusGlobs.length > 0 && <span>· 关注路径 {focusGlobs.length} 项</span>}
              </div>
            ) : (
              <div className="code-archdoc-blueprint-slot-body">
                {/* ADR-15 v2 一级区域：标题（头部）、所有权、是否必填、写作指令、审阅清单 */}
                <div className="code-archdoc-blueprint-param-grid">
                  <div className="code-archdoc-form-field">
                    <label className="code-archdoc-field-label">默认所有权 (ownership)</label>
                    <select
                      className="code-archdoc-select"
                      value={slot.ownership}
                      onChange={(e) =>
                        updateSlotField(index, { ownership: e.target.value as SectionOwnership })
                      }
                    >
                      {OWNERSHIP_OPTIONS.map((opt) => (
                        <option key={opt.value} value={opt.value}>
                          {opt.label}
                        </option>
                      ))}
                    </select>
                  </div>

                  <div className="code-archdoc-form-field code-archdoc-form-field--checkbox">
                    <label className="code-archdoc-checkbox-label">
                      <input
                        type="checkbox"
                        checked={slot.required}
                        onChange={(e) => updateSlotField(index, { required: e.target.checked })}
                      />
                      <span>必填章节（Verifier 门禁校验）</span>
                    </label>
                  </div>
                </div>

                <div className="code-archdoc-form-field">
                  <label className="code-archdoc-field-label">
                    写作指令 (instruction)
                    <span className="code-archdoc-field-hint">{instrLen} / 2000</span>
                  </label>
                  <textarea
                    className="code-archdoc-textarea"
                    rows={3}
                    value={slot.instruction ?? ''}
                    placeholder="描述本章要覆盖的核心事实、架构图要求与源码引用要求..."
                    onChange={(e) => updateSlotField(index, { instruction: e.target.value })}
                  />
                </div>

                <div className="code-archdoc-form-field">
                  <label className="code-archdoc-field-label">
                    审阅验收清单 (acceptance_criteria，每行一条，供人工审阅核查)
                  </label>
                  <textarea
                    className="code-archdoc-textarea"
                    rows={3}
                    value={criteriaText}
                    placeholder={'用 Mermaid 时序图展示关键请求链路\n区分免密与受保护路由，标出角色检查点'}
                    onChange={(e) => {
                      const raw = e.target.value;
                      setCriteriaDrafts((prev) => ({ ...prev, [slotBlk.key]: raw }));
                      updateSlotField(index, {
                        acceptance_criteria: parseAcceptanceCriteriaInput(raw),
                      });
                    }}
                    onBlur={() => {
                      setCriteriaDrafts((prev) => {
                        if (!(slotBlk.key in prev)) return prev;
                        const next = { ...prev };
                        delete next[slotBlk.key];
                        return next;
                      });
                    }}
                  />
                </div>

                {/* 折叠高级区：slot_id、focus_globs、min_chars */}
                <div className="code-archdoc-blueprint-advanced">
                  <button
                    type="button"
                    className="btn btn-text btn-small"
                    onClick={() => toggleAdvanced(slotBlk.key)}
                  >
                    {isAdvancedOpen ? <ChevronDown size={14} /> : <ChevronRight size={14} />}
                    <Settings2 size={13} />
                    <span>
                      高级选项（slot_id: {slot.slot_id || '未填写'} · min_chars:{' '}
                      {slot.min_chars ?? 0}
                      {focusGlobs.length > 0 ? ` · focus_globs: ${focusGlobs.length}` : ''}）
                    </span>
                  </button>

                  {isAdvancedOpen && (
                    <div className="code-archdoc-blueprint-param-grid">
                      <div className="code-archdoc-form-field">
                        <label className="code-archdoc-field-label">
                          槽位标识 (slot_id)
                          {isPersistedLocked && (
                            <button
                              type="button"
                              className="code-archdoc-slot-unlock-btn"
                              onClick={() => void handleUnlockSlotId(slotBlk)}
                              title="既有槽位标识默认锁定，点击确认风险后解锁"
                            >
                              <Lock size={11} />
                              <span>解锁修改</span>
                            </button>
                          )}
                          {isPersistedUnlocked && (
                            <span className="code-badge code-badge--warning">
                              <Unlock size={10} />
                              <span>已解锁（高风险）</span>
                            </span>
                          )}
                        </label>
                        <input
                          type="text"
                          className="code-archdoc-input code-archdoc-mono-input"
                          value={slot.slot_id}
                          disabled={isPersistedLocked}
                          placeholder="例如: core_request_flows"
                          onChange={(e) =>
                            updateSlotField(index, { slot_id: e.target.value.trim() })
                          }
                        />
                      </div>

                      <div className="code-archdoc-form-field">
                        <label className="code-archdoc-field-label">
                          最少有效字符 (min_chars)
                        </label>
                        <IntegerInput
                          className="code-archdoc-input"
                          min={0}
                          max={100000}
                          value={slot.min_chars ?? 0}
                          onChange={(next) => updateSlotField(index, { min_chars: next })}
                        />
                      </div>

                      <div className="code-archdoc-form-field" style={{ gridColumn: '1 / -1' }}>
                        <label className="code-archdoc-field-label">
                          首轮关注路径提示 (focus_globs，逗号或换行分隔相对路径，禁绝对路径与 ..)
                        </label>
                        <textarea
                          rows={2}
                          className="code-archdoc-textarea code-archdoc-mono-input"
                          value={focusGlobsText}
                          placeholder="例如: handlers/**, proto/**, pkg/security/**"
                          onChange={(e) => {
                            const raw = e.target.value;
                            setFocusGlobsDrafts((prev) => ({ ...prev, [slotBlk.key]: raw }));
                            updateSlotField(index, {
                              focus_globs: parseFocusGlobsInput(raw),
                            });
                          }}
                          onBlur={() => {
                            setFocusGlobsDrafts((prev) => {
                              if (!(slotBlk.key in prev)) return prev;
                              const next = { ...prev };
                              delete next[slotBlk.key];
                              return next;
                            });
                          }}
                        />
                        {focusGlobErrors.length > 0 && (
                          <span className="code-archdoc-field-hint code-archdoc-text-danger">
                            <AlertTriangle size={12} /> {focusGlobErrors[0]}
                          </span>
                        )}
                      </div>
                    </div>
                  )}
                </div>
              </div>
            )}
          </div>
        );
      })}
    </div>
  );
};

export default BlueprintVisualEditor;
