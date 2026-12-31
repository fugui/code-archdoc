import React, { useCallback, useEffect, useMemo, useState } from 'react';
import {
  AlertTriangle,
  CheckCircle2,
  Cpu,
  Loader2,
  RefreshCw,
  RotateCw,
  Save,
  Star,
} from 'lucide-react';
import { EmptyState, StatusTag, useToast } from '@code/common';
import {
  getOpenCodeModels,
  reloadOpenCodeModels,
  setOpenCodeDefaultModel,
} from '../api/opencode';
import { useModuleUser } from '../context/ModuleUserContext';
import type { OpenCodeAvailableModelVO, OpenCodeModelCatalogVO } from '../types';
import { formatApiError } from '../utils/errorMessages';
import './AdminLLMConfigPage.css';

function formatContextLimit(tokens?: number): string {
  if (!tokens || tokens <= 0) return '-';
  if (tokens >= 1000000) {
    const val = tokens / 1000000;
    return `${Number.isInteger(val) ? val : val.toFixed(1)}M`;
  }
  if (tokens >= 1000) {
    return `${Math.round(tokens / 1000)}k`;
  }
  return String(tokens);
}

export const AdminLLMConfigPage: React.FC = () => {
  const { user } = useModuleUser();
  const { showToast } = useToast();

  const [loading, setLoading] = useState<boolean>(true);
  const [reloading, setReloading] = useState<boolean>(false);
  const [saving, setSaving] = useState<boolean>(false);
  const [catalog, setCatalog] = useState<OpenCodeModelCatalogVO | null>(null);
  const [selectedDefault, setSelectedDefault] = useState<string>('');

  const applyCatalog = useCallback((next: OpenCodeModelCatalogVO) => {
    setCatalog(next);
    setSelectedDefault(next.configured_default || '');
  }, []);

  const loadData = useCallback(async () => {
    setLoading(true);
    try {
      const next = await getOpenCodeModels();
      applyCatalog(next);
    } catch (err: unknown) {
      showToast(formatApiError(err, '加载 OpenCode 可用模型列表失败').message, 'error');
    } finally {
      setLoading(false);
    }
  }, [applyCatalog, showToast]);

  useEffect(() => {
    if (!user?.is_module_admin) return;
    void loadData();
  }, [user?.is_module_admin, loadData]);

  const handleSaveDefault = async (targetModel: string) => {
    setSaving(true);
    try {
      const next = await setOpenCodeDefaultModel(targetModel);
      applyCatalog(next);
      showToast(
        targetModel
          ? `已将平台默认模型切换为 ${targetModel}`
          : '已恢复为跟随宿主机 opencode.json 默认模型',
        'success',
      );
    } catch (err: unknown) {
      showToast(formatApiError(err, '保存默认模型失败').message, 'error');
    } finally {
      setSaving(false);
    }
  };

  const handleReload = async () => {
    setReloading(true);
    try {
      const next = await reloadOpenCodeModels();
      applyCatalog(next);
      showToast(`已重载 OpenCode 运行时，探测到 ${next.models.length} 个可用模型`, 'success');
    } catch (err: unknown) {
      showToast(formatApiError(err, '重载 OpenCode 运行时失败').message, 'error');
    } finally {
      setReloading(false);
    }
  };

  const models: OpenCodeAvailableModelVO[] = useMemo(
    () => catalog?.models ?? [],
    [catalog],
  );
  const hasDirtyDefault = (catalog?.configured_default || '') !== selectedDefault;

  const groupedCount = useMemo(() => {
    const providers = new Set(models.map((m) => m.provider_id));
    return providers.size;
  }, [models]);

  if (!user?.is_module_admin) {
    return (
      <div className="code-archdoc-page">
        <div className="code-card code-archdoc-llm-empty-card">
          <EmptyState
            title="无管理员访问权限"
            description="OpenCode 模型配置仅限平台或模块管理员访问。"
          />
        </div>
      </div>
    );
  }

  return (
    <div className="code-archdoc-page">
      <div className="code-archdoc-page-header">
        <div>
          <h1 className="code-archdoc-page-title">OpenCode 模型配置</h1>
          <p className="code-archdoc-page-subtitle">
            直接复用宿主机 <code>~/.config/opencode/opencode.json</code> 与 <code>auth.json</code> 的供应商配置，在此选择平台默认模型；未单独指定时自动跟随系统默认。
          </p>
        </div>

        <div className="code-archdoc-llm-head-actions">
          <button
            type="button"
            className="btn btn-secondary"
            disabled={loading || reloading}
            onClick={() => void loadData()}
          >
            <RefreshCw size={14} className={loading ? 'code-archdoc-spin' : undefined} />
            <span>刷新列表</span>
          </button>
          <button
            type="button"
            className="btn btn-primary"
            disabled={reloading || loading}
            onClick={() => void handleReload()}
          >
            <RotateCw size={14} className={reloading ? 'code-archdoc-spin' : undefined} />
            <span>{reloading ? '重载中...' : '重载模型列表'}</span>
          </button>
        </div>
      </div>

      {catalog && !catalog.available && (
        <div className="code-card code-archdoc-inline-alert code-archdoc-inline-alert--warning">
          <AlertTriangle size={16} />
          <span>
            OpenCode 运行时当前不可用：{catalog.reason || '请确认宿主机已安装 opencode 且服务正常运行'}
          </span>
        </div>
      )}

      <div className="code-card code-archdoc-llm-card code-archdoc-llm-card--default">
        <div className="code-archdoc-llm-card-head">
          <div className="code-archdoc-llm-card-title-group">
            <Cpu size={16} />
            <h2 className="code-archdoc-llm-card-name">全局默认模型</h2>
          </div>
          <div className="code-archdoc-llm-card-statuses">
            {catalog?.available ? (
              <StatusTag status="success" text="OpenCode 在线" />
            ) : (
              <StatusTag status="failed" text="OpenCode 离线" />
            )}
            <StatusTag
              status="neutral"
              text={`${groupedCount} 个供应商 · ${models.length} 个模型`}
            />
          </div>
        </div>

        <div className="code-archdoc-llm-kv">
          <div className="code-archdoc-llm-kv-item">
            <span className="code-archdoc-llm-kv-label">宿主机 opencode.json 默认模型</span>
            <span className="code-archdoc-llm-kv-val code-archdoc-mono">
              {catalog?.system_default || '未在 opencode.json 中指定'}
            </span>
          </div>
          <div className="code-archdoc-llm-kv-item">
            <span className="code-archdoc-llm-kv-label">当前平台生效默认模型</span>
            <span className="code-archdoc-llm-kv-val code-archdoc-mono">
              {catalog?.effective_default || '未指定（将交由 OpenCode 自动决定）'}
            </span>
          </div>
        </div>

        <div className="code-archdoc-llm-default-row">
          <select
            className="code-archdoc-select"
            aria-label="选择平台默认模型"
            value={selectedDefault}
            disabled={loading || saving}
            onChange={(e) => setSelectedDefault(e.target.value)}
          >
            <option value="">
              跟随宿主机 opencode.json 默认
              {catalog?.system_default ? `（${catalog.system_default}）` : ''}
            </option>
            {models.map((m) => (
              <option key={m.id} value={m.id}>
                {m.id}
                {m.name && m.name !== m.model_id ? ` — ${m.name}` : ''}
                {m.is_default ? '（系统默认）' : ''}
              </option>
            ))}
            {selectedDefault && !models.some((m) => m.id === selectedDefault) && (
              <option value={selectedDefault}>
                {selectedDefault}（当前未在探测列表中）
              </option>
            )}
          </select>

          <button
            type="button"
            className="btn btn-primary"
            disabled={saving || loading || !hasDirtyDefault}
            onClick={() => void handleSaveDefault(selectedDefault)}
          >
            {saving ? (
              <Loader2 size={14} className="code-archdoc-spin" />
            ) : (
              <Save size={14} />
            )}
            <span>{saving ? '保存中...' : '保存默认模型'}</span>
          </button>
        </div>

        <span className="code-archdoc-field-hint">
          供应商地址、API Key 与模型列表请在宿主机 <code>~/.config/opencode/opencode.json</code> 中维护；修改后点击右上角「重载模型列表」即可生效。模型选择优先级：任务当次选择 &gt; 文档类型指定 &gt; 平台默认 &gt; 宿主机默认。
        </span>
      </div>

      {loading ? (
        <div className="code-card code-archdoc-llm-empty-card">
          <Loader2 size={20} className="code-archdoc-spin" />
          <span className="text-muted">正在从 OpenCode 读取可用模型清单...</span>
        </div>
      ) : models.length === 0 ? (
        <div className="code-card code-archdoc-llm-empty-card">
          <EmptyState
            title="暂未探测到可用对话模型"
            description="请确认宿主机 ~/.config/opencode/opencode.json 与 auth.json 已配置可用模型，然后点击「重载模型列表」。"
          />
        </div>
      ) : (
        <div className="code-archdoc-llm-grid">
          {models.map((m) => {
            const isPlatformDefault = catalog?.configured_default === m.id;
            const isEffectiveDefault = catalog?.effective_default === m.id;
            return (
              <div
                key={m.id}
                className={`code-card code-archdoc-llm-card ${
                  isEffectiveDefault ? 'code-archdoc-llm-card--default' : ''
                }`}
              >
                <div className="code-archdoc-llm-card-head">
                  <div className="code-archdoc-llm-card-title-group">
                    <Cpu size={15} />
                    <h3 className="code-archdoc-llm-card-name">{m.name || m.model_id}</h3>
                  </div>
                  <div className="code-archdoc-llm-card-statuses">
                    {isPlatformDefault && <StatusTag status="success" text="平台默认" />}
                    {!isPlatformDefault && m.is_default && (
                      <StatusTag status="queued" text="系统默认" />
                    )}
                    {isEffectiveDefault && (
                      <StatusTag status="success" text="当前生效" />
                    )}
                  </div>
                </div>

                <div className="code-archdoc-llm-kv">
                  <div className="code-archdoc-llm-kv-item code-archdoc-llm-kv-item--full">
                    <span className="code-archdoc-llm-kv-label">OpenCode 模型标识</span>
                    <span className="code-archdoc-llm-kv-val code-archdoc-mono">{m.id}</span>
                  </div>
                  <div className="code-archdoc-llm-kv-item">
                    <span className="code-archdoc-llm-kv-label">供应商</span>
                    <span className="code-archdoc-llm-kv-val code-archdoc-mono">
                      {m.provider_id}
                    </span>
                  </div>
                  <div className="code-archdoc-llm-kv-item">
                    <span className="code-archdoc-llm-kv-label">上下文 / 输出窗口</span>
                    <span className="code-archdoc-llm-kv-val">
                      {formatContextLimit(m.context_limit)} / {formatContextLimit(m.output_limit)}
                    </span>
                  </div>
                </div>

                <div className="code-archdoc-llm-card-actions">
                  {isPlatformDefault ? (
                    <span className="code-archdoc-llm-current-hint">
                      <CheckCircle2 size={14} /> 已设为平台默认
                    </span>
                  ) : (
                    <button
                      type="button"
                      className="btn btn-secondary btn-small"
                      disabled={saving}
                      onClick={() => void handleSaveDefault(m.id)}
                    >
                      <Star size={13} />
                      <span>设为平台默认</span>
                    </button>
                  )}
                </div>
              </div>
            );
          })}
        </div>
      )}
    </div>
  );
};

export default AdminLLMConfigPage;
