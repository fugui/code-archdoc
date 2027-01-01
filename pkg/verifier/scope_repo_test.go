package verifier_test

import (
	"os"
	"path/filepath"
	"testing"

	"code-archdoc/pkg/doctype"
	"code-archdoc/pkg/repomap"
	"code-archdoc/pkg/verifier"
)

// TestVerifier_ScopeRepoWhitelistAndModuleDoc 验证 ADR-04/ADR-15 跨模块白名单与 module_doc 校验：
// 1. 位于 CrossModuleBoundary 白名单内的 scope="repo" 引用对齐为 Scope="repo"，通过门禁；
// 2. 不在白名单内的越界 scope="repo" 引用：即使 StrictSymbolCheck=false，也无条件判为 error 并阻断 CanApprove=false；
// 3. 整仓汇总引用的 symbol_kind="module_doc" 与 ModuleDigestsV2 对齐并绑定子模块摘要 ContentSHA256。
func TestVerifier_ScopeRepoWhitelistAndModuleDoc(t *testing.T) {
	repoRoot := t.TempDir()
	scopeRoot := filepath.Join(repoRoot, "order")
	mustWrite := func(rel, content string) {
		p := filepath.Join(repoRoot, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0640); err != nil {
			t.Fatal(err)
		}
	}
	mustWrite("order/src/order_service.cpp", "namespace order {\nint Pay() { return 0; }\n}\n")
	mustWrite("common/include/types.h", "namespace common {\nstruct RpcResult { int code; };\n}\n")
	mustWrite("secret_module/vault.h", "struct VaultKey {};\n")

	rm := &repomap.RepoMap{
		ScopePath: "order",
		CrossModuleBoundary: &repomap.CrossModuleBoundary{
			AuthorizedRepoFiles: []string{"common/include/types.h", "CMakeLists.txt"},
		},
	}

	slots := []doctype.SlotSpec{
		{SlotID: "overview_boundaries", Title: "1. 概览", Ownership: "auto", Required: true, MinChars: 10},
	}
	policy := &doctype.VerifyPolicy{
		StrictSymbolCheck: false, // 故意关闭 strict，验证越界 scope="repo" 依然强制 error！
		RequireMermaid:    false,
	}

	v := verifier.New()

	// 场景 1：合法模块内锚点 + 合法白名单内 scope="repo" 锚点 -> Passed=true, CanApprove=true
	resOK := v.Verify(verifier.VerifyInput{
		CommitSHA: "aaaa1111",
		RepoMap:   rm,
		ScopeRoot: scopeRoot,
		RepoRoot:  repoRoot,
		Slots:     slots,
		Policy:    policy,
		Sections: []verifier.SectionInput{{
			SlotID:   "overview_boundaries",
			Title:    "1. 概览",
			Markdown: "订单支付入口位于 `src/order_service.cpp`，返回公共结构定义于 `common/include/types.h`。",
			CitedAnchors: []verifier.CitedAnchorCandidate{
				{FilePath: "src/order_service.cpp", FQSymbol: "Pay", LineStart: 1, LineEnd: 3},
				{Scope: "repo", FilePath: "common/include/types.h", FQSymbol: "RpcResult", LineStart: 1, LineEnd: 3},
			},
		}},
	})
	if !resOK.Report.Passed || !resOK.Report.CanApprove || resOK.Report.ErrorCount != 0 {
		t.Fatalf("合法白名单 scope=repo 锚点应通过门禁，实际 report=%+v", resOK.Report)
	}
	foundRepoAnchor := false
	for _, a := range resOK.SectionEvidences["overview_boundaries"] {
		if a.Scope == "repo" && a.FilePath == "common/include/types.h" && a.EvidenceLevel == verifier.EvidenceLevelTextMatch {
			foundRepoAnchor = true
		}
	}
	if !foundRepoAnchor {
		t.Fatalf("未生成预期的 scope=repo text_match 证据锚点: %+v", resOK.SectionEvidences["overview_boundaries"])
	}

	// 场景 2：伪造不在白名单内的 scope="repo" 引用 (secret_module/vault.h) -> 必须输出 error 并阻断 CanApprove=false
	resBad := v.Verify(verifier.VerifyInput{
		CommitSHA: "aaaa1111",
		RepoMap:   rm,
		ScopeRoot: scopeRoot,
		RepoRoot:  repoRoot,
		Slots:     slots,
		Policy:    policy,
		Sections: []verifier.SectionInput{{
			SlotID:   "overview_boundaries",
			Title:    "1. 概览",
			Markdown: "伪造跨模块引用测试章节正文内容满足最小字数要求。",
			CitedAnchors: []verifier.CitedAnchorCandidate{
				{Scope: "repo", FilePath: "secret_module/vault.h", LineStart: 1, LineEnd: 1},
			},
		}},
	})
	if resBad.Report.CanApprove || resBad.Report.ErrorCount == 0 {
		t.Fatalf("越界伪造的 scope=repo 锚点必须无条件触发 error 并阻断 CanApprove=false，实际 report=%+v", resBad.Report)
	}
	if len(resBad.Report.UnverifiedRefs) == 0 || resBad.Report.UnverifiedRefs[0].Severity != "error" {
		t.Fatalf("越界 scope=repo 的 UnverifiedRef.Severity 必须为 error，实际=%+v", resBad.Report.UnverifiedRefs)
	}
	if resBad.Report.UnverifiedRefs[0].Reason != "unauthorized_repo_scope" || resBad.Report.UnverifiedRefs[0].Message == "" {
		t.Fatalf("越界 scope=repo 应携带 reason=unauthorized_repo_scope 与中文 message，实际=%+v", resBad.Report.UnverifiedRefs[0])
	}

	// 场景 2b：模型误将当前子模块内的真实文件标为 scope="repo" -> 自动归一化为模块级引用并通过门禁
	resNormalized := v.Verify(verifier.VerifyInput{
		CommitSHA: "aaaa1111",
		RepoMap:   rm,
		ScopeRoot: scopeRoot,
		RepoRoot:  repoRoot,
		Slots:     slots,
		Policy:    policy,
		Sections: []verifier.SectionInput{{
			SlotID:   "overview_boundaries",
			Title:    "1. 概览",
			Markdown: "模型误标 scope=repo 但实际属于当前子模块的真实源码文件引用测试。",
			CitedAnchors: []verifier.CitedAnchorCandidate{
				{Scope: "repo", FilePath: "src/order_service.cpp", FQSymbol: "Pay", LineStart: 1, LineEnd: 3},
			},
		}},
	})
	if !resNormalized.Report.Passed || !resNormalized.Report.CanApprove || resNormalized.Report.ErrorCount != 0 {
		t.Fatalf("模块内真实文件误标 scope=repo 应安全归一化并通过门禁，实际 report=%+v", resNormalized.Report)
	}
	foundNormAnchor := false
	for _, a := range resNormalized.SectionEvidences["overview_boundaries"] {
		if a.Scope == "" && a.FilePath == "src/order_service.cpp" && a.EvidenceLevel == verifier.EvidenceLevelTextMatch {
			foundNormAnchor = true
		}
	}
	if !foundNormAnchor {
		t.Fatalf("期望归一化为 scope=\"\" 的 text_match 证据锚点，实际=%+v", resNormalized.SectionEvidences["overview_boundaries"])
	}

	// 场景 3：整仓汇总引用 module_doc 对齐 ModuleDigestsV2
	resRollup := v.Verify(verifier.VerifyInput{
		CommitSHA: "aaaa1111",
		ScopeRoot: repoRoot,
		RepoRoot:  repoRoot,
		ModuleDigestsV2: []verifier.ModuleDigestSpec{{
			Subdirectory:  "order",
			DocTypeSlug:   "system-architecture",
			SlotID:        "overview_boundaries",
			Source:        "approved",
			ContentSHA256: "digest-order-v1",
		}},
		Slots:  slots,
		Policy: policy,
		Sections: []verifier.SectionInput{{
			SlotID:   "overview_boundaries",
			Title:    "1. 概览",
			Markdown: "整仓汇总引用子模块 order 的已审批架构摘要，完成系统级边界说明。",
			CitedAnchors: []verifier.CitedAnchorCandidate{
				{SymbolKind: "module_doc", FQSymbol: "order"},
			},
		}},
	})
	if !resRollup.Report.CanApprove {
		t.Fatalf("合法 module_doc 锚点应通过门禁，实际 report=%+v", resRollup.Report)
	}
	foundModDoc := false
	for _, a := range resRollup.SectionEvidences["overview_boundaries"] {
		if a.SymbolKind == "module_doc" && a.FQSymbol == "order" && a.ContentFingerprint == "digest-order-v1" {
			foundModDoc = true
		}
	}
	if !foundModDoc {
		t.Fatalf("未生成预期 module_doc 证据锚点: %+v", resRollup.SectionEvidences["overview_boundaries"])
	}
}
