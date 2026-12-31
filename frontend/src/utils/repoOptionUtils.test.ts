import { describe, it } from 'node:test';
import assert from 'node:assert/strict';
import type { CandidateDocRepoVO } from '../types/domain.ts';
import {
  mapCandidateDocRepoToOption,
  mapCoverageRepoToOption,
  mergeUniqueReposById,
} from './repoOptionUtils.ts';

describe('repoOptionUtils', () => {
  it('maps CandidateDocRepoVO into RepoSearchOption with badge and auth keywords', () => {
    const docsRepo: CandidateDocRepoVO = {
      id: 11,
      name: 'system-arch-docs',
      project_id: 'pid-docs',
      url: 'git@code.internal:platform/system-arch-docs.git',
      http_url: 'https://code.internal/platform/system-arch-docs.git',
      branch: 'master',
      has_repo_auth: true,
      auth_source: 'repo_override',
      is_docs_only: true,
      can_manage_auth: true,
    };

    const opt = mapCandidateDocRepoToOption(docsRepo);
    assert.equal(opt.id, 11);
    assert.equal(opt.name, 'system-arch-docs');
    assert.equal(opt.branch, 'master');
    assert.equal(opt.projectId, 'pid-docs');
    assert.equal(opt.badge, '纯文档仓');
    assert.equal(opt.badgeTone, 'primary');
    assert.deepEqual(opt.keywords, ['仓库独立授权', '纯文档仓', 'docs']);

    const codeRepo: CandidateDocRepoVO = {
      ...docsRepo,
      id: 12,
      name: 'trade-core',
      auth_source: 'platform_default',
      is_docs_only: false,
    };
    const codeOpt = mapCandidateDocRepoToOption(codeRepo);
    assert.equal(codeOpt.badge, undefined);
    assert.deepEqual(codeOpt.keywords, ['平台统一授权']);
  });

  it('maps coverage repo into RepoSearchOption preferring dept_path over department_name', () => {
    const opt = mapCoverageRepoToOption({
      repo_id: 21,
      repo_name: 'billing-svc',
      branch: 'main',
      department_name: '计费组',
      dept_path: '研发中心/计费组',
      arch_path: '核心平台/计费子系统',
    });
    assert.equal(opt.id, 21);
    assert.equal(opt.name, 'billing-svc');
    assert.equal(opt.branch, 'main');
    assert.equal(opt.groupPath, '研发中心/计费组');
    assert.deepEqual(opt.keywords, ['计费组', '核心平台/计费子系统']);
  });

  it('merges repo records uniquely by repo_id while replacing updated entries', () => {
    const first = { repo_id: 1, name: 'a' };
    const second = { repo_id: 2, name: 'b' };
    const updatedFirst = { repo_id: 1, name: 'a-v2' };
    const third = { repo_id: 3, name: 'c' };

    const merged = mergeUniqueReposById([first, second], [updatedFirst, third]);
    assert.deepEqual(merged, [
      { repo_id: 1, name: 'a-v2' },
      { repo_id: 2, name: 'b' },
      { repo_id: 3, name: 'c' },
    ]);

    const untouched = [first, second];
    assert.equal(mergeUniqueReposById(untouched, []), untouched);
  });
});
