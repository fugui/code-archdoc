package doctype_test

import (
	"reflect"
	"strings"
	"testing"

	"code-archdoc/pkg/doctype"
)

func TestBlueprintV2RoundTripAllBuiltinTemplates(t *testing.T) {
	root := t.TempDir()
	reg, err := doctype.NewRegistry(root)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := reg.SeedBuiltin(); err != nil {
		t.Fatalf("SeedBuiltin 失败: %v", err)
	}
	bundles, err := reg.LoadAll()
	if err != nil {
		t.Fatalf("LoadAll 失败: %v", err)
	}
	if len(bundles) != 5 {
		t.Fatalf("期望 5 套内置模板，实际 %d", len(bundles))
	}

	for _, b := range bundles {
		t.Run(b.Slug, func(t *testing.T) {
			bp1 := doctype.DecompileBlueprint(b.TemplateMD, b.Meta.Slots)
			tpl1, slots1 := doctype.CompileBlueprint(bp1)

			// 二次往返必须严格字节级幂等
			bp2 := doctype.DecompileBlueprint(tpl1, slots1)
			tpl2, slots2 := doctype.CompileBlueprint(bp2)
			if tpl1 != tpl2 {
				t.Fatalf("template.md 往返非幂等:\n--- first ---\n%s\n--- second ---\n%s", tpl1, tpl2)
			}
			if !reflect.DeepEqual(slots1, slots2) {
				t.Fatalf("slots 往返不一致:\nfirst=%+v\nsecond=%+v", slots1, slots2)
			}
			if len(slots1) != len(b.Meta.Slots) {
				t.Fatalf("槽位数量丢失: want %d got %d", len(b.Meta.Slots), len(slots1))
			}

			// DSL v2 往返
			dsl1 := doctype.SerializeBlueprintDSL(bp1)
			parsed, diags := doctype.ParseBlueprintDSL(dsl1)
			for _, d := range diags {
				if d.Severity == "error" {
					t.Fatalf("序列化后的内置 DSL 解析出现错误 (line %d): %s\nDSL:\n%s", d.Line, d.Message, dsl1)
				}
			}
			dsl2 := doctype.SerializeBlueprintDSL(parsed)
			if dsl1 != dsl2 {
				t.Fatalf("DSL v2 往返非幂等:\n--- dsl1 ---\n%s\n--- dsl2 ---\n%s", dsl1, dsl2)
			}
			tplFromDSL, slotsFromDSL := doctype.CompileBlueprint(parsed)
			if tplFromDSL != tpl1 {
				t.Fatalf("DSL 编译结果与直接编译不一致:\n--- direct ---\n%s\n--- dsl ---\n%s", tpl1, tplFromDSL)
			}
			if !reflect.DeepEqual(slotsFromDSL, slots1) {
				t.Fatalf("DSL 槽位编译结果不一致:\ndirect=%+v\ndsl=%+v", slots1, slotsFromDSL)
			}
		})
	}
}

func TestBlueprintV2FreeformAndMermaidFencePassthrough(t *testing.T) {
	templateMD := strings.Join([]string{
		"# 自定义架构模板",
		"",
		"静态导语，包含 Mermaid 示例：",
		"```mermaid",
		"flowchart LR",
		"  A[Gateway] --> B[Service]",
		"```",
		"",
		"内嵌无标题段落：",
		"<!-- slot:embedded_intro -->",
		"",
		"## 1. 对外接口与鉴权入口",
		"<!-- slot:attack_surface -->",
		"",
	}, "\n")

	slots := []doctype.SlotSpec{
		{
			SlotID:      "embedded_intro",
			Title:       "内嵌摘要",
			Ownership:   "hybrid",
			Required:    false,
			MinChars:    20,
			Instruction: "概括系统背景",
		},
		{
			SlotID:      "attack_surface",
			Title:       "1. 对外接口与鉴权入口",
			Ownership:   "auto",
			Required:    true,
			MinChars:    60,
			FocusGlobs:  []string{"handlers/**", "proto/**", "pkg/security/**"},
			Instruction: "梳理对外 HTTP 和 RPC 入口，说明授权检查发生在哪里。\n每条关键接口都要引用真实文件和函数。",
			AcceptanceCriteria: []string{
				"用 Mermaid 时序图展示从网关到业务处理函数的请求过程",
				"区分免密路由和受保护路由，标出角色检查点",
			},
		},
	}

	bp := doctype.DecompileBlueprint(templateMD, slots)
	dsl := doctype.SerializeBlueprintDSL(bp)
	if !strings.Contains(dsl, "```mermaid") {
		t.Fatalf("普通 mermaid 围栏块未被保留:\n%s", dsl)
	}
	parsed, diags := doctype.ParseBlueprintDSL(dsl)
	for _, d := range diags {
		if d.Severity == "error" {
			t.Fatalf("合法自由排版 DSL 解析报错 (line %d): %s", d.Line, d.Message)
		}
	}
	tplOut, slotsOut := doctype.CompileBlueprint(parsed)
	if !strings.Contains(tplOut, "<!-- slot:embedded_intro -->") || !strings.Contains(tplOut, "<!-- slot:attack_surface -->") {
		t.Fatalf("编译后缺失槽位标记:\n%s", tplOut)
	}
	if !reflect.DeepEqual(slotsOut, slots) {
		t.Fatalf("自由排版槽位往返不一致:\nwant=%+v\ngot=%+v", slots, slotsOut)
	}
}

func TestBlueprintV2DSLValidationErrors(t *testing.T) {
	cases := []struct {
		name    string
		dsl     string
		wantSub string
	}{
		{
			name:    "deprecated_ir_facets",
			dsl:     "## 1. 章节\n\n```slot sec_one\nownership: auto\nrequired: true\nir_facets: [\"tree\"]\n```\n",
			wantSub: "ir_facets",
		},
		{
			name:    "deprecated_token_budget",
			dsl:     "## 1. 章节\n\n```slot sec_one\nownership: auto\nrequired: true\ntoken_budget: 8000\n```\n",
			wantSub: "token_budget",
		},
		{
			name:    "deprecated_source_tools",
			dsl:     "## 1. 章节\n\n```slot sec_one\nownership: auto\nrequired: true\nenable_source_tools: true\n```\n",
			wantSub: "enable_source_tools",
		},
		{
			name:    "invalid_focus_glob_traversal",
			dsl:     "## 1. 章节\n\n```slot sec_one\nownership: auto\nrequired: true\nfocus_globs: [\"../etc/passwd\"]\n```\n",
			wantSub: "focus_globs",
		},
		{
			name:    "invalid_focus_glob_abs",
			dsl:     "## 1. 章节\n\n```slot sec_one\nownership: auto\nrequired: true\nfocus_globs: [\"/etc/passwd\"]\n```\n",
			wantSub: "focus_globs",
		},
		{
			name:    "duplicate_slot_id",
			dsl:     "## 1. A\n\n```slot dup_id\nownership: auto\nrequired: true\n```\n\n## 2. B\n\n```slot dup_id\nownership: hybrid\nrequired: false\n```\n",
			wantSub: "重复",
		},
		{
			name:    "unclosed_slot_fence",
			dsl:     "## 1. A\n\n```slot open_slot\nownership: auto\nrequired: true\n",
			wantSub: "未闭合",
		},
		{
			name:    "invalid_ownership",
			dsl:     "## 1. A\n\n```slot bad_own\nownership: manual\nrequired: true\n```\n",
			wantSub: "ownership",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, diags := doctype.ParseBlueprintDSL(tc.dsl)
			found := false
			for _, d := range diags {
				if d.Severity == "error" && d.Line > 0 && strings.Contains(d.Message, tc.wantSub) {
					found = true
					break
				}
			}
			if !found {
				t.Fatalf("期望命中包含 %q 且带行号的 error 诊断，实际: %+v", tc.wantSub, diags)
			}
		})
	}
}
