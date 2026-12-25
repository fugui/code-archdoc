import type {
  CandidateDocRepoVO,
  DocRepoRole,
  DocRepoSyncMode,
  DocRepoSyncResultVO,
  EffectiveDocRepoVO,
  GitAuthOverviewVO,
  GitAuthTestResultVO,
  RefDocScopeLevel,
  RepoGitAuthVO,
  ScopeDocRepoBindingVO,
  SubmitRefDocMRResultVO,
} from '../types';
import { apiRequest } from './client';

export interface UpsertScopeDocRepoPayload {
  scope_level: RefDocScopeLevel;
  arch_element_id?: number;
  repo_id: number;
  doc_root_path?: string;
  branch?: string;
  sync_mode?: DocRepoSyncMode;
  repo_role?: DocRepoRole;
  auto_index?: boolean;
}

export interface UpsertRepoGitAuthPayload {
  base_url_override?: string;
  project_id_override?: string;
  token?: string;
  clear_token?: boolean;
  auth_note?: string;
  is_enabled?: boolean;
}

export interface SubmitRefDocMRPayload {
  content_md?: string;
  target_path?: string;
  target_branch?: string;
  commit_message?: string;
  mr_title?: string;
  mr_description?: string;
  file_action?: 'auto' | 'create' | 'update';
  redact_and_save?: boolean;
  save_local_draft?: boolean;
}

export async function listScopeDocRepos(): Promise<ScopeDocRepoBindingVO[]> {
  const data = await apiRequest<{ items: ScopeDocRepoBindingVO[] }>('/api/doc-repos');
  return data.items ?? [];
}

export async function getEffectiveDocRepo(params: {
  scope_level: RefDocScopeLevel;
  arch_element_id?: number;
}): Promise<EffectiveDocRepoVO> {
  const qs = new URLSearchParams();
  qs.set('scope_level', params.scope_level);
  if (params.arch_element_id) qs.set('arch_element_id', String(params.arch_element_id));
  return apiRequest<EffectiveDocRepoVO>(`/api/doc-repos/effective?${qs.toString()}`);
}

export async function listCandidateDocRepos(search?: string): Promise<CandidateDocRepoVO[]> {
  const qs = search?.trim() ? `?search=${encodeURIComponent(search.trim())}` : '';
  const data = await apiRequest<{ items: CandidateDocRepoVO[] }>(`/api/doc-repos/candidates${qs}`);
  return data.items ?? [];
}

export async function upsertScopeDocRepo(
  payload: UpsertScopeDocRepoPayload,
): Promise<ScopeDocRepoBindingVO> {
  return apiRequest<ScopeDocRepoBindingVO>('/api/doc-repos/binding', {
    method: 'PUT',
    body: JSON.stringify(payload),
  });
}

export async function deleteScopeDocRepo(params: {
  scope_level: RefDocScopeLevel;
  arch_element_id?: number;
}): Promise<{ deleted: boolean; scope_key: string }> {
  const qs = new URLSearchParams();
  qs.set('scope_level', params.scope_level);
  if (params.arch_element_id) qs.set('arch_element_id', String(params.arch_element_id));
  return apiRequest<{ deleted: boolean; scope_key: string }>(
    `/api/doc-repos/binding?${qs.toString()}`,
    { method: 'DELETE' },
  );
}

export async function syncScopeDocRepo(payload: {
  scope_level: RefDocScopeLevel;
  arch_element_id?: number;
}): Promise<DocRepoSyncResultVO> {
  return apiRequest<DocRepoSyncResultVO>('/api/doc-repos/sync', {
    method: 'POST',
    body: JSON.stringify(payload),
  });
}

export async function getGitAuthOverview(): Promise<GitAuthOverviewVO> {
  return apiRequest<GitAuthOverviewVO>('/api/git-auth/repos');
}

export async function upsertRepoGitAuth(
  repoId: number,
  payload: UpsertRepoGitAuthPayload,
): Promise<RepoGitAuthVO> {
  return apiRequest<RepoGitAuthVO>(`/api/git-auth/repos/${repoId}`, {
    method: 'PUT',
    body: JSON.stringify(payload),
  });
}

export async function deleteRepoGitAuth(
  repoId: number,
): Promise<{ deleted: boolean; repo_id: number }> {
  return apiRequest<{ deleted: boolean; repo_id: number }>(`/api/git-auth/repos/${repoId}`, {
    method: 'DELETE',
  });
}

export async function testRepoGitAuth(repoId: number): Promise<GitAuthTestResultVO> {
  return apiRequest<GitAuthTestResultVO>(`/api/git-auth/repos/${repoId}/test`, {
    method: 'POST',
  });
}

export async function submitRefDocMR(
  docId: number,
  payload: SubmitRefDocMRPayload,
): Promise<SubmitRefDocMRResultVO> {
  return apiRequest<SubmitRefDocMRResultVO>(`/api/ref-docs/${docId}/submit-mr`, {
    method: 'POST',
    body: JSON.stringify(payload),
  });
}
