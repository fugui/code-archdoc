package services

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"code-archdoc/models"
	"code-archdoc/pkg/refdoc"
	"code-archdoc/pkg/sandbox"
)

func TestExportReadOnlyRefView_FrontmatterIndexReuseAndConcurrency(t *testing.T) {
	tmpDir := t.TempDir()
	refDocsDir := filepath.Join(tmpDir, "ref_docs")
	refDocSvc, err := NewRefDocService(nil, nil, nil, refDocsDir, 524288)
	if err != nil {
		t.Fatalf("NewRefDocService failed: %v", err)
	}

	writeVer := func(docID uint, ver int, body string) {
		docDir, err := sandbox.SafeJoin(refDocsDir, fmt.Sprintf("%d", docID))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(docDir, 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(docDir, fmt.Sprintf("v%d.md", ver)), []byte(body), 0o640); err != nil {
			t.Fatal(err)
		}
	}

	v1Body := "# 总体设计\n\nLOCKED_V1_BODY\n\n## 存储契约\n\n表结构说明\n"
	v2Body := "# 总体设计\n\nNEW_V2_SHOULD_NOT_APPEAR\n"
	writeVer(12, 1, v1Body)
	writeVer(12, 2, v2Body) // 较新版本不应出现在锁死 v1 的视图里
	writeVer(25, 1, "# 术语\n\nOrderLedger 订单账本\n")
	writeVer(99, 1, "# 已归档\n\nARCHIVED_OR_UNSELECTED\n")

	toc12 := []models.HeadingNode{
		{SectionID: "sec-1", Title: "总体设计", Level: 1, StartLine: 1, EndLine: 4},
		{SectionID: "sec-2", Title: "存储契约", Level: 2, StartLine: 5, EndLine: 7},
	}
	snaps := []models.TaskReferenceDocSnapshot{
		{
			DocID:            12,
			Title:            "库存架构设计",
			DocKind:          models.RefDocKindArchDesign,
			VersionNo:        1,
			ContentSHA256:    "sha12v1",
			SummaryMD:        "库存总体设计摘要",
			TOC:              toc12,
			ScopeLevel:       models.RefDocScopeSystem,
			SourceScopeLabel: "全系统",
			SourcePath:       "docs/inventory/architecture.md",
		},
		{
			DocID:            25,
			Title:            "订单领域术语",
			DocKind:          models.RefDocKindDomainGlossary,
			VersionNo:        1,
			ContentSHA256:    "sha25v1",
			SummaryMD:        "订单核心术语定义",
			DeclaredTerms:    []string{"OrderLedger", "ReserveItem"},
			ScopeLevel:       models.RefDocScopeModule,
			SourceScopeLabel: "module:inventory",
		},
	}

	// 并发导出同一批快照必须无竞态且返回同一内容寻址目录
	var wg sync.WaitGroup
	dirs := make([]string, 6)
	errs := make([]error, 6)
	for i := 0; i < 6; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			d, _, e := refDocSvc.ExportReadOnlyRefView(snaps)
			dirs[idx] = d
			errs[idx] = e
		}(i)
	}
	wg.Wait()
	for i := range errs {
		if errs[i] != nil {
			t.Fatalf("并发 ExportReadOnlyRefView[%d] 失败: %v", i, errs[i])
		}
		if dirs[i] != dirs[0] {
			t.Fatalf("并发导出应复用同一内容寻址目录: %q vs %q", dirs[i], dirs[0])
		}
	}

	viewDir, paths, err := refDocSvc.ExportReadOnlyRefView(snaps)
	if err != nil {
		t.Fatalf("复用 ExportReadOnlyRefView 失败: %v", err)
	}
	if !filepath.IsAbs(viewDir) {
		t.Fatalf("RefDir 必须为绝对路径，got %q", viewDir)
	}

	// 验证语义化路径
	rel12 := paths[12]
	if rel12 != "system/docs/inventory/architecture__ref12.md" {
		t.Fatalf("Git 文档相对路径不符合预期: %q", rel12)
	}
	rel25 := paths[25]
	if !strings.HasPrefix(rel25, "module/domain_glossary/") || !strings.HasSuffix(rel25, "__ref25.md") {
		t.Fatalf("手工文档相对路径不符合预期: %q", rel25)
	}

	// 验证 Frontmatter 元数据与偏移后行号精确对齐实际文件内容
	raw12, err := os.ReadFile(filepath.Join(viewDir, rel12))
	if err != nil {
		t.Fatal(err)
	}
	txt12 := string(raw12)
	if !strings.Contains(txt12, "ref_doc: ref_doc:12@v1") || !strings.Contains(txt12, "LOCKED_V1_BODY") {
		t.Fatalf("导出文件缺少 v1 标识或正文:\n%s", txt12)
	}
	if strings.Contains(txt12, "NEW_V2_SHOULD_NOT_APPEAR") {
		t.Fatalf("导出文件混入了 v2 内容:\n%s", txt12)
	}
	lines12 := strings.Split(txt12, "\n")
	sec2Line := 0
	for _, ln := range lines12 {
		if strings.Contains(ln, "- sec-2: 存储契约 (L") {
			pos := strings.Index(ln, "(L")
			rest := ln[pos+2:]
			dash := strings.IndexByte(rest, '-')
			parsed, pErr := strconv.Atoi(rest[:dash])
			if pErr != nil {
				t.Fatalf("解析 sec-2 偏移行号失败: %q (%v)", ln, pErr)
			}
			sec2Line = parsed
			break
		}
	}
	if sec2Line <= 0 || sec2Line > len(lines12) || lines12[sec2Line-1] != "## 存储契约" {
		t.Fatalf("Frontmatter sec-2 偏移行号未对齐实际标题行 (line=%d total=%d):\n%s", sec2Line, len(lines12), txt12)
	}

	// 验证未包含 doc 99
	_ = filepath.WalkDir(viewDir, func(p string, d os.DirEntry, wErr error) error {
		if wErr != nil || d.IsDir() {
			return nil
		}
		if b, rErr := os.ReadFile(p); rErr == nil && strings.Contains(string(b), "ARCHIVED_OR_UNSELECTED") {
			t.Fatalf("RefDir 不应包含未选/已归档文档: %s", p)
		}
		return nil
	})

	// 验证 INDEX.md 按由近及远排序且含术语
	idxBytes, err := os.ReadFile(filepath.Join(viewDir, "INDEX.md"))
	if err != nil {
		t.Fatal(err)
	}
	idxText := string(idxBytes)
	posMod := strings.Index(idxText, "### module")
	posSys := strings.Index(idxText, "### system")
	if posMod < 0 || posSys < 0 || posMod > posSys {
		t.Fatalf("INDEX.md 应按由近及远排序（module 在 system 之前）:\n%s", idxText)
	}
	if !strings.Contains(idxText, "OrderLedger") {
		t.Fatalf("INDEX.md 应包含 DeclaredTerms:\n%s", idxText)
	}
}

func TestBuildAgentRefDocsContext_BudgetedAndNearestFirstFor327Docs(t *testing.T) {
	snaps := make([]models.TaskReferenceDocSnapshot, 0, 327)
	paths := make(map[uint]string, 327)
	for i := 1; i <= 325; i++ {
		id := uint(i)
		snaps = append(snaps, models.TaskReferenceDocSnapshot{
			DocID:            id,
			Title:            fmt.Sprintf("系统级架构文档-%d", i),
			DocKind:          models.RefDocKindArchDesign,
			VersionNo:        1,
			ContentSHA256:    fmt.Sprintf("sha-%d", i),
			SummaryMD:        strings.Repeat("系统背景与跨服务设计约束说明。", 12),
			ScopeLevel:       models.RefDocScopeSystem,
			SourceScopeLabel: "全系统",
		})
		paths[id] = fmt.Sprintf("system/docs/sys_%d__ref%d.md", i, id)
	}
	snaps = append(snaps,
		models.TaskReferenceDocSnapshot{
			DocID:            901,
			Title:            "目标模块专属设计",
			DocKind:          models.RefDocKindArchDesign,
			VersionNo:        2,
			ContentSHA256:    "sha-901",
			SummaryMD:        "最贴身模块级设计说明",
			ScopeLevel:       models.RefDocScopeModule,
			SourceScopeLabel: "module:inventory",
		},
		models.TaskReferenceDocSnapshot{
			DocID:            902,
			Title:            "仓库级契约指南",
			DocKind:          models.RefDocKindInterfaceSpec,
			VersionNo:        1,
			ContentSHA256:    "sha-902",
			SummaryMD:        "仓库级接口说明",
			ScopeLevel:       models.RefDocScopeRepo,
			SourceScopeLabel: "repo:sandbox-inventory-svc",
		},
	)
	paths[901] = "module/arch_design/target__ref901.md"
	paths[902] = "repo/interface_spec/contract__ref902.md"

	ctxText := buildAgentRefDocsContext(snaps, "/data/ref_views/v1_deadbeef", paths)
	tokens := refdoc.EstimateTextTokens(ctxText)
	if tokens > 3500 {
		t.Fatalf("327 篇参考文档生成的 Prompt 上下文必须受预算封顶 (<=3500 T)，实际 %d T", tokens)
	}
	for _, must := range []string{
		"共绑定生效参考文档 327 篇",
		"/data/ref_views/v1_deadbeef",
		"/data/ref_views/v1_deadbeef/INDEX.md",
		"[ref_doc:901@v2]",
		"[ref_doc:902@v1]",
		"其余 312 篇",
	} {
		if !strings.Contains(ctxText, must) {
			t.Fatalf("上下文缺少预期关键内容 %q:\n%s", must, ctxText)
		}
	}
	if strings.Index(ctxText, "[ref_doc:901@v2]") > strings.Index(ctxText, "[ref_doc:902@v1]") {
		t.Fatalf("应按由近及远排序（module 901 在 repo 902 之前）:\n%s", ctxText)
	}
}

func TestResourceReaper_ReapsExpiredRefViewsAndStaleTmp(t *testing.T) {
	tmpDir := t.TempDir()
	sandboxDir := filepath.Join(tmpDir, "sandbox_dir")
	refViewsDir := filepath.Join(tmpDir, "ref_views")
	if err := os.MkdirAll(sandboxDir, 0o750); err != nil {
		t.Fatal(err)
	}
	expiredView := filepath.Join(refViewsDir, "v1_old000000000000")
	freshView := filepath.Join(refViewsDir, "v1_new111111111111")
	staleTmp := filepath.Join(refViewsDir, ".v1_dead.tmp-12345")
	for _, d := range []string{expiredView, freshView, staleTmp} {
		if err := os.MkdirAll(d, 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(d, "INDEX.md"), []byte("idx"), 0o440); err != nil {
			t.Fatal(err)
		}
	}
	oldTime := time.Now().Add(-48 * time.Hour)
	twoHoursAgo := time.Now().Add(-2 * time.Hour)
	for _, target := range []string{expiredView, filepath.Join(expiredView, "INDEX.md")} {
		if err := os.Chtimes(target, oldTime, oldTime); err != nil {
			t.Fatal(err)
		}
	}
	for _, target := range []string{staleTmp, filepath.Join(staleTmp, "INDEX.md")} {
		if err := os.Chtimes(target, twoHoursAgo, twoHoursAgo); err != nil {
			t.Fatal(err)
		}
	}

	reaper := NewResourceReaper(ReaperConfig{SandboxDir: sandboxDir}, nil, nil, nil, nil)
	res, err := reaper.Reap(context.Background())
	if err != nil {
		t.Fatalf("Reap failed: %v", err)
	}
	if res.ReapedSandboxes != 2 {
		t.Fatalf("期望回收过期视图与残留临时目录共 2 个，实际 %d", res.ReapedSandboxes)
	}
	if _, err := os.Stat(expiredView); !os.IsNotExist(err) {
		t.Fatalf("过期 ref_views 目录应被删除: %v", err)
	}
	if _, err := os.Stat(staleTmp); !os.IsNotExist(err) {
		t.Fatalf("残留 tmp ref_views 目录应被删除: %v", err)
	}
	if _, err := os.Stat(freshView); err != nil {
		t.Fatalf("近期 ref_views 目录应保留: %v", err)
	}
}
