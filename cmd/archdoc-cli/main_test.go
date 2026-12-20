package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCLILintAndGateModes(t *testing.T) {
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

	mustWrite("AGENTS.md", "# AGENTS\n\n构建: go test ./...\n")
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

# 运动规划架构
`)

	var out, errBuf bytes.Buffer
	code := runCLI(context.Background(), []string{"lint", "--repo", dir, "--format", "json"}, &out, &errBuf)
	if code != 0 || !strings.Contains(out.String(), `"passed": true`) {
		t.Fatalf("期望 lint 通过，code=%d out=%s err=%s", code, out.String(), errBuf.String())
	}

	// 验证 gate 根据 code_paths 准确反查受影响文档
	out.Reset()
	errBuf.Reset()
	code = runCLI(context.Background(), []string{
		"gate", "--repo", dir, "--changed-files", "src/planner/estop.cpp,README.md", "--mode", "warn", "--format", "json",
	}, &out, &errBuf)
	if code != 0 {
		t.Fatalf("期望 warn 模式返回 0，实际 %d err=%s", code, errBuf.String())
	}
	var res gateResult
	if err := json.Unmarshal(out.Bytes(), &res); err != nil {
		t.Fatalf("解析 gate JSON 失败: %v out=%s", err, out.String())
	}
	if len(res.ImpactedDocs) != 1 || !strings.Contains(res.ImpactedDocs[0], "doc://motion/planner/architecture") {
		t.Fatalf("期望命中受影响活文档，实际: %+v", res.ImpactedDocs)
	}

	// 注入不合规文档验证 silent=0 / warn=0 / block=1
	mustWrite("docs/bad.md", "# 缺少 Frontmatter\n")
	for _, tc := range []struct {
		mode string
		want int
	}{
		{"silent", 0},
		{"warn", 0},
		{"block", 1},
	} {
		out.Reset()
		errBuf.Reset()
		got := runCLI(context.Background(), []string{"gate", "--repo", dir, "--mode", tc.mode}, &out, &errBuf)
		if got != tc.want {
			t.Fatalf("mode=%s 期望退出码 %d，实际 %d out=%s err=%s", tc.mode, tc.want, got, out.String(), errBuf.String())
		}
	}
}
