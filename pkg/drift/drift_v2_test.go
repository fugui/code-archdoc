package drift_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"code-archdoc/pkg/drift"
	"code-archdoc/pkg/repomap"
	"code-archdoc/pkg/verifier"
	"code-common/backend/gitsync"
)

func TestASTLessCodeDriftLineShiftZeroDriftAndContentChange(t *testing.T) {
	oldFile := strings.Join([]string{
		"package order",
		"",
		"func Helper() int {",
		"    return 1",
		"}",
		"",
		"func PayOrder(id string) error {",
		"    if id == \"\" {",
		"        return ErrInvalid",
		"    }",
		"    return nil",
		"}",
	}, "\n")

	// 新版本在顶部插入 5 行无关代码，PayOrder 从第 7~12 行平移到第 12~17 行，内容完全未变
	shiftedFile := strings.Join([]string{
		"package order",
		"",
		"// 新增注释 1",
		"// 新增注释 2",
		"func Extra() {}",
		"",
		"",
		"func Helper() int {",
		"    return 1",
		"}",
		"",
		"func PayOrder(id string) error {",
		"    if id == \"\" {",
		"        return ErrInvalid",
		"    }",
		"    return nil",
		"}",
	}, "\n")

	paySnippet := strings.Join([]string{
		"func PayOrder(id string) error {",
		"    if id == \"\" {",
		"        return ErrInvalid",
		"    }",
		"    return nil",
		"}",
	}, "\n")
	payHash := verifier.ComputeSnippetHash(paySnippet)

	diffU0 := "@@ -2,0 +3,5 @@\n"

	// 1. 纯行号平移：零 AST 提取器，凭借 git diff -U0 + snippet_hash 判为零漂移！
	resShift := drift.DetectCodeDrift(context.Background(), drift.CodeDriftInput{
		PublishedCommitSHA: "1111111111111111111111111111111111111111",
		RemoteHeadSHA:      "2222222222222222222222222222222222222222",
		ChangedFiles:       []gitsync.ChangedFile{{Status: "M", Path: "order/pay.go"}},
		Sections: []drift.SectionEvidenceInput{
			{
				SlotID:    "pay_flow",
				SlotTitle: "支付流程",
				Ownership: "auto",
				Evidences: []drift.AnchorEvidenceInput{
					{
						FilePath:        "order/pay.go",
						SymbolKind:      "function",
						FQSymbol:        "PayOrder",
						EvidenceLevel:   verifier.EvidenceLevelTextMatch,
						LineStart:       7,
						LineEnd:         12,
						SnippetHash:     payHash,
						SnippetHashAlgo: verifier.SnippetHashAlgoV1,
					},
				},
			},
		},
		ReadDiffU0: func(_ context.Context, _, _, _ string) (string, error) {
			return diffU0, nil
		},
		ReadBlob: func(_ context.Context, _, _ string) ([]byte, error) {
			return []byte(shiftedFile), nil
		},
	})
	if resShift.HasDrift || len(resShift.AffectedSlots) != 0 {
		t.Fatalf("纯行号平移（snippet_hash 一致）必须判为零漂移，实际: %+v", resShift)
	}

	// 2. 实质内容修改（修改 PayOrder 返回值）：必须检出 snippet_modified
	modifiedFile := strings.Replace(shiftedFile, "return nil", "return commitTx(id)", 1)
	resMod := drift.DetectCodeDrift(context.Background(), drift.CodeDriftInput{
		PublishedCommitSHA: "1111111111111111111111111111111111111111",
		RemoteHeadSHA:      "3333333333333333333333333333333333333333",
		ChangedFiles:       []gitsync.ChangedFile{{Status: "M", Path: "order/pay.go"}},
		Sections: []drift.SectionEvidenceInput{
			{
				SlotID:    "pay_flow",
				SlotTitle: "支付流程",
				Ownership: "auto",
				Evidences: []drift.AnchorEvidenceInput{
					{
						FilePath:        "order/pay.go",
						SymbolKind:      "function",
						FQSymbol:        "PayOrder",
						EvidenceLevel:   verifier.EvidenceLevelTextMatch,
						LineStart:       7,
						LineEnd:         12,
						SnippetHash:     payHash,
						SnippetHashAlgo: verifier.SnippetHashAlgoV1,
					},
				},
			},
		},
		ReadDiffU0: func(_ context.Context, _, _, _ string) (string, error) {
			return "@@ -2,0 +3,5 @@\n@@ -11,1 +16,1 @@\n", nil
		},
		ReadBlob: func(_ context.Context, _, _ string) ([]byte, error) {
			return []byte(modifiedFile), nil
		},
	})
	if !resMod.HasDrift || len(resMod.AffectedSlots) != 1 || resMod.AffectedSlots[0].Reason != "snippet_modified" {
		t.Fatalf("内容实质变更预期 snippet_modified，实际: %+v", resMod)
	}

	// 3. 引用片段被彻底删除：必须检出 snippet_removed
	deletedFile := "package order\n\nfunc Helper() int {\n    return 1\n}\n"
	resDel := drift.DetectCodeDrift(context.Background(), drift.CodeDriftInput{
		PublishedCommitSHA: "1111111111111111111111111111111111111111",
		RemoteHeadSHA:      "4444444444444444444444444444444444444444",
		ChangedFiles:       []gitsync.ChangedFile{{Status: "M", Path: "order/pay.go"}},
		Sections: []drift.SectionEvidenceInput{
			{
				SlotID:    "pay_flow",
				SlotTitle: "支付流程",
				Ownership: "auto",
				Evidences: []drift.AnchorEvidenceInput{
					{
						FilePath:      "order/pay.go",
						SymbolKind:    "function",
						FQSymbol:      "PayOrder",
						EvidenceLevel: verifier.EvidenceLevelTextMatch,
						LineStart:     7,
						LineEnd:       12,
						SnippetHash:   payHash,
					},
				},
			},
		},
		ReadDiffU0: func(_ context.Context, _, _, _ string) (string, error) {
			return "@@ -6,7 +5,0 @@\n", nil
		},
		ReadBlob: func(_ context.Context, _, _ string) ([]byte, error) {
			return []byte(deletedFile), nil
		},
	})
	if !resDel.HasDrift || len(resDel.AffectedSlots) != 1 || resDel.AffectedSlots[0].Reason != "snippet_removed" {
		t.Fatalf("引用片段删除预期 snippet_removed，实际: %+v", resDel)
	}

	// 4. 多处相同副本歧义且映射位置发生偏移：必须标 relocation_ambiguous
	dupFile := strings.Join([]string{
		"package order",
		"func PayOrder(id string) error {",
		"    if id == \"\" {",
		"        return ErrInvalid",
		"    }",
		"    return nil",
		"}",
		"// separator",
		"func PayOrder(id string) error {",
		"    if id == \"\" {",
		"        return ErrInvalid",
		"    }",
		"    return nil",
		"}",
	}, "\n")
	resAmb := drift.DetectCodeDrift(context.Background(), drift.CodeDriftInput{
		PublishedCommitSHA: "1111111111111111111111111111111111111111",
		RemoteHeadSHA:      "5555555555555555555555555555555555555555",
		ChangedFiles:       []gitsync.ChangedFile{{Status: "M", Path: "order/pay.go"}},
		Sections: []drift.SectionEvidenceInput{
			{
				SlotID:    "pay_flow",
				SlotTitle: "支付流程",
				Ownership: "auto",
				Evidences: []drift.AnchorEvidenceInput{
					{
						FilePath:      "order/pay.go",
						SymbolKind:    "function",
						FQSymbol:      "PayOrder",
						EvidenceLevel: verifier.EvidenceLevelTextMatch,
						LineStart:     7,
						LineEnd:       12,
						SnippetHash:   payHash,
					},
				},
			},
		},
		ReadDiffU0: func(_ context.Context, _, _, _ string) (string, error) {
			return "@@ -7,6 +1,14 @@\n", nil
		},
		ReadBlob: func(_ context.Context, _, _ string) ([]byte, error) {
			return []byte(dupFile), nil
		},
	})
	if !resAmb.HasDrift || len(resAmb.AffectedSlots) != 1 || resAmb.AffectedSlots[0].Reason != "relocation_ambiguous" {
		t.Fatalf("歧义重定位预期 relocation_ambiguous，实际: %+v", resAmb)
	}

	// 5. ReadBlob 失败保守提示待复核（不得静默判零漂移）
	resErr := drift.DetectCodeDrift(context.Background(), drift.CodeDriftInput{
		PublishedCommitSHA: "1111111111111111111111111111111111111111",
		RemoteHeadSHA:      "6666666666666666666666666666666666666666",
		ChangedFiles:       []gitsync.ChangedFile{{Status: "M", Path: "order/pay.go"}},
		Sections: []drift.SectionEvidenceInput{
			{
				SlotID:    "pay_flow",
				SlotTitle: "支付流程",
				Ownership: "auto",
				Evidences: []drift.AnchorEvidenceInput{
					{
						FilePath:      "order/pay.go",
						SymbolKind:    "function",
						FQSymbol:      "PayOrder",
						EvidenceLevel: verifier.EvidenceLevelTextMatch,
						LineStart:     7,
						LineEnd:       12,
						SnippetHash:   payHash,
					},
				},
			},
		},
		ReadBlob: func(_ context.Context, _, _ string) ([]byte, error) {
			return nil, errors.New("missing commit object")
		},
	})
	if !resErr.HasDrift {
		t.Fatalf("读取失败必须保守提示待复核，实际: %+v", resErr)
	}
	_ = oldFile
}

func TestASTLessProtoExactContractStructuralDrift(t *testing.T) {
	v1Proto := `syntax = "proto3";
package trade;
service OrderSvc {
  rpc Create (Req) returns (Resp);
}
message Req { string id = 1; }
message Resp { bool ok = 1; }
`
	v2ProtoRepeated := strings.Replace(v1Proto, "string id = 1;", "repeated string id = 1;", 1)
	p1, err := repomap.ParseProtoFile(context.Background(), "proto/order.proto", []byte(v1Proto))
	if err != nil || p1.Contract == nil {
		t.Fatal(err)
	}
	msgFP := p1.Contract.Messages[0].ContentFingerprint

	res := drift.DetectCodeDrift(context.Background(), drift.CodeDriftInput{
		PublishedCommitSHA: "aaaa",
		RemoteHeadSHA:      "bbbb",
		ChangedFiles:       []gitsync.ChangedFile{{Status: "M", Path: "proto/order.proto"}},
		Sections: []drift.SectionEvidenceInput{{
			SlotID:    "contracts",
			SlotTitle: "契约",
			Ownership: "auto",
			Evidences: []drift.AnchorEvidenceInput{{
				FilePath:           "proto/order.proto",
				SymbolKind:         "proto_message",
				FQSymbol:           "trade.Req",
				EvidenceLevel:      verifier.EvidenceLevelExactContract,
				ContentFingerprint: msgFP,
			}},
		}},
		ReadBlob: func(_ context.Context, _, _ string) ([]byte, error) {
			return []byte(v2ProtoRepeated), nil
		},
	})
	if !res.HasDrift || len(res.AffectedSlots) != 1 || res.AffectedSlots[0].Reason != "proto_contract_changed" {
		t.Fatalf("Proto Message 单值改 repeated 应触发 proto_contract_changed，实际 %+v", res)
	}
}

func TestSpecDriftV2FieldsAndMinCharsReverify(t *testing.T) {
	base := []drift.SpecSlotMeta{
		{
			SlotID:             "s1",
			Title:              "1. 入口",
			Ownership:          "auto",
			Required:           true,
			MinChars:           40,
			Instruction:        "梳理 HTTP 入口",
			AcceptanceCriteria: []string{"列出免密路由"},
			FocusGlobs:         []string{"handlers/**"},
		},
		{
			SlotID:      "s2",
			Title:       "2. 约束",
			Ownership:   "locked",
			Required:    false,
			MinChars:    20,
			Instruction: "保留人工约束",
		},
	}
	tpl := "# 标题\n\n## 1. 入口\n<!-- slot:s1 -->\n\n## 2. 约束\n<!-- slot:s2 -->\n"

	// 1. 仅修改 min_chars：输出 min_chars_reverify（change_kind="reverify"），不盲目触发重写
	onlyMinChars := []drift.SpecSlotMeta{
		{
			SlotID:             "s1",
			Title:              "1. 入口",
			Ownership:          "auto",
			Required:           true,
			MinChars:           120,
			Instruction:        "梳理 HTTP 入口",
			AcceptanceCriteria: []string{"列出免密路由"},
			FocusGlobs:         []string{"handlers/**"},
		},
		base[1],
	}
	gotMin := drift.ComputeSpecDrift(base, onlyMinChars, "p1", "p1", tpl, tpl)
	if len(gotMin) != 1 || gotMin[0].SlotID != "s1" || gotMin[0].Reason != "min_chars_reverify" || gotMin[0].ChangeKind != "reverify" {
		t.Fatalf("仅改 min_chars 预期 min_chars_reverify/reverify，实际 %+v", gotMin)
	}

	// 2. 修改 acceptance_criteria / focus_globs 触发 slot_modified
	acChanged := []drift.SpecSlotMeta{
		{
			SlotID:             "s1",
			Title:              "1. 入口",
			Ownership:          "auto",
			Required:           true,
			MinChars:           40,
			Instruction:        "梳理 HTTP 入口",
			AcceptanceCriteria: []string{"列出免密路由", "附 Mermaid 时序图"},
			FocusGlobs:         []string{"handlers/**"},
		},
		base[1],
	}
	gotAC := drift.ComputeSpecDrift(base, acChanged, "p1", "p1", tpl, tpl)
	if len(gotAC) != 1 || gotAC[0].Reason != "slot_modified" {
		t.Fatalf("修改 acceptance_criteria 预期 slot_modified，实际 %+v", gotAC)
	}

	globChanged := []drift.SpecSlotMeta{
		{
			SlotID:             "s1",
			Title:              "1. 入口",
			Ownership:          "auto",
			Required:           true,
			MinChars:           40,
			Instruction:        "梳理 HTTP 入口",
			AcceptanceCriteria: []string{"列出免密路由"},
			FocusGlobs:         []string{"handlers/**", "proto/**"},
		},
		base[1],
	}
	gotGlob := drift.ComputeSpecDrift(base, globChanged, "p1", "p1", tpl, tpl)
	if len(gotGlob) != 1 || gotGlob[0].Reason != "slot_modified" {
		t.Fatalf("修改 focus_globs 预期 slot_modified，实际 %+v", gotGlob)
	}
}

func TestDetectCodeDriftSkipsProposedDesignAnchorsInBothLoops(t *testing.T) {
	res := drift.DetectCodeDrift(context.Background(), drift.CodeDriftInput{
		PublishedCommitSHA: "aaa1111",
		RemoteHeadSHA:      "bbb2222",
		ChangedFiles: []gitsync.ChangedFile{
			{Path: "motion/estop_coordinator.h", Status: "D"},
			{Path: "motion/planner.cpp", Status: "M"},
		},
		Sections: []drift.SectionEvidenceInput{{
			SlotID:    "design_and_contracts",
			SlotTitle: "核心架构方案",
			Ownership: "hybrid",
			Evidences: []drift.AnchorEvidenceInput{
				{
					Scope:         "proposed",
					FilePath:      "motion/estop_coordinator.h",
					SymbolKind:    "class",
					FQSymbol:      "motion::EstopCoordinator",
					EvidenceLevel: "proposed_design",
				},
				{
					Scope:         "proposed",
					FilePath:      "motion/planner.cpp",
					SymbolKind:    "cpp_func",
					FQSymbol:      "motion::NewProposedFunc",
					EvidenceLevel: "proposed_design",
					SnippetHash:   "sha256:0000000000000000",
					LineStart:     10,
					LineEnd:       12,
				},
			},
		}},
	})
	if res.HasDrift || len(res.AffectedSlots) != 0 {
		t.Fatalf("proposed_design 锚点在双循环中均应跳过，不应误报漂移: %+v", res)
	}
}
