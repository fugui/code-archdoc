import { describe, it } from 'node:test';
import assert from 'node:assert/strict';
import {
  REF_DOC_MANUAL_KEY,
  REF_DOC_ROOT_FILES_KEY,
  buildRefDocDirTree,
  collectAllDirKeys,
  computeDefaultExpandedDirKeys,
  computeRelativeDocPath,
  filterAndSortRefDocs,
  getDocIdsInDir,
  type RefDocBrowserItem,
} from './refDocTreeUtils.ts';

function makeItem(partial: Partial<RefDocBrowserItem> & { id: number; title: string }): RefDocBrowserItem {
  return {
    id: partial.id,
    title: partial.title,
    docKind: partial.docKind ?? 'arch_design',
    summaryMd: partial.summaryMd ?? '',
    summaryStale: partial.summaryStale ?? false,
    currentVersion: partial.currentVersion ?? 1,
    estimatedTokens: partial.estimatedTokens ?? 500,
    status: partial.status ?? 'active',
    origin: partial.origin ?? 'git_synced',
    sourceRepoName: partial.sourceRepoName ?? 'docs-repo',
    sourceRef: partial.sourceRef ?? 'main',
    sourcePath: partial.sourcePath ?? '',
    sourceCommitSha: partial.sourceCommitSha ?? 'abcdef123456',
    lastMrUrl: partial.lastMrUrl ?? '',
    lastMrIid: partial.lastMrIid ?? 0,
    ownerScopeLabel: partial.ownerScopeLabel ?? '全系统',
    effectiveScopeLevel: partial.effectiveScopeLevel ?? 'system',
    sourceScopeLabel: partial.sourceScopeLabel ?? '全系统',
    isInherited: partial.isInherited ?? false,
    isHome: partial.isHome ?? true,
    canEdit: partial.canEdit ?? true,
    canUnbind: partial.canUnbind ?? false,
    updatedAt: partial.updatedAt ?? '2026-01-01T00:00:00Z',
  };
}

describe('refDocTreeUtils', () => {
  it('computes relative paths by stripping effectiveRootPath and detects root/manual items', () => {
    const nested = computeRelativeDocPath('docs/system/adr/001-saga.md', 'docs/system');
    assert.deepEqual(nested, {
      relativePath: 'adr/001-saga.md',
      dirPath: 'adr',
      fileName: '001-saga.md',
      isManual: false,
    });

    const rootFile = computeRelativeDocPath('docs/system/README.md', '/docs/system/');
    assert.deepEqual(rootFile, {
      relativePath: 'README.md',
      dirPath: REF_DOC_ROOT_FILES_KEY,
      fileName: 'README.md',
      isManual: false,
    });

    const manual = computeRelativeDocPath('', 'docs/system');
    assert.deepEqual(manual, {
      relativePath: '',
      dirPath: REF_DOC_MANUAL_KEY,
      fileName: '',
      isManual: true,
    });
  });

  it('builds nested directory tree with aggregated counts, tokens, and virtual nodes', () => {
    const items: RefDocBrowserItem[] = [
      makeItem({ id: 1, title: '总览', sourcePath: 'docs/README.md', estimatedTokens: 200 }),
      makeItem({ id: 2, title: 'ADR 1', sourcePath: 'docs/architecture/adr/001.md', estimatedTokens: 400 }),
      makeItem({ id: 3, title: 'ADR 2', sourcePath: 'docs/architecture/adr/002.md', estimatedTokens: 600 }),
      makeItem({ id: 4, title: '架构概述', sourcePath: 'docs/architecture/overview.md', estimatedTokens: 300 }),
      makeItem({ id: 5, title: '接口契约', sourcePath: 'docs/api/orders.md', estimatedTokens: 800 }),
      makeItem({ id: 6, title: '手工笔记', sourcePath: '', origin: 'manual', estimatedTokens: 150 }),
    ];

    const tree = buildRefDocDirTree(items, 'docs');
    assert.deepEqual(
      tree.map((n) => n.key),
      ['api', 'architecture', REF_DOC_ROOT_FILES_KEY, REF_DOC_MANUAL_KEY],
    );

    const archNode = tree.find((n) => n.key === 'architecture');
    assert.ok(archNode);
    assert.equal(archNode.directCount, 1);
    assert.equal(archNode.totalCount, 3);
    assert.equal(archNode.totalTokens, 1300);
    assert.equal(archNode.children.length, 1);
    assert.equal(archNode.children[0].key, 'architecture/adr');
    assert.equal(archNode.children[0].totalCount, 2);

    assert.deepEqual(computeDefaultExpandedDirKeys(tree), ['architecture']);
    assert.deepEqual(
      collectAllDirKeys(tree),
      ['api', 'architecture', 'architecture/adr', REF_DOC_ROOT_FILES_KEY, REF_DOC_MANUAL_KEY],
    );
    assert.deepEqual(getDocIdsInDir(items, 'architecture', 'docs'), [2, 3, 4]);
    assert.deepEqual(getDocIdsInDir(items, REF_DOC_MANUAL_KEY, 'docs'), [6]);
  });

  it('filters by directory, search, facets and sorts README/index first in path mode', () => {
    const items: RefDocBrowserItem[] = [
      makeItem({ id: 1, title: 'Beta 设计', sourcePath: 'docs/arch/b-design.md', estimatedTokens: 1200, updatedAt: '2026-01-03T00:00:00Z' }),
      makeItem({ id: 2, title: '目录索引', sourcePath: 'docs/arch/README.md', estimatedTokens: 300, updatedAt: '2026-01-01T00:00:00Z' }),
      makeItem({ id: 3, title: 'Alpha 接口', sourcePath: 'docs/arch/a-api.md', docKind: 'interface_spec', estimatedTokens: 700, updatedAt: '2026-01-05T00:00:00Z' }),
      makeItem({ id: 4, title: '历史文档', sourcePath: 'docs/legacy/old.md', status: 'archived', summaryMd: '订单旧流程', estimatedTokens: 400 }),
    ];

    const byPath = filterAndSortRefDocs(items, {
      effectiveRootPath: 'docs',
      selectedDir: 'arch',
      sortBy: 'path',
    });
    assert.deepEqual(
      byPath.map((x) => x.id),
      [2, 3, 1],
    );

    const byTokens = filterAndSortRefDocs(items, {
      effectiveRootPath: 'docs',
      selectedDir: 'arch',
      sortBy: 'tokens',
    });
    assert.deepEqual(
      byTokens.map((x) => x.id),
      [1, 3, 2],
    );

    const bySearchPath = filterAndSortRefDocs(items, {
      effectiveRootPath: 'docs',
      search: 'legacy/old',
    });
    assert.deepEqual(bySearchPath.map((x) => x.id), [4]);

    const bySearchSummary = filterAndSortRefDocs(items, {
      effectiveRootPath: 'docs',
      search: '订单旧流程',
      status: 'archived',
    });
    assert.deepEqual(bySearchSummary.map((x) => x.id), [4]);
  });
});
