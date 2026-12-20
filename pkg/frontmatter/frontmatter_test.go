package frontmatter

import (
	"os"
	"path/filepath"
	"testing"
)

func TestParseAndMetadataSpecs(t *testing.T) {
	md := `---
id: "doc://motion/planner/architecture"
layer: "service"
subsystem: "motion"
service: "svc-motion-planner"
doc_kind: "architecture"
status: "active"
owner: "team-motion-core"
sil_level: "SIL-2"
depends_on:
  - "doc://sys/safety/interlock"
  - "contract://cros/bus.v1.EtherCATService"
code_paths:
  - "src/planner/**"
  - "proto/*.proto"
---

# 运动规划服务架构

正文内容。
`
	fm, body, hasFM, err := Parse(md)
	if err != nil || !hasFM || fm == nil {
		t.Fatalf("期望解析成功，得到 hasFM=%v err=%v fm=%+v", hasFM, err, fm)
	}
	if fm.ID != "doc://motion/planner/architecture" || fm.SILLevel != "SIL-2" || len(fm.DependsOn) != 2 || len(fm.CodePaths) != 2 {
		t.Fatalf("Frontmatter 字段不匹配: %+v", fm)
	}
	if title := ExtractTitleFromBody(body); title != "运动规划服务架构" {
		t.Fatalf("ExtractTitleFromBody = %q", title)
	}

	cat, err := ParseCatalog([]byte(`
version: "1.0"
subsystems:
  - id: "motion"
    name: "运动控制"
    arch_repo: "git@internal:arch/arch-subsys-motion.git"
    owner: "team-motion-arch"
    services:
      - name: "svc-motion-planner"
        repo: "git@internal:motion/svc-motion-planner.git"
        id_prefix: "doc://motion/planner/"
        owner: "team-motion-core"
`))
	if err != nil || len(cat.Subsystems) != 1 || len(cat.Subsystems[0].Services) != 1 {
		t.Fatalf("ParseCatalog 失败: err=%v cat=%+v", err, cat)
	}

	gloss, err := ParseGlossary([]byte(`
version: "1.0"
terms:
  - canonical: "急停"
    aliases: ["E-Stop", "STO"]
    domain: "safety"
`))
	if err != nil || len(gloss.Terms) != 1 || gloss.Terms[0].Canonical != "急停" {
		t.Fatalf("ParseGlossary 失败: err=%v gloss=%+v", err, gloss)
	}

	man, err := ParseReleaseManifest([]byte(`
release: "V2.1.0"
frozen_at: "2026-12-20"
arch_repos:
  arch-system: "a1b2c3d4"
service_repos:
  svc-motion-planner: "99aabbcc"
`))
	if err != nil || man.Release != "V2.1.0" || man.ServiceRepos["svc-motion-planner"] != "99aabbcc" {
		t.Fatalf("ParseReleaseManifest 失败: err=%v man=%+v", err, man)
	}
}

func TestLintRepoAndGates(t *testing.T) {
	dir := t.TempDir()
	mustWrite := func(rel, content string) {
		full := filepath.Join(dir, rel)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	// 1. 合法仓库场景
	mustWrite("AGENTS.md", "# AGENTS\n\n- 构建: go test ./...\n")
	mustWrite("docs/architecture.md", `---
id: "doc://motion/planner/architecture"
layer: "service"
subsystem: "motion"
service: "svc-motion-planner"
doc_kind: "architecture"
status: "active"
owner: "team-motion"
code_paths:
  - "src/planner/**"
---

# 架构

`+"```mermaid\nflowchart LR\n  A[Start] --> B[End]\n```\n")
	report, err := LintRepo(dir, LintOptions{})
	if err != nil {
		t.Fatalf("LintRepo 失败: %v", err)
	}
	if !report.Passed || report.CheckedFiles != 2 || report.Errors != 0 {
		t.Fatalf("期望合法仓库通过校验，实际: %+v", report)
	}

	// 2. 注入重复 ID、明文凭据、非法 Mermaid、超长 AGENTS.md
	mustWrite("docs/dup.md", `---
id: "doc://motion/planner/architecture"
layer: "service"
subsystem: "motion"
service: "svc-motion-planner"
doc_kind: "adr"
status: "active"
owner: "team-motion"
---

token = "glpat-abcdefghijklmnop1234"
`+"```mermaid\npie\n  \"a\": 1\n```\n")
	longAgents := "# AGENTS\n"
	for i := 0; i < 105; i++ {
		longAgents += "- line\n"
	}
	mustWrite("AGENTS.md", longAgents)

	report2, err := LintRepo(dir, LintOptions{MaxAgentsLines: 100})
	if err != nil {
		t.Fatalf("LintRepo 失败: %v", err)
	}
	if report2.Passed {
		t.Fatalf("期望含重复ID/凭据/非法Mermaid的仓库失败，实际: %+v", report2)
	}
	var gotDup, gotSecret, gotMermaid, gotLong bool
	for _, iss := range report2.Issues {
		switch iss.RuleID {
		case "frontmatter_duplicate_id":
			gotDup = true
		case "secret_token_prefix", "secret_key_blacklist":
			gotSecret = true
		case "mermaid_disallowed_type":
			gotMermaid = true
		case "agents_md_too_long":
			gotLong = true
		}
	}
	if !gotDup || !gotSecret || !gotMermaid || !gotLong {
		t.Fatalf("缺少预期告警/错误: dup=%v secret=%v mermaid=%v long=%v issues=%+v", gotDup, gotSecret, gotMermaid, gotLong, report2.Issues)
	}
}

func TestMatchCodePaths(t *testing.T) {
	changed := []string{
		"src/planner/estop.cpp",
		"src/planner/sub/traj.h",
		"proto/motion.proto",
		"README.md",
	}
	hits := MatchCodePaths(changed, []string{"src/planner/**", "proto/*.proto"})
	if len(hits) != 3 {
		t.Fatalf("期望命中 3 个变更文件，实际为 %v", hits)
	}
}
