import React, { useCallback, useEffect, useState } from 'react';
import {
  Activity,
  CheckCircle2,
  GitBranch,
  HardDrive,
  KeyRound,
  Loader2,
  Plus,
  RefreshCw,
  Trash2,
} from 'lucide-react';
import { EmptyState, Modal, useConfirm, useToast } from '@code/common';
import { getAdminStorageStats, triggerAdminStorageReap } from '../api/admin';
import {
  deleteRepoGitAuth,
  getGitAuthOverview,
  listCandidateDocRepos,
  testRepoGitAuth,
  upsertRepoGitAuth,
} from '../api/docRepos';
import { useModuleUser } from '../context/ModuleUserContext';
import type {
  CandidateDocRepoVO,
  GitAuthOverviewVO,
  ReapResultVO,
  RepoGitAuthVO,
  StorageStatsVO,
} from '../types';
import { formatApiError } from '../utils/errorMessages';
import './AdminOpsPage.css';

function calcUsagePercent(usedMB: number, maxMB: number): number {
  if (maxMB <= 0) return 0;
  return Math.min(100, Math.round((usedMB / maxMB) * 100));
}

function progressModifierClass(pct: number): string {
  if (pct >= 90) return 'code-archdoc-ops-quota-fill--danger';
  if (pct >= 75) return 'code-archdoc-ops-quota-fill--warn';
  return '';
}

export const AdminOpsPage: React.FC = () => {
  const { user } = useModuleUser();
  const confirm = useConfirm();
  const { showToast } = useToast();

  const [loading, setLoading] = useState<boolean>(true);
  const [reaping, setReaping] = useState<boolean>(false);
  const [stats, setStats] = useState<StorageStatsVO | null>(null);
  const [lastReapResult, setLastReapResult] = useState<ReapResultVO | null>(null);

  // ADR-12 双轨 Git 写凭据管理状态
  const [gitAuthOverview, setGitAuthOverview] = useState<GitAuthOverviewVO | null>(null);
  const [candidateRepos, setCandidateRepos] = useState<CandidateDocRepoVO[]>([]);
  const [authModalOpen, setAuthModalOpen] = useState<boolean>(false);
  const [editingRepoId, setEditingRepoId] = useState<string>('');
  const [authBaseUrl, setAuthBaseUrl] = useState<string>('');
  const [authProjectId, setAuthProjectId] = useState<string>('');
  const [authToken, setAuthToken] = useState<string>('');
  const [authNote, setAuthNote] = useState<string>('');
  const [authEnabled, setAuthEnabled] = useState<boolean>(true);
  const [savingAuth, setSavingAuth] = useState<boolean>(false);
  const [testingRepoId, setTestingRepoId] = useState<number | null>(null);

  const loadGitAuth = useCallback(async () => {
    try {
      const [ov, repos] = await Promise.all([getGitAuthOverview(), listCandidateDocRepos()]);
      setGitAuthOverview(ov);
      setCandidateRepos(repos);
    } catch (err: unknown) {
      showToast(formatApiError(err, '加载 Git 写授权配置失败').message, 'error');
    }
  }, [showToast]);

  const loadStats = useCallback(async () => {
    setLoading(true);
    try {
      const res = await getAdminStorageStats();
      setStats(res);
    } catch (err: unknown) {
      showToast(formatApiError(err, '加载运行与存储运维状态失败').message, 'error');
    } finally {
      setLoading(false);
    }
  }, [showToast]);

  useEffect(() => {
    if (!user?.is_module_admin) return;
    void loadStats();
    void loadGitAuth();
  }, [user?.is_module_admin, loadStats, loadGitAuth]);

  const openCreateAuthModal = () => {
    setEditingRepoId('');
    setAuthBaseUrl('');
    setAuthProjectId('');
    setAuthToken('');
    setAuthNote('');
    setAuthEnabled(true);
    setAuthModalOpen(true);
  };

  const openEditAuthModal = (item: RepoGitAuthVO) => {
    setEditingRepoId(String(item.repo_id));
    setAuthBaseUrl(item.base_url_override);
    setAuthProjectId(item.project_id_override);
    setAuthToken('');
    setAuthNote(item.auth_note);
    setAuthEnabled(item.is_enabled);
    setAuthModalOpen(true);
  };

  const handleSaveRepoAuth = async (e: React.FormEvent) => {
    e.preventDefault();
    const numericId = Number.parseInt(editingRepoId, 10);
    if (!numericId || numericId <= 0) {
      showToast('请选择要绑定独立授权的仓库', 'warning');
      return;
    }
    setSavingAuth(true);
    try {
      await upsertRepoGitAuth(numericId, {
        base_url_override: authBaseUrl.trim(),
        project_id_override: authProjectId.trim(),
        token: authToken.trim(),
        auth_note: authNote.trim(),
        is_enabled: authEnabled,
      });
      showToast('仓库级 CodeArts 写授权已加密保存', 'success');
      setAuthModalOpen(false);
      await loadGitAuth();
    } catch (err: unknown) {
      showToast(formatApiError(err, '保存仓库 Git 授权失败').message, 'error');
    } finally {
      setSavingAuth(false);
    }
  };

  const handleTestRepoAuth = async (repoId: number) => {
    setTestingRepoId(repoId);
    try {
      const res = await testRepoGitAuth(repoId);
      if (res.reachable) {
        showToast(
          `连通正常（来源：${res.auth_source === 'repo_override' ? '仓库独立授权' : '平台统一授权'}）`,
          'success',
        );
      } else {
        showToast(res.error_message || '鉴权或网络探测失败', 'error');
      }
    } catch (err: unknown) {
      showToast(formatApiError(err, '探测 Git 授权失败').message, 'error');
    } finally {
      setTestingRepoId(null);
    }
  };

  const handleDeleteRepoAuth = async (repoId: number, repoName: string) => {
    const ok = await confirm({
      title: '移除仓库独立写授权',
      content: `移除后仓库「${repoName}」将回退使用平台统一默认 CodeArts Token，是否继续？`,
      confirmText: '确认移除',
      type: 'warning',
    });
    if (!ok) return;
    try {
      await deleteRepoGitAuth(repoId);
      showToast('已移除仓库独立授权', 'success');
      await loadGitAuth();
    } catch (err: unknown) {
      showToast(formatApiError(err, '移除仓库 Git 授权失败').message, 'error');
    }
  };

  const handleManualReap = async () => {
    const ok = await confirm({
      title: '执行存储空间 LRU 回收',
      content:
        '按最近最少使用顺序回收冗余 Git 沙箱与 Code IR 压缩分片，过程中将自动跳过存在活跃 Task 租约的工作目录。是否继续？',
      confirmText: '立即回收',
      type: 'warning',
    });
    if (!ok) return;

    setReaping(true);
    try {
      const res = await triggerAdminStorageReap();
      setLastReapResult(res);
      const freedMB = (res.freed_bytes / (1024 * 1024)).toFixed(1);
      showToast(
        `已完成 LRU 配额回收：沙箱 ${res.reaped_sandboxes} 个、IR 分片 ${res.reaped_ir_facets} 个，释放 ${freedMB} MB`,
        'success',
      );
      await loadStats();
    } catch (err: unknown) {
      showToast(formatApiError(err, '执行存储空间 LRU 回收失败').message, 'error');
    } finally {
      setReaping(false);
    }
  };

  if (!user?.is_module_admin) {
    return (
      <div className="code-archdoc-workspace">
        <EmptyState
          type="permission"
          title="需要模块管理员权限 (archdoc_admin)"
          description="本地存储配额治理与双优先级调度态势仅对 archdoc_admin 或 super_admin 管理员开放。"
        />
      </div>
    );
  }

  return (
    <div className="code-archdoc-workspace">
      <div className="code-archdoc-page-header">
        <div>
          <h1 className="code-archdoc-page-title">运行与存储运维</h1>
          <p className="code-archdoc-page-subtitle">
            统一监控本地 Git 只读沙箱、Code IR 压缩分片缓存、已发布文档目录占用与双优先级调度队列实时态势。
          </p>
        </div>

        <div className="code-archdoc-ops-head-actions">
          <button
            type="button"
            className="btn btn-secondary"
            disabled={loading || reaping}
            onClick={() => void loadStats()}
          >
            <RefreshCw size={14} className={loading ? 'code-archdoc-spin' : ''} />
            <span>刷新状态</span>
          </button>
          <button
            type="button"
            className="btn btn-primary"
            disabled={loading || reaping}
            onClick={() => void handleManualReap()}
          >
            {reaping ? (
              <Loader2 size={14} className="code-archdoc-spin" />
            ) : (
              <Trash2 size={14} />
            )}
            <span>{reaping ? '回收中...' : '执行 LRU 回收'}</span>
          </button>
        </div>
      </div>

      {lastReapResult && (
        <div className="code-archdoc-alert code-archdoc-alert--success">
          <CheckCircle2 size={16} />
          <span>
            最近一次手动回收完成：清理沙箱 {lastReapResult.reaped_sandboxes} 个、IR 分片{' '}
            {lastReapResult.reaped_ir_facets} 个，共释放{' '}
            {(lastReapResult.freed_bytes / (1024 * 1024)).toFixed(1)} MB（跳过受保护活跃租约{' '}
            {lastReapResult.skipped_active_leases} 个）。
          </span>
        </div>
      )}

      {loading ? (
        <div className="code-archdoc-loading">
          <Loader2 size={18} className="code-archdoc-spin" />
          <span>正在采集运行态配额与调度态势...</span>
        </div>
      ) : !stats ? (
        <EmptyState
          title="暂未获取到运维态指标"
          description="请点击右上角「刷新状态」重试。"
        />
      ) : (
        <div className="code-archdoc-ops-grid">
          <div className="code-card code-archdoc-ops-panel">
            <div className="code-archdoc-ops-panel-head">
              <h2 className="code-archdoc-ops-panel-title">
                <HardDrive size={17} />
                <span>受控存储配额治理</span>
              </h2>
              <span className="code-badge code-badge--muted">LRU 水位 90% → 75%</span>
            </div>

            <div className="code-archdoc-ops-quota-list">
              {(() => {
                const sbPct = calcUsagePercent(stats.sandbox.used_mb, stats.sandbox.max_mb);
                const irPct = calcUsagePercent(stats.ir_cache.used_mb, stats.ir_cache.max_mb);
                return (
                  <>
                    <div className="code-archdoc-ops-quota-item">
                      <div className="code-archdoc-ops-quota-top">
                        <span className="code-archdoc-ops-quota-name">
                          Git 只读沙箱 (sandbox_dir)
                        </span>
                        <span className="code-archdoc-ops-quota-num">
                          {stats.sandbox.used_mb} MB / {stats.sandbox.max_mb} MB ({sbPct}%)
                        </span>
                      </div>
                      <div className="code-archdoc-ops-quota-track">
                        <div
                          className={`code-archdoc-ops-quota-fill ${progressModifierClass(sbPct)}`}
                          style={{ width: `${Math.max(sbPct, 2)}%` }}
                        />
                      </div>
                      <div className="code-archdoc-ops-quota-meta">
                        <span>本地缓存仓库：{stats.sandbox.repo_count} 个</span>
                        <span>活跃租约保护：{stats.sandbox.active_leases} 个</span>
                      </div>
                    </div>

                    <div className="code-archdoc-ops-quota-item">
                      <div className="code-archdoc-ops-quota-top">
                        <span className="code-archdoc-ops-quota-name">
                          Code IR 压缩分片缓存 (ir_cache)
                        </span>
                        <span className="code-archdoc-ops-quota-num">
                          {stats.ir_cache.used_mb} MB / {stats.ir_cache.max_mb} MB ({irPct}%)
                        </span>
                      </div>
                      <div className="code-archdoc-ops-quota-track">
                        <div
                          className={`code-archdoc-ops-quota-fill ${progressModifierClass(irPct)}`}
                          style={{ width: `${Math.max(irPct, 2)}%` }}
                        />
                      </div>
                      <div className="code-archdoc-ops-quota-meta">
                        <span>活跃分片：{stats.ir_cache.facet_count} 个</span>
                        <span>已 LRU 回收：{stats.ir_cache.evicted_count} 个</span>
                      </div>
                    </div>

                    <div className="code-archdoc-ops-quota-item">
                      <div className="code-archdoc-ops-quota-top">
                        <span className="code-archdoc-ops-quota-name">
                          已发布 Markdown 落盘 (publish_dir)
                        </span>
                        <span className="code-archdoc-ops-quota-num">
                          {stats.publish_dir.published_files} 篇 · {stats.publish_dir.used_mb} MB
                        </span>
                      </div>
                      <div className="code-archdoc-ops-quota-meta">
                        <span>仅持久化已发布定稿快照与目录索引（staging 同文件系统原子替换）</span>
                      </div>
                    </div>
                  </>
                );
              })()}
            </div>
          </div>

          <div className="code-card code-archdoc-ops-panel">
            <div className="code-archdoc-ops-panel-head">
              <h2 className="code-archdoc-ops-panel-title">
                <Activity size={17} />
                <span>双优先级调度队列与并发态势</span>
              </h2>
              <span className="code-badge code-badge--primary">4:1 WFQ 防饥饿</span>
            </div>

            <div className="code-archdoc-ops-kv-grid">
              <div className="code-archdoc-ops-kv-cell">
                <span className="code-archdoc-ops-kv-label">运行中 LLM 并发调用</span>
                <span className="code-archdoc-ops-kv-val code-archdoc-mono">
                  {stats.scheduler.running_llm_calls} / {stats.scheduler.max_concurrency}
                </span>
                <span className="code-archdoc-ops-kv-hint">受全局并发信号量严格限流</span>
              </div>

              <div className="code-archdoc-ops-kv-cell">
                <span className="code-archdoc-ops-kv-label">活跃沙箱租约</span>
                <span className="code-archdoc-ops-kv-val code-archdoc-mono">
                  {stats.sandbox.active_leases}
                </span>
                <span className="code-archdoc-ops-kv-hint">租约期间免受 LRU 误删</span>
              </div>

              <div className="code-archdoc-ops-kv-cell">
                <span className="code-archdoc-ops-kv-label">高优交互队列 (HighQ)</span>
                <span className="code-archdoc-ops-kv-val code-archdoc-mono">
                  {stats.scheduler.interactive_queue_len} 排队中
                </span>
                <span className="code-archdoc-ops-kv-hint">承接前端手动生成与 Chat 精修</span>
              </div>

              <div className="code-archdoc-ops-kv-cell">
                <span className="code-archdoc-ops-kv-label">低优批量队列 (LowQ)</span>
                <span className="code-archdoc-ops-kv-val code-archdoc-mono">
                  {stats.scheduler.batch_queue_len} 排队中
                </span>
                <span className="code-archdoc-ops-kv-hint">承接后台轮询漂移保鲜任务</span>
              </div>
            </div>

            <div className="code-archdoc-ops-note">
              调度器按 <strong>HighQ : LowQ = 4 : 1</strong> 加权公平调度，确保后台仓库轮询保鲜任务不会阻塞开发者的交互式文档生成与局部精修；LRU 回收默认在容量达到配额 90% 时自动触发并回落至 75%。
            </div>
          </div>

          <div className="code-card code-archdoc-ops-panel code-archdoc-ops-panel--full">
            <div className="code-archdoc-ops-panel-head">
              <h2 className="code-archdoc-ops-panel-title">
                <KeyRound size={17} />
                <span>Git 平台与仓库级写授权（双轨 CodeArts Token）</span>
              </h2>
              <button
                type="button"
                className="btn btn-primary btn-small"
                onClick={openCreateAuthModal}
              >
                <Plus size={14} />
                <span>新增仓库独立授权</span>
              </button>
            </div>

            <div className="code-archdoc-ops-note">
              <strong>平台统一默认凭据：</strong>
              {gitAuthOverview?.platform_configured ? (
                <>
                  <span className="code-badge code-badge--success">已配置</span>{' '}
                  <code>{gitAuthOverview.platform_base_url}</code> · Token{' '}
                  <code>{gitAuthOverview.platform_token_masked}</code>
                </>
              ) : (
                <>
                  <span className="code-badge code-badge--warning">未配置</span>{' '}
                  可通过环境变量 <code>CODEARTS_BASE_URL</code> / <code>CODEARTS_TOKEN</code> 注入统一默认授权；仓库级独立授权优先级更高且采用 AES-256-GCM 密文落库。
                </>
              )}
            </div>

            {!gitAuthOverview?.repo_overrides?.length ? (
              <div className="text-muted">暂无仓库级独立授权覆盖（所有仓库默认回退使用平台统一凭据）。</div>
            ) : (
              <div className="code-archdoc-ops-auth-table-wrap">
                <table className="code-table">
                  <thead>
                    <tr>
                      <th>仓库名称</th>
                      <th>Project ID</th>
                      <th>独立令牌（脱敏）</th>
                      <th>状态</th>
                      <th>备注</th>
                      <th>操作</th>
                    </tr>
                  </thead>
                  <tbody>
                    {gitAuthOverview.repo_overrides.map((item) => (
                      <tr key={item.id}>
                        <td>
                          <span className="flex-center gap-xs">
                            <GitBranch size={13} />
                            <strong>{item.repo_name || `#${item.repo_id}`}</strong>
                          </span>
                        </td>
                        <td>
                          <code>{item.project_id_override || item.project_id || '-'}</code>
                        </td>
                        <td>
                          <code>{item.token_masked || '沿用平台默认'}</code>
                        </td>
                        <td>
                          <span
                            className={`code-badge ${
                              item.is_enabled ? 'code-badge--success' : 'code-badge--muted'
                            }`}
                          >
                            {item.is_enabled ? '已启用' : '已停用'}
                          </span>
                        </td>
                        <td>{item.auth_note || '-'}</td>
                        <td>
                          <div className="flex-center gap-xs">
                            <button
                              type="button"
                              className="btn btn-secondary btn-small"
                              disabled={testingRepoId === item.repo_id}
                              onClick={() => void handleTestRepoAuth(item.repo_id)}
                            >
                              {testingRepoId === item.repo_id ? '探测中...' : '测试'}
                            </button>
                            <button
                              type="button"
                              className="btn btn-secondary btn-small"
                              onClick={() => openEditAuthModal(item)}
                            >
                              编辑
                            </button>
                            <button
                              type="button"
                              className="btn btn-text btn-small code-archdoc-danger-text"
                              onClick={() => void handleDeleteRepoAuth(item.repo_id, item.repo_name)}
                            >
                              移除
                            </button>
                          </div>
                        </td>
                      </tr>
                    ))}
                  </tbody>
                </table>
              </div>
            )}
          </div>
        </div>
      )}

      <Modal
        open={authModalOpen}
        onClose={() => setAuthModalOpen(false)}
        width="520px"
        destroyOnClose
        title="配置仓库级独立 CodeArts 写授权"
        footer={
          <div className="flex-center gap-sm">
            <button
              type="button"
              className="btn btn-secondary"
              disabled={savingAuth}
              onClick={() => setAuthModalOpen(false)}
            >
              取消
            </button>
            <button
              type="submit"
              form="repo-git-auth-form"
              className="btn btn-primary"
              disabled={savingAuth}
            >
              {savingAuth && <Loader2 size={14} className="code-archdoc-spin" />}
              <span>加密保存</span>
            </button>
          </div>
        }
      >
        <form
          id="repo-git-auth-form"
          className="code-archdoc-docrepo-form"
          onSubmit={(e) => void handleSaveRepoAuth(e)}
        >
          <div className="code-archdoc-form-field">
            <label className="code-archdoc-form-label" htmlFor="git-auth-repo">
              目标代码仓
            </label>
            <select
              id="git-auth-repo"
              className="code-select code-archdoc-form-select"
              value={editingRepoId}
              onChange={(e) => setEditingRepoId(e.target.value)}
              disabled={savingAuth}
              required
            >
              <option value="">请选择代码仓</option>
              {candidateRepos.map((repo) => (
                <option key={repo.id} value={String(repo.id)}>
                  {repo.name} {repo.is_docs_only ? '(纯文档仓)' : ''}
                </option>
              ))}
            </select>
          </div>

          <div className="code-archdoc-form-field">
            <label className="code-archdoc-form-label" htmlFor="git-auth-token">
              独立 PRIVATE-TOKEN（留空表示保留原密文）
            </label>
            <input
              id="git-auth-token"
              type="password"
              className="code-input"
              placeholder="输入新 Token（保存后仅脱敏展示）"
              value={authToken}
              onChange={(e) => setAuthToken(e.target.value)}
              disabled={savingAuth}
            />
          </div>

          <div className="code-archdoc-form-row">
            <div className="code-archdoc-form-field">
              <label className="code-archdoc-form-label" htmlFor="git-auth-project">
                Project ID 覆盖（可选）
              </label>
              <input
                id="git-auth-project"
                type="text"
                className="code-input"
                placeholder="默认读取仓库台账 project_id"
                value={authProjectId}
                onChange={(e) => setAuthProjectId(e.target.value)}
                disabled={savingAuth}
              />
            </div>
            <div className="code-archdoc-form-field">
              <label className="code-archdoc-form-label" htmlFor="git-auth-base">
                API Base URL 覆盖（可选）
              </label>
              <input
                id="git-auth-base"
                type="text"
                className="code-input"
                placeholder="默认沿用平台 CODEARTS_BASE_URL"
                value={authBaseUrl}
                onChange={(e) => setAuthBaseUrl(e.target.value)}
                disabled={savingAuth}
              />
            </div>
          </div>

          <div className="code-archdoc-form-field">
            <label className="code-archdoc-form-label" htmlFor="git-auth-note">
              授权备注（可选）
            </label>
            <input
              id="git-auth-note"
              type="text"
              className="code-input"
              placeholder="如：产品 A 文档仓专用 Bot"
              value={authNote}
              onChange={(e) => setAuthNote(e.target.value)}
              disabled={savingAuth}
            />
          </div>

          <label className="code-archdoc-checkbox-row">
            <input
              type="checkbox"
              checked={authEnabled}
              onChange={(e) => setAuthEnabled(e.target.checked)}
              disabled={savingAuth}
            />
            <span>启用此仓库独立授权（停用时自动回退平台统一默认授权）</span>
          </label>
        </form>
      </Modal>
    </div>
  );
};

export default AdminOpsPage;
