import type { RepoSearchOption } from '@code/common';
import type { CandidateDocRepoVO, RepoScopeCoverageVO } from '../types/domain.ts';

function authSourceKeyword(src: CandidateDocRepoVO['auth_source']): string {
  switch (src) {
    case 'repo_override':
      return '仓库独立授权';
    case 'platform_default':
      return '平台统一授权';
    default:
      return '未配置写授权';
  }
}

export function mapCandidateDocRepoToOption(repo: CandidateDocRepoVO): RepoSearchOption {
  const keywords = [authSourceKeyword(repo.auth_source)];
  if (repo.is_docs_only) {
    keywords.push('纯文档仓', 'docs');
  }
  return {
    id: repo.id,
    name: repo.name,
    branch: repo.branch,
    url: repo.url,
    httpUrl: repo.http_url,
    projectId: repo.project_id,
    badge: repo.is_docs_only ? '纯文档仓' : undefined,
    badgeTone: repo.is_docs_only ? 'primary' : undefined,
    keywords,
  };
}

export type CoverageRepoOptionSource = Pick<
  RepoScopeCoverageVO,
  'repo_id' | 'repo_name' | 'branch' | 'department_name' | 'dept_path' | 'arch_path'
>;

export function mapCoverageRepoToOption(repo: CoverageRepoOptionSource): RepoSearchOption {
  const groupPath = repo.dept_path?.trim() || repo.department_name?.trim() || undefined;
  const keywords: string[] = [];
  if (repo.department_name?.trim()) keywords.push(repo.department_name.trim());
  if (repo.arch_path?.trim()) keywords.push(repo.arch_path.trim());
  return {
    id: repo.repo_id,
    name: repo.repo_name,
    branch: repo.branch || undefined,
    groupPath,
    keywords: keywords.length > 0 ? keywords : undefined,
  };
}

export function mergeUniqueReposById<T extends { repo_id: number }>(
  existing: T[],
  incoming: T[],
): T[] {
  if (incoming.length === 0) return existing;
  const map = new Map<number, T>();
  for (const item of existing) {
    map.set(item.repo_id, item);
  }
  let changed = false;
  for (const item of incoming) {
    const prev = map.get(item.repo_id);
    if (!prev || prev !== item) {
      map.set(item.repo_id, item);
      changed = true;
    }
  }
  return changed ? Array.from(map.values()) : existing;
}
