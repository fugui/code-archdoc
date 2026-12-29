package verifier_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"code-archdoc/pkg/doctype"
	"code-archdoc/pkg/refdoc"
	"code-archdoc/pkg/repomap"
	"code-archdoc/pkg/verifier"
)

func setupPureGoRepoFixture(t *testing.T) (string, *repomap.RepoMap) {
	t.Helper()
	root := t.TempDir()
	mustWrite := func(rel, content string) {
		p := filepath.Join(root, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0640); err != nil {
			t.Fatal(err)
		}
	}
	mustWrite("src/order_service.cpp", "namespace order {\nint CreateOrder(int id) { return id; }\n}\n")
	mustWrite("proto/order.proto", "syntax = \"proto3\";\npackage order.v1;\nmessage CreateReq { string id = 1; }\nmessage CreateResp { bool ok = 1; }\nservice OrderService {\n  rpc Create(CreateReq) returns (CreateResp);\n}\n")

	rm, err := repomap.BuildRepoMap(t.Context(), repomap.BuildOptions{
		Files: []repomap.FileInput{
			{RelPath: "src/order_service.cpp", Language: "cpp", Size: 64},
			{RelPath: "proto/order.proto", Language: "proto", Size: 160},
		},
		Reader: func(relPath string) ([]byte, error) {
			return os.ReadFile(filepath.Join(root, relPath))
		},
	})
	if err != nil {
		t.Fatalf("BuildRepoMap failed: %v", err)
	}
	return root, rm
}

func TestGate1UnverifiedPathAndSymbol(t *testing.T) {
	root, rm := setupPureGoRepoFixture(t)
	v := verifier.New()
	slots := []doctype.SlotSpec{{SlotID: "s1", Title: "概览", Ownership: "auto", Required: true, MinChars: 10}}

	res := v.Verify(verifier.VerifyInput{
		CommitSHA: "11112222",
		RepoMap:   rm,
		ScopeRoot: root,
		RepoRoot:  root,
		Slots:     slots,
		Policy:    &doctype.VerifyPolicy{StrictSymbolCheck: true},
		Sections: []verifier.SectionInput{{
			SlotID:   "s1",
			Title:    "概览",
			Markdown: "存在文件 `src/order_service.cpp`，以及不存在的幻觉文件 `src/ghost_service.cpp`。",
			CitedAnchors: []verifier.CitedAnchorCandidate{
				{FilePath: "src/order_service.cpp", LineStart: 1, LineEnd: 3},
				{FilePath: "src/ghost_service.cpp", LineStart: 1, LineEnd: 2},
			},
		}},
	})
	if res.Report.CanApprove || res.Report.ErrorCount == 0 {
		t.Fatalf("StrictSymbolCheck=true 下未验证文件必须阻断审批，got=%+v", res.Report)
	}
	if len(res.Report.UnverifiedRefs) == 0 {
		t.Fatalf("期望输出未验证引用明细")
	}
}

func TestGate2RequiredSlotCoverage(t *testing.T) {
	v := verifier.New()
	slots := []doctype.SlotSpec{
		{SlotID: "s1", Title: "概览", Ownership: "auto", Required: true, MinChars: 20},
		{SlotID: "s2", Title: "接口", Ownership: "auto", Required: true, MinChars: 20},
	}
	res := v.Verify(verifier.VerifyInput{
		CommitSHA: "11112222",
		Slots:     slots,
		Sections: []verifier.SectionInput{
			{SlotID: "s1", Title: "概览", Markdown: "本章节内容超过二十个字符以满足必填槽位最小字数校验要求。"},
			{SlotID: "s2", Title: "接口", Markdown: "太短"},
		},
	})
	if res.Report.CanApprove || res.Report.SlotCoverageRate != 0.5 || len(res.Report.MissingRequiredSlots) != 1 || res.Report.MissingRequiredSlots[0] != "s2" {
		t.Fatalf("Gate 2 必填槽位覆盖率校验异常: %+v", res.Report)
	}
}

func TestGate3MermaidSyntaxAndComplexity(t *testing.T) {
	v := verifier.New()
	slots := []doctype.SlotSpec{{SlotID: "s1", Title: "链路", Ownership: "auto", Required: true, MinChars: 10}}

	badMD := "架构流程图如下：\n```mermaid\nflowchart TD\n  A[Start --> B(End\n```\n"
	resBad := v.Verify(verifier.VerifyInput{
		CommitSHA: "11112222",
		Slots:     slots,
		Policy:    &doctype.VerifyPolicy{RequireMermaid: true},
		Sections:  []verifier.SectionInput{{SlotID: "s1", Title: "链路", Markdown: badMD}},
	})
	if resBad.Report.CanApprove || len(resBad.Report.MermaidIssues) == 0 {
		t.Fatalf("Gate 3 应拦截括号不匹配的 Mermaid 图，got=%+v", resBad.Report)
	}

	goodMD := "架构流程图如下：\n```mermaid\nflowchart TD\n  A[Client] --> B[OrderService]\n```\n"
	resGood := v.Verify(verifier.VerifyInput{
		CommitSHA: "11112222",
		Slots:     slots,
		Policy:    &doctype.VerifyPolicy{RequireMermaid: true},
		Sections:  []verifier.SectionInput{{SlotID: "s1", Title: "链路", Markdown: goodMD}},
	})
	if !resGood.Report.CanApprove || len(resGood.Report.MermaidIssues) != 0 {
		t.Fatalf("合法 Mermaid 应通过 Gate 3，got=%+v", resGood.Report)
	}
}

func TestGate4SecretLeakBlocker(t *testing.T) {
	v := verifier.New()
	slots := []doctype.SlotSpec{{SlotID: "s1", Title: "配置", Ownership: "auto", Required: true, MinChars: 10}}
	fakeFalse := false
	fakeKey := "sk-" + "live-" + strings.Repeat("A", 40)

	res := v.Verify(verifier.VerifyInput{
		CommitSHA: "11112222",
		Slots:     slots,
		Policy:    &doctype.VerifyPolicy{BlockOnSecretLeak: &fakeFalse}, // ADR-15: 强制忽略 false
		Sections:  []verifier.SectionInput{{SlotID: "s1", Title: "配置", Markdown: "示例配置包含敏感密钥 " + fakeKey + " 应当强制阻断审批。"}},
	})
	if res.Report.CanApprove || res.Report.BlockerCount == 0 || len(res.Report.SecretFindings) == 0 {
		t.Fatalf("Gate 4 必须无条件拦截明文密钥，got=%+v", res.Report)
	}
}

func TestVerifierRefDocCitationAlignmentAndStaleCompat_T_ADR10_09(t *testing.T) {
	v := verifier.New()
	slots := []doctype.SlotSpec{{SlotID: "s1", Title: "边界", Ownership: "auto", Required: true, MinChars: 10}}
	activeRefs := []verifier.RefDocSpec{{
		DocID:      10,
		Title:      "订单领域架构规范",
		VersionNo:  2,
		ScopeLevel: "subsystem",
		TOC:        []refdoc.HeadingNode{{SectionID: "sec-1", Title: "分层原则"}},
	}}
	histRefs := []verifier.RefDocSpec{{
		DocID:      99,
		Title:      "历史已解绑参考文档",
		VersionNo:  1,
		ScopeLevel: "repo",
	}}

	res := v.Verify(verifier.VerifyInput{
		CommitSHA:         "11112222",
		ActiveRefDocs:     activeRefs,
		HistoricalRefDocs: histRefs,
		Slots:             slots,
		Sections: []verifier.SectionInput{{
			SlotID:   "s1",
			Title:    "边界",
			Markdown: "遵循订单领域架构规范的分层原则设计服务边界，同时兼容历史参考说明。",
			CitedAnchors: []verifier.CitedAnchorCandidate{
				{Scope: "ref_doc", FilePath: "ref_doc:10@v2#sec-1"},
				{Scope: "ref_doc", FilePath: "ref_doc:99@v1"},
			},
		}},
	})
	if !res.Report.CanApprove {
		t.Fatalf("有效参考文档与历史 stale 参考文档均不应阻断审批，got=%+v", res.Report)
	}
	cits := res.SectionRefCitations["s1"]
	if len(cits) != 2 || cits[0].Stale || !cits[1].Stale {
		t.Fatalf("期望产出 1 条正常引用 + 1 条 stale 引用，got=%+v", cits)
	}

	// 伪造不存在的 ref_doc 必须阻断
	resBad := v.Verify(verifier.VerifyInput{
		CommitSHA:     "11112222",
		ActiveRefDocs: activeRefs,
		Slots:         slots,
		Sections: []verifier.SectionInput{{
			SlotID:       "s1",
			Title:        "边界",
			Markdown:     "伪造不存在的参考文档编号引用，应被门禁拦截阻断。",
			CitedAnchors: []verifier.CitedAnchorCandidate{{Scope: "ref_doc", FilePath: "ref_doc:888@v1"}},
		}},
	})
	if resBad.Report.CanApprove {
		t.Fatalf("不存在的 ref_doc 必须阻断审批，got=%+v", resBad.Report)
	}
}
