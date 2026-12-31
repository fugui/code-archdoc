import React, { useEffect, useState } from 'react';
import {
  ArrowRight,
  ChevronDown,
  ChevronRight,
  ShieldCheck,
} from 'lucide-react';
import type {
  ModuleDigestSourceConfig,
  OpenCodeAvailableModelVO,
  ScopeProfileConfig,
  VerifyPolicyConfig,
} from '../../types';
import {
  parseLineListInput,
  resolveRawListDraft,
  stringArraysEqual,
} from '../../utils/docTypeBlueprint';
import { DOC_TYPE_CATEGORY_PRESETS } from '../../utils/docTypeUtils';
import IntegerInput from '../common/IntegerInput';

export interface DocTypePolicyPanelProps {
  isCreate: boolean;
  slug: string;
  displayName: string;
  shortName: string;
  category: string;
  description: string;
  preferredModel: string;
  opencodeModels: OpenCodeAvailableModelVO[];
  timeoutSeconds: number;
  maxOutputTokens: string;
  isActive: boolean;

  moduleDigestSource: ModuleDigestSourceConfig;
  verifyPolicy: VerifyPolicyConfig;
  scopeProfile: ScopeProfileConfig;

  onSlugChange: (v: string) => void;
  onDisplayNameChange: (v: string) => void;
  onShortNameChange: (v: string) => void;
  onCategoryChange: (v: string) => void;
  onDescriptionChange: (v: string) => void;
  onPreferredModelChange: (v: string) => void;
  onTimeoutSecondsChange: (v: number) => void;
  onMaxOutputTokensChange: (v: string) => void;
  onIsActiveChange: (v: boolean) => void;

  onModuleDigestSourceChange: (src: ModuleDigestSourceConfig) => void;
  onVerifyPolicyChange: (policy: VerifyPolicyConfig) => void;
  onScopeProfileChange: (profile: ScopeProfileConfig) => void;

  onGoToBlueprint?: () => void;
}

export const DocTypePolicyPanel: React.FC<DocTypePolicyPanelProps> = ({
  isCreate,
  slug,
  displayName,
  shortName,
  category,
  description,
  preferredModel,
  opencodeModels,
  timeoutSeconds,
  maxOutputTokens,
  isActive,
  moduleDigestSource,
  verifyPolicy,
  scopeProfile,
  onSlugChange,
  onDisplayNameChange,
  onShortNameChange,
  onCategoryChange,
  onDescriptionChange,
  onPreferredModelChange,
  onTimeoutSecondsChange,
  onMaxOutputTokensChange,
  onIsActiveChange,
  onModuleDigestSourceChange,
  onVerifyPolicyChange,
  onScopeProfileChange,
  onGoToBlueprint,
}) => {
  const [advancedOpen, setAdvancedOpen] = useState<boolean>(false);
  const [includeGlobsDraft, setIncludeGlobsDraft] = useState<string | undefined>(undefined);
  const [excludeGlobsDraft, setExcludeGlobsDraft] = useState<string | undefined>(undefined);

  useEffect(() => {
    setIncludeGlobsDraft((prev) =>
      prev !== undefined && stringArraysEqual(parseLineListInput(prev), scopeProfile.include_globs ?? [])
        ? prev
        : undefined,
    );
  }, [scopeProfile.include_globs]);

  useEffect(() => {
    setExcludeGlobsDraft((prev) =>
      prev !== undefined && stringArraysEqual(parseLineListInput(prev), scopeProfile.exclude_globs ?? [])
        ? prev
        : undefined,
    );
  }, [scopeProfile.exclude_globs]);

  const includeGlobsText = resolveRawListDraft(
    includeGlobsDraft,
    scopeProfile.include_globs,
    parseLineListInput,
    '\n',
  );
  const excludeGlobsText = resolveRawListDraft(
    excludeGlobsDraft,
    scopeProfile.exclude_globs,
    parseLineListInput,
    '\n',
  );

  return (
    <div className="code-archdoc-editor-section">
      {/* 基础身份与运行参数 */}
      <div className="code-archdoc-form-grid">
        <div className="code-archdoc-form-field">
          <label className="code-archdoc-field-label">目录标识 (slug)</label>
          <input
            type="text"
            className="code-archdoc-input code-archdoc-mono-input"
            value={slug}
            disabled={!isCreate}
            placeholder="例如: security-review"
            onChange={(e) => onSlugChange(e.target.value.toLowerCase())}
          />
          <span className="code-archdoc-field-hint">
            仅允许小写字母、数字、中划线与下划线，创建后不可修改。
          </span>
        </div>

        <div className="code-archdoc-form-field">
          <label className="code-archdoc-field-label">中文展示名 (display_name)</label>
          <input
            type="text"
            className="code-archdoc-input"
            value={displayName}
            placeholder="例如: 安全架构评审报告"
            onChange={(e) => onDisplayNameChange(e.target.value)}
          />
        </div>

        <div className="code-archdoc-form-field">
          <label className="code-archdoc-field-label">短标题 (short_name，可选)</label>
          <input
            type="text"
            className="code-archdoc-input"
            value={shortName}
            maxLength={32}
            placeholder="例如: 安全评审（用于覆盖矩阵紧凑胶囊）"
            onChange={(e) => onShortNameChange(e.target.value)}
          />
        </div>

        <div className="code-archdoc-form-field">
          <label className="code-archdoc-field-label">文档分组 (category，可选)</label>
          <input
            type="text"
            list="archdoc-category-presets"
            className="code-archdoc-input"
            value={category}
            maxLength={32}
            placeholder="例如: 架构设计 / 质量与安全"
            onChange={(e) => onCategoryChange(e.target.value)}
          />
          <datalist id="archdoc-category-presets">
            {DOC_TYPE_CATEGORY_PRESETS.map((preset) => (
              <option key={preset} value={preset} />
            ))}
          </datalist>
        </div>

        <div className="code-archdoc-form-field">
          <label className="code-archdoc-field-label">指定生成模型（可选）</label>
          <select
            className="code-archdoc-select"
            value={preferredModel}
            onChange={(e) => onPreferredModelChange(e.target.value)}
          >
            <option value="">跟随平台/系统默认模型</option>
            {opencodeModels.map((m) => (
              <option key={m.id} value={m.id}>
                {m.id}
                {m.name && m.name !== m.model_id ? ` — ${m.name}` : ''}
                {m.is_default ? '（系统默认）' : ''}
              </option>
            ))}
            {preferredModel && !opencodeModels.some((m) => m.id === preferredModel) && (
              <option value={preferredModel}>{preferredModel}（未在当前探测列表中）</option>
            )}
          </select>
        </div>

        <div className="code-archdoc-form-field">
          <label className="code-archdoc-field-label">单任务超时 (秒)</label>
          <IntegerInput
            className="code-archdoc-input"
            min={60}
            max={14400}
            value={timeoutSeconds}
            onChange={onTimeoutSecondsChange}
          />
        </div>

        <div className="code-archdoc-form-field">
          <label className="code-archdoc-field-label">全篇输出 Token 上限（可选）</label>
          <input
            type="number"
            inputMode="numeric"
            step={1}
            className="code-archdoc-input"
            min={500}
            max={64000}
            placeholder="留空不限制（例如 agents-context 设为 4000）"
            value={maxOutputTokens}
            onChange={(e) => onMaxOutputTokensChange(e.target.value)}
          />
        </div>

        <div className="code-archdoc-form-field code-archdoc-form-field--checkbox">
          <label className="code-archdoc-checkbox-label">
            <input
              type="checkbox"
              checked={isActive}
              onChange={(e) => onIsActiveChange(e.target.checked)}
            />
            <span>启用状态（仅启用中的文档类型允许用户触发生成）</span>
          </label>
        </div>
      </div>

      <div className="code-archdoc-form-field">
        <label className="code-archdoc-field-label">文档定位描述 (description)</label>
        <textarea
          className="code-archdoc-textarea"
          rows={2}
          value={description}
          placeholder="说明该文档类型的目标读者与覆盖范围..."
          onChange={(e) => onDescriptionChange(e.target.value)}
        />
      </div>

      {isCreate && onGoToBlueprint && (
        <div className="code-archdoc-blueprint-next-banner">
          <span>填完基础信息后，前往「文档蓝图」编排章节标题、写作指令与审阅清单。</span>
          <button
            type="button"
            className="btn btn-primary btn-small"
            onClick={onGoToBlueprint}
          >
            <span>进入文档蓝图编排</span>
            <ArrowRight size={13} />
          </button>
        </div>
      )}

      {/* 折叠面板：高级治理策略（可选） */}
      <div className="code-archdoc-blueprint-policy-card">
        <button
          type="button"
          className="code-archdoc-blueprint-accordion-trigger"
          onClick={() => setAdvancedOpen((prev) => !prev)}
          aria-expanded={advancedOpen}
        >
          <span className="code-archdoc-blueprint-accordion-title">
            {advancedOpen ? <ChevronDown size={15} /> : <ChevronRight size={15} />}
            <ShieldCheck size={15} />
            <span>高级治理策略（可选：模块摘要来源 / Verifier 门禁 / 范围过滤）</span>
          </span>
          <span className="code-badge code-badge--muted">Gate 4 凭据阻断强制开启</span>
        </button>

        {advancedOpen && (
          <div className="code-archdoc-blueprint-advanced-body">
            {/* 1. module_digest_source */}
            <div className="code-archdoc-blueprint-subsection">
              <div className="code-archdoc-field-label">整仓汇总模块摘要来源 (module_digest_source)</div>
              <div className="code-archdoc-form-grid code-archdoc-blueprint-digest-grid">
                  <div className="code-archdoc-form-field">
                    <label className="code-archdoc-field-label">摘要来源 DocType Slug</label>
                    <input
                      type="text"
                      className="code-archdoc-input code-archdoc-mono-input"
                      value={moduleDigestSource.doc_type_slug}
                      placeholder={slug || '例如: system-architecture'}
                      onChange={(e) =>
                        onModuleDigestSourceChange({
                          ...moduleDigestSource,
                          doc_type_slug: e.target.value.trim(),
                        })
                      }
                    />
                  </div>
                  <div className="code-archdoc-form-field">
                    <label className="code-archdoc-field-label">摘要来源 Slot ID</label>
                    <input
                      type="text"
                      className="code-archdoc-input code-archdoc-mono-input"
                      value={moduleDigestSource.slot_id}
                      placeholder="例如: overview_boundaries"
                      onChange={(e) =>
                        onModuleDigestSourceChange({
                          ...moduleDigestSource,
                          slot_id: e.target.value.trim(),
                        })
                      }
                    />
                  </div>
                  <div className="code-archdoc-form-field">
                    <label className="code-archdoc-field-label">单模块摘要最大字符 (max_chars)</label>
                    <IntegerInput
                      className="code-archdoc-input"
                      min={100}
                      max={4000}
                      value={moduleDigestSource.max_chars ?? 600}
                      onChange={(next) =>
                        onModuleDigestSourceChange({
                          ...moduleDigestSource,
                          max_chars: next,
                        })
                      }
                    />
                  </div>
                </div>
            </div>

            {/* 3. verify_policy */}
            <div className="code-archdoc-blueprint-subsection">
              <div className="code-archdoc-field-label">Verifier 四重门禁策略 (verify_policy)</div>
              <div className="code-archdoc-blueprint-checkbox-grid">
                <label className="code-archdoc-checkbox-label">
                  <input
                    type="checkbox"
                    checked={verifyPolicy.strict_symbol_check}
                    onChange={(e) =>
                      onVerifyPolicyChange({
                        ...verifyPolicy,
                        strict_symbol_check: e.target.checked,
                      })
                    }
                  />
                  <span>严格符号校验 (strict_symbol_check)</span>
                </label>
                <label className="code-archdoc-checkbox-label">
                  <input
                    type="checkbox"
                    checked={verifyPolicy.require_mermaid}
                    onChange={(e) =>
                      onVerifyPolicyChange({
                        ...verifyPolicy,
                        require_mermaid: e.target.checked,
                      })
                    }
                  />
                  <span>强制包含 Mermaid 图 (require_mermaid)</span>
                </label>
                <span className="code-badge code-badge--success">
                  <ShieldCheck size={12} />
                  <span>Gate 4 明文凭据阻断：强制开启（不可关闭）</span>
                </span>
              </div>
              <div className="code-archdoc-form-grid">
                <div className="code-archdoc-form-field">
                  <label className="code-archdoc-field-label">Mermaid 节点上限 (max_mermaid_nodes)</label>
                  <IntegerInput
                    className="code-archdoc-input"
                    min={5}
                    max={100}
                    value={verifyPolicy.max_mermaid_nodes ?? 35}
                    onChange={(next) =>
                      onVerifyPolicyChange({
                        ...verifyPolicy,
                        max_mermaid_nodes: next,
                      })
                    }
                  />
                </div>
                <div className="code-archdoc-form-field">
                  <label className="code-archdoc-field-label">Mermaid 连边上限 (max_mermaid_edges)</label>
                  <IntegerInput
                    className="code-archdoc-input"
                    min={5}
                    max={200}
                    value={verifyPolicy.max_mermaid_edges ?? 60}
                    onChange={(next) =>
                      onVerifyPolicyChange({
                        ...verifyPolicy,
                        max_mermaid_edges: next,
                      })
                    }
                  />
                </div>
              </div>
            </div>

            {/* 4. scope_profile */}
            <div className="code-archdoc-blueprint-subsection">
              <div className="code-archdoc-field-label">沙箱扫描范围裁剪 (scope_profile)</div>
              <div className="code-archdoc-form-grid">
                <div className="code-archdoc-form-field">
                  <label className="code-archdoc-field-label">最大目录深度 (max_depth)</label>
                  <IntegerInput
                    className="code-archdoc-input"
                    min={1}
                    max={32}
                    value={scopeProfile.max_depth ?? 12}
                    onChange={(next) =>
                      onScopeProfileChange({
                        ...scopeProfile,
                        max_depth: next,
                      })
                    }
                  />
                </div>
                <div className="code-archdoc-form-field code-archdoc-form-field--checkbox">
                  <div className="code-archdoc-blueprint-checkbox-grid">
                    <label className="code-archdoc-checkbox-label">
                      <input
                        type="checkbox"
                        checked={scopeProfile.include_tests}
                        onChange={(e) =>
                          onScopeProfileChange({
                            ...scopeProfile,
                            include_tests: e.target.checked,
                          })
                        }
                      />
                      <span>包含测试文件 (include_tests)</span>
                    </label>
                    <label className="code-archdoc-checkbox-label">
                      <input
                        type="checkbox"
                        checked={Boolean(scopeProfile.include_legacy_docs)}
                        onChange={(e) =>
                          onScopeProfileChange({
                            ...scopeProfile,
                            include_legacy_docs: e.target.checked,
                          })
                        }
                      />
                      <span>包含历史文档 (include_legacy_docs)</span>
                    </label>
                  </div>
                </div>
                <div className="code-archdoc-form-field">
                  <label className="code-archdoc-field-label">包含 Glob 规则（每行一条，可选）</label>
                  <textarea
                    className="code-archdoc-textarea code-archdoc-mono-input"
                    rows={2}
                    value={includeGlobsText}
                    placeholder="例如: src/**"
                    onChange={(e) => {
                      const raw = e.target.value;
                      setIncludeGlobsDraft(raw);
                      onScopeProfileChange({
                        ...scopeProfile,
                        include_globs: parseLineListInput(raw),
                      });
                    }}
                    onBlur={() => setIncludeGlobsDraft(undefined)}
                  />
                </div>
                <div className="code-archdoc-form-field">
                  <label className="code-archdoc-field-label">排除 Glob 规则（每行一条，可选）</label>
                  <textarea
                    className="code-archdoc-textarea code-archdoc-mono-input"
                    rows={2}
                    value={excludeGlobsText}
                    placeholder="例如: third_party/**"
                    onChange={(e) => {
                      const raw = e.target.value;
                      setExcludeGlobsDraft(raw);
                      onScopeProfileChange({
                        ...scopeProfile,
                        exclude_globs: parseLineListInput(raw),
                      });
                    }}
                    onBlur={() => setExcludeGlobsDraft(undefined)}
                  />
                </div>
              </div>
            </div>
          </div>
        )}
      </div>
    </div>
  );
};

export default DocTypePolicyPanel;
