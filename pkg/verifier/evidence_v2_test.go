package verifier_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"code-archdoc/pkg/doctype"
	"code-archdoc/pkg/repomap"
	"code-archdoc/pkg/verifier"
)

func TestFourLevelEvidenceVerificationAndSnippetHash(t *testing.T) {
	repoRoot := t.TempDir()
	modRoot := filepath.Join(repoRoot, "order")
	payRoot := filepath.Join(repoRoot, "pay")
	secretRoot := filepath.Join(repoRoot, "billing")
	for _, d := range []string{modRoot, payRoot, secretRoot} {
		if err := os.MkdirAll(d, 0750); err != nil {
			t.Fatal(err)
		}
	}

	protoContent := `syntax = "proto3";
package order.v1;
service OrderService {
  rpc CreateOrder (CreateReq) returns (CreateResp);
}
message CreateReq { string id = 1; }
message CreateResp { bool ok = 1; }
`
	cppContent := "namespace order {\r\nclass OrderHandler {\r\npublic:\r\n  void HandleUnique() {}\r\n  void DupName() {}\r\n};\r\nvoid DupName() {}\r\n}\r\n"
	payProto := "syntax = \"proto3\";\npackage pay;\nmessage PayReq { int64 amt = 1; }\n"
	billingFile := "package billing\nfunc SecretFunc() {}\n"

	if err := os.WriteFile(filepath.Join(modRoot, "order.proto"), []byte(protoContent), 0640); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(modRoot, "handler.cpp"), []byte(cppContent), 0640); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(payRoot, "pay.proto"), []byte(payProto), 0640); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(secretRoot, "secret.go"), []byte(billingFile), 0640); err != nil {
		t.Fatal(err)
	}

	// 构建纯 Go RepoMap（含 order.proto 精确契约）
	pRes, err := repomap.ParseProtoFile(context.Background(), "order.proto", []byte(protoContent))
	if err != nil || pRes.Contract == nil {
		t.Fatalf("解析 proto 失败: %v", err)
	}
	rm := &repomap.RepoMap{
		ScopePath: "order",
		Files: []repomap.FileSummary{
			{RelPath: "order.proto", Language: "proto", LOC: 7},
			{RelPath: "handler.cpp", Language: "cpp", LOC: 8},
		},
		ProtoContracts: []repomap.ProtoFileContract{*pRes.Contract},
		CrossModuleBoundary: &repomap.CrossModuleBoundary{
			TargetModule:        "order",
			AuthorizedRepoFiles: []string{"pay/pay.proto"},
		},
	}

	v := verifier.New()
	res := v.Verify(verifier.VerifyInput{
		CommitSHA: "abc1234567890",
		RepoMap:   rm,
		ScopeRoot: modRoot,
		RepoRoot:  repoRoot,
		Slots: []doctype.SlotSpec{
			{SlotID: "sec1", Title: "1. 接口", Ownership: "auto", Required: true, MinChars: 10},
		},
		Policy: &doctype.VerifyPolicy{StrictSymbolCheck: false},
		Sections: []verifier.SectionInput{
			{
				SlotID:   "sec1",
				Title:    "1. 接口",
				Markdown: "订单服务通过 `order.proto` 暴露接口，并在 `handler.cpp` 中实现核心处理逻辑，同时依赖 `pay/pay.proto`。",
				CitedAnchors: []verifier.CitedAnchorCandidate{
					// 1. 精确契约 exact_contract
					{FilePath: "order.proto", SymbolKind: "proto_rpc", FQSymbol: "order.v1.OrderService/CreateOrder"},
					// 2. 文本命中 text_match（带显式行区间，且源码为 CRLF，验证 snippet_hash 归一化）
					{FilePath: "handler.cpp", SymbolKind: "function", FQSymbol: "HandleUnique", LineStart: 4, LineEnd: 4},
					// 3. 文件存在 file_exists（含授权 repo 白名单文件）
					{Scope: "repo", FilePath: "pay/pay.proto", SymbolKind: "file"},
					// 4. 歧义多处命中 -> 必须判 unverified，绝不静默取首个命中
					{FilePath: "handler.cpp", SymbolKind: "function", FQSymbol: "DupName"},
					// 5. 未授权跨模块 scope=repo -> 必须标 error 阻断 can_approve
					{Scope: "repo", FilePath: "billing/secret.go", SymbolKind: "function", FQSymbol: "SecretFunc"},
				},
			},
		},
	})

	evs := res.SectionEvidences["sec1"]
	levelByKey := make(map[string]verifier.EvidenceAnchor)
	for _, e := range evs {
		levelByKey[e.FilePath+"#"+e.FQSymbol] = e
	}

	exactEv, ok := levelByKey["order.proto#order.v1.OrderService/CreateOrder"]
	if !ok || exactEv.EvidenceLevel != verifier.EvidenceLevelExactContract {
		t.Fatalf("期望 exact_contract，实际 %+v", exactEv)
	}

	textEv, ok := levelByKey["handler.cpp#HandleUnique"]
	if !ok || textEv.EvidenceLevel != verifier.EvidenceLevelTextMatch {
		t.Fatalf("期望 text_match，实际 %+v", textEv)
	}
	wantHash := verifier.ComputeSnippetHash("  void HandleUnique() {}")
	if textEv.SnippetHash != wantHash || textEv.SnippetHashAlgo != verifier.SnippetHashAlgoV1 {
		t.Fatalf("CRLF 归一化 snippet_hash 不匹配: got=(%s,%s) want=(%s,%s)",
			textEv.SnippetHash, textEv.SnippetHashAlgo, wantHash, verifier.SnippetHashAlgoV1)
	}

	fileEv, ok := levelByKey["pay/pay.proto#"]
	if !ok || fileEv.EvidenceLevel != verifier.EvidenceLevelFileExists {
		t.Fatalf("期望授权白名单文件为 file_exists，实际 %+v", fileEv)
	}

	// 验证歧义符号未被自动降级为首个命中
	if _, leaked := levelByKey["handler.cpp#DupName"]; leaked {
		t.Fatalf("歧义多处命中 DupName 不应被自动采信为已验证锚点")
	}

	// 验证未授权 scope=repo 必触发 error 并阻断 can_approve
	if res.Report.CanApprove {
		t.Fatal("存在未授权 scope=repo 跨模块引用时 CanApprove 必须为 false")
	}
	foundUnauth := false
	foundAmbiguous := false
	for _, u := range res.Report.UnverifiedRefs {
		if u.Value == "SecretFunc" && u.Severity == "error" && u.Reason == "unauthorized_repo_scope" && u.Message != "" {
			foundUnauth = true
		}
		if u.Value == "DupName" && u.Reason == "ambiguous_multiple_matches" && u.Message != "" {
			foundAmbiguous = true
		}
	}
	if !foundUnauth || !foundAmbiguous {
		t.Fatalf("未检出预期告警: unauth=%v ambiguous=%v refs=%+v", foundUnauth, foundAmbiguous, res.Report.UnverifiedRefs)
	}
}

func TestTextMatchUsesQualifiedSuffixAndWordBoundary(t *testing.T) {
	modRoot := t.TempDir()
	srcPath := filepath.Join(modRoot, "order.cpp")
	content := strings.Join([]string{
		"namespace order {",
		"int OrderService::Pay(int amount) {",
		"    if (amount <= 0) return Err::PaymentFailed;",
		"    return 0;",
		"}",
		"}",
	}, "\n")
	if err := os.WriteFile(srcPath, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	v := verifier.New()
	res := v.Verify(verifier.VerifyInput{
		CommitSHA: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
		ScopeRoot: modRoot,
		Slots: []doctype.SlotSpec{
			{SlotID: "s1", Title: "1. 支付", Ownership: "auto", Required: true},
		},
		Sections: []verifier.SectionInput{{
			SlotID:   "s1",
			Title:    "1. 支付",
			Markdown: "支付入口说明，无内联文件路径。",
			CitedAnchors: []verifier.CitedAnchorCandidate{
				{FilePath: "order.cpp", FQSymbol: "order::OrderService::Pay"},
				{FilePath: "order.cpp", FQSymbol: "Pay"},
			},
		}},
	})
	evs := res.SectionEvidences["s1"]
	if len(evs) != 2 {
		t.Fatalf("期望 2 条唯一 text_match 证据（不被 PaymentFailed 误干扰），实际 %+v unverified=%+v", evs, res.Report.UnverifiedRefs)
	}
	for _, ev := range evs {
		if ev.EvidenceLevel != verifier.EvidenceLevelTextMatch || ev.LineStart != 2 || ev.LineEnd != 2 {
			t.Fatalf("期望 text_match 命中第 2 行，实际 %+v", ev)
		}
	}
}

func TestProtoWithDiagnosticsNeverExactContract(t *testing.T) {
	modRoot := t.TempDir()
	if err := os.WriteFile(filepath.Join(modRoot, "broken.proto"), []byte("service BrokenSvc { rpc Run"), 0640); err != nil {
		t.Fatal(err)
	}
	rm := &repomap.RepoMap{
		Files: []repomap.FileSummary{{RelPath: "broken.proto", Language: "proto", LOC: 1}},
		ParseDiagnostics: []repomap.ParseDiagnostic{
			{FilePath: "broken.proto", Message: "syntax error"},
		},
	}

	res := verifier.New().Verify(verifier.VerifyInput{
		CommitSHA: "deadbeef",
		RepoMap:   rm,
		ScopeRoot: modRoot,
		Slots:     []doctype.SlotSpec{{SlotID: "s1", Title: "1", Ownership: "auto", Required: true, MinChars: 5}},
		Sections: []verifier.SectionInput{{
			SlotID:   "s1",
			Markdown: "描述 `broken.proto` 接口。",
			CitedAnchors: []verifier.CitedAnchorCandidate{
				{FilePath: "broken.proto", SymbolKind: "proto_service", FQSymbol: "BrokenSvc"},
			},
		}},
	})
	for _, ev := range res.SectionEvidences["s1"] {
		if ev.EvidenceLevel == verifier.EvidenceLevelExactContract {
			t.Fatalf("含解析诊断的 proto 绝不得报告为 exact_contract: %+v", ev)
		}
	}
}

func TestGate4CannotBeDisabledAndCrossChunkStreamSecretDetection(t *testing.T) {
	falseVal := false
	v := verifier.New()
	res := v.Verify(verifier.VerifyInput{
		CommitSHA: "abc123",
		Slots:     []doctype.SlotSpec{{SlotID: "s1", Title: "1", Ownership: "auto", Required: true, MinChars: 10}},
		Policy: &doctype.VerifyPolicy{
			BlockOnSecretLeak: &falseVal, // 尝试关闭 Gate 4 -> 必须被强制忽略
		},
		Sections: []verifier.SectionInput{{
			SlotID:   "s1",
			Markdown: "示例配置如下，切勿泄露：\napi_key = \"sk-1234567890abcdef1234567890abcdef\"\n",
		}},
	})
	if res.Report.BlockerCount == 0 || res.Report.CanApprove {
		t.Fatalf("Gate 4 不可关闭：即使传入 block_on_secret_leak=false 也必须阻断！report=%+v", res.Report)
	}

	// 跨 SSE 分片流式凭据检测：将凭据从中间切开到两个连续分片
	streamScanner := verifier.NewStreamSecretScanner(nil)
	chunks := []string{
		"这里是正常的技术说明内容，",
		"下面是配置片段：token = \"ghp_1234567890",
		"abcdef1234567890abcdef123456\"，请妥善保管。",
	}
	totalFound := 0
	for _, ch := range chunks {
		findings := streamScanner.Feed(ch)
		totalFound += len(findings)
	}
	totalFound += len(streamScanner.Flush())
	if totalFound == 0 || !streamScanner.HasBlocked() {
		t.Fatal("跨 SSE 分片拼接的明文凭据未被 StreamSecretScanner 拦截！")
	}
}

func TestSafeJoinPreventsSymlinkEscapeInEvidenceCheck(t *testing.T) {
	outside := t.TempDir()
	outsideFile := filepath.Join(outside, "passwd.txt")
	if err := os.WriteFile(outsideFile, []byte("root:x:0:0"), 0640); err != nil {
		t.Fatal(err)
	}
	modRoot := t.TempDir()
	if err := os.Symlink(outsideFile, filepath.Join(modRoot, "leak.txt")); err != nil {
		t.Fatal(err)
	}

	rm := &repomap.RepoMap{
		Files: []repomap.FileSummary{{RelPath: "leak.txt", Language: "other", LOC: 1}},
	}
	res := verifier.New().Verify(verifier.VerifyInput{
		CommitSHA: "abc123",
		RepoMap:   rm,
		ScopeRoot: modRoot,
		Slots:     []doctype.SlotSpec{{SlotID: "s1", Title: "1", Ownership: "auto", Required: true, MinChars: 5}},
		Sections: []verifier.SectionInput{{
			SlotID:   "s1",
			Markdown: "普通正文内容满足长度要求。",
			CitedAnchors: []verifier.CitedAnchorCandidate{
				{FilePath: "leak.txt", SymbolKind: "file"},
				{FilePath: "../escape.txt", SymbolKind: "file"},
			},
		}},
	})
	if res.Report.CanApprove {
		t.Fatal("沙箱外符号链接或目录穿越证据必须阻断 CanApprove")
	}
}

func TestInlinePathSymlinkEscapeAndExplicitRangeWordBoundary(t *testing.T) {
	outside := t.TempDir()
	outsideFile := filepath.Join(outside, "secret.go")
	if err := os.WriteFile(outsideFile, []byte("package outside\n"), 0640); err != nil {
		t.Fatal(err)
	}
	modRoot := t.TempDir()
	if err := os.Symlink(outsideFile, filepath.Join(modRoot, "pkg/leak.go")); err != nil {
		// 先建子目录
		if mkErr := os.MkdirAll(filepath.Join(modRoot, "pkg"), 0750); mkErr != nil {
			t.Fatal(mkErr)
		}
		if err := os.Symlink(outsideFile, filepath.Join(modRoot, "pkg/leak.go")); err != nil {
			t.Fatal(err)
		}
	}
	orderFile := filepath.Join(modRoot, "src/order.cpp")
	if err := os.MkdirAll(filepath.Dir(orderFile), 0750); err != nil {
		t.Fatal(err)
	}
	content := strings.Join([]string{
		"namespace order {",
		"void PaymentFailed() {}",
		"void Pay() {}",
		"}",
	}, "\n")
	if err := os.WriteFile(orderFile, []byte(content), 0640); err != nil {
		t.Fatal(err)
	}

	rm := &repomap.RepoMap{
		Files: []repomap.FileSummary{{RelPath: "src/order.cpp", Language: "cpp", LOC: 4}},
	}
	res := verifier.New().Verify(verifier.VerifyInput{
		CommitSHA: "abc123",
		RepoMap:   rm,
		ScopeRoot: modRoot,
		Slots:     []doctype.SlotSpec{{SlotID: "s1", Title: "1", Ownership: "auto", Required: true, MinChars: 5}},
		Sections: []verifier.SectionInput{{
			SlotID:   "s1",
			Markdown: "正文中引用了越界符号链接 `pkg/leak.go`。",
			CitedAnchors: []verifier.CitedAnchorCandidate{{
				FilePath:  "src/order.cpp",
				FQSymbol:  "order::OrderService::Pay",
				LineStart: 2,
				LineEnd:   2, // 该行只有 PaymentFailed()，不得被 Pay 子串误命中
			}},
		}},
	})
	if res.Report.CanApprove {
		t.Fatalf("内联路径符号链接逃逸必须阻断审批: report=%+v", res.Report)
	}
	for _, ev := range res.SectionEvidences["s1"] {
		if ev.FilePath == "pkg/leak.go" {
			t.Fatalf("内联越界符号链接不得记为已验证证据: %+v", ev)
		}
		if ev.FQSymbol == "order::OrderService::Pay" {
			t.Fatalf("显式行区间仅含 PaymentFailed 时不得被 Pay 误命中: %+v", ev)
		}
	}
}

func TestStreamSecretScannerRepeatedAndUTF8Safe(t *testing.T) {
	scanner := verifier.NewStreamSecretScanner(nil)
	const secret = "ghp_1234567890abcdef1234567890abcdef123456"

	// 1. 首次出现完整凭据：拦截
	if got := scanner.Feed("a=" + secret); len(got) == 0 {
		t.Fatal("首次明文凭据未被拦截")
	}
	// 2. 紧随良性文本：不得因尾窗残留误报
	if got := scanner.Feed(" benign"); len(got) != 0 {
		t.Fatalf("紧随良性分片不应误报: %+v", got)
	}
	// 3. 同一凭据再次完整出现：必须再次拦截
	if got := scanner.Feed(" b=" + secret); len(got) == 0 {
		t.Fatal("重复出现的同一明文凭据未被拦截")
	}
	// 4. 滑出 256B 尾窗（夹杂多字节中文验证 UTF-8 安全切分）后再次跨分片出现：仍必须拦截
	if got := scanner.Feed(strings.Repeat("中文填充", 40)); len(got) != 0 {
		t.Fatalf("中文填充良性分片不应误报: %+v", got)
	}
	if got := scanner.Feed(" c=ghp_1234567890"); len(got) != 0 {
		t.Fatalf("不完整前缀不应误报: %+v", got)
	}
	if got := scanner.Feed("abcdef1234567890abcdef123456 end"); len(got) == 0 {
		t.Fatal("滑出尾窗后再次跨分片出现的明文凭据未被拦截")
	}
	if len(scanner.Findings()) != 1 {
		t.Fatalf("累计 Findings 应保持按指纹去重为 1 项，实际 %d", len(scanner.Findings()))
	}
}

func TestVerifierFeatureDesignProposedExemptionRealCodeFirstPromotionAndHardBlocks(t *testing.T) {
	dir := t.TempDir()
	existingPath := filepath.Join(dir, "motion", "planner.cpp")
	if err := os.MkdirAll(filepath.Dir(existingPath), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(existingPath, []byte("namespace motion {\nvoid Submit() {}\n}\n"), 0o640); err != nil {
		t.Fatal(err)
	}

	v := verifier.New()
	slots := []doctype.SlotSpec{{
		SlotID: "design_and_contracts", Title: "设计契约", Ownership: "hybrid", Required: true, MinChars: 20,
	}}
	strictPolicy := &doctype.VerifyPolicy{StrictSymbolCheck: true}

	// 1. 代码尚未落地：Step 1 proposed 锚点 + Step 2 反引号命中 ProposedItems 与邻近 [拟新增] 均豁免为 proposed_design
	res1 := v.Verify(verifier.VerifyInput{
		CommitSHA:  "abc1234",
		ScopeRoot:  dir,
		IntentKind: "feature_design",
		ProposedItems: []verifier.ProposedItemSpec{
			{FilePath: "motion/estop_coordinator.h", SymbolKind: "class", FQSymbol: "motion::EstopCoordinator"},
		},
		Slots:  slots,
		Policy: strictPolicy,
		Sections: []verifier.SectionInput{{
			SlotID:   "design_and_contracts",
			Title:    "设计契约",
			Markdown: "基于 `motion/planner.cpp` 扩展，计划新增 `motion/estop_coordinator.h` 与 [拟新增] `motion/estop_state.cpp`，完整描述联动仲裁逻辑。",
			CitedAnchors: []verifier.CitedAnchorCandidate{
				{Scope: "", FilePath: "motion/planner.cpp", SymbolKind: "cpp_func", FQSymbol: "Submit", LineStart: 2, LineEnd: 2},
				{Scope: "proposed", FilePath: "motion/estop_coordinator.h", SymbolKind: "class", FQSymbol: "motion::EstopCoordinator"},
			},
		}},
	})
	if !res1.Report.CanApprove || res1.Report.ErrorCount != 0 {
		t.Fatalf("feature_design 拟新增契约应豁免 file_not_found，实际 report=%+v", res1.Report)
	}
	foundProposed := map[string]bool{}
	for _, a := range res1.SectionEvidences["design_and_contracts"] {
		if a.EvidenceLevel == verifier.EvidenceLevelProposedDesign {
			foundProposed[a.FilePath] = true
		}
	}
	if !foundProposed["motion/estop_coordinator.h"] || !foundProposed["motion/estop_state.cpp"] {
		t.Fatalf("期望两条未落地文件均归为 proposed_design，实际=%+v", res1.SectionEvidences["design_and_contracts"])
	}

	// 2. 代码真实落地后刷新：真实代码优先自动转正为 text_match / file_exists（不再是 proposed_design）
	landedFile := filepath.Join(dir, "motion", "estop_coordinator.h")
	if err := os.WriteFile(landedFile, []byte("namespace motion {\nclass EstopCoordinator {};\n}\n"), 0o640); err != nil {
		t.Fatal(err)
	}
	res2 := v.Verify(verifier.VerifyInput{
		CommitSHA:  "def5678",
		ScopeRoot:  dir,
		IntentKind: "feature_design",
		ProposedItems: []verifier.ProposedItemSpec{
			{FilePath: "motion/estop_coordinator.h", SymbolKind: "class", FQSymbol: "motion::EstopCoordinator"},
		},
		Slots:  slots,
		Policy: strictPolicy,
		Sections: []verifier.SectionInput{{
			SlotID:   "design_and_contracts",
			Title:    "设计契约",
			Markdown: "落地后验证 `motion/estop_coordinator.h` 协调器类实现，满足最小长度要求。",
			CitedAnchors: []verifier.CitedAnchorCandidate{
				{Scope: "proposed", FilePath: "motion/estop_coordinator.h", SymbolKind: "class", FQSymbol: "EstopCoordinator"},
			},
		}},
	})
	promoted := false
	for _, a := range res2.SectionEvidences["design_and_contracts"] {
		if a.FilePath == "motion/estop_coordinator.h" && a.FQSymbol == "EstopCoordinator" {
			if a.EvidenceLevel != verifier.EvidenceLevelTextMatch {
				t.Fatalf("代码真实落地后应优先自动转正为 text_match，实际 %s", a.EvidenceLevel)
			}
			if a.Scope == "proposed" {
				t.Fatalf("转正后 Scope 不应保留 proposed: %+v", a)
			}
			promoted = true
		}
	}
	if !promoted {
		t.Fatalf("未找到已转正的 motion/estop_coordinator.h 锚点: %+v", res2.SectionEvidences["design_and_contracts"])
	}

	// 3. feature_design 下 path_escape / 越权 scope="repo" 依然硬阻断
	res3 := v.Verify(verifier.VerifyInput{
		CommitSHA:  "abc1234",
		ScopeRoot:  dir,
		IntentKind: "feature_design",
		Slots:      slots,
		Policy:     strictPolicy,
		Sections: []verifier.SectionInput{{
			SlotID:   "design_and_contracts",
			Title:    "设计契约",
			Markdown: "越权路径测试正文内容，满足最小字符长度校验要求。",
			CitedAnchors: []verifier.CitedAnchorCandidate{
				{Scope: "proposed", FilePath: "../etc/passwd"},
				{Scope: "repo", FilePath: "other_module/secret.cpp"},
			},
		}},
	})
	if res3.Report.CanApprove || res3.Report.ErrorCount < 2 {
		t.Fatalf("feature_design 下越权与目录穿越必须继续硬阻断，实际 report=%+v", res3.Report)
	}

	// 4. 精确配对校验：已有文件仅豁免显式声明的 (file_path, fq_symbol) 拟新增符号，
	// 严禁掩盖同已有文件内其他未声明的幻觉符号，也不得将拟新增符号错误豁免到其他不存在的文件上
	res4 := v.Verify(verifier.VerifyInput{
		CommitSHA:  "abc1234",
		ScopeRoot:  dir,
		IntentKind: "feature_design",
		ProposedItems: []verifier.ProposedItemSpec{
			{FilePath: "motion/planner.cpp", SymbolKind: "function", FQSymbol: "Planner::BroadcastEstop"},
		},
		Slots:  slots,
		Policy: strictPolicy,
		Sections: []verifier.SectionInput{{
			SlotID:   "design_and_contracts",
			Title:    "设计契约",
			Markdown: "在已有 `motion/planner.cpp` 中扩展急停广播方法，并测试幻觉符号拦截。",
			CitedAnchors: []verifier.CitedAnchorCandidate{
				// 已在 ProposedItems 中为 motion/planner.cpp 声明 -> 应豁免为 proposed_design
				{Scope: "", FilePath: "motion/planner.cpp", SymbolKind: "function", FQSymbol: "Planner::BroadcastEstop"},
				// 同已有文件内的未声明幻觉符号 -> 必须报错 text_not_found
				{Scope: "", FilePath: "motion/planner.cpp", SymbolKind: "function", FQSymbol: "Planner::HallucinatedOldMethod"},
				// 不相关的不存在文件借用同一符号名 -> 必须报错 file_not_found
				{Scope: "", FilePath: "motion/unrelated_fake.cpp", SymbolKind: "function", FQSymbol: "Planner::BroadcastEstop"},
			},
		}},
	})
	if res4.Report.CanApprove || res4.Report.ErrorCount != 2 {
		t.Fatalf("已有文件未声明幻觉符号与不相关不存在文件必须报错 (期望 ErrorCount=2)，实际 report=%+v", res4.Report)
	}
	foundDeclaredProposed := false
	for _, a := range res4.SectionEvidences["design_and_contracts"] {
		if a.FilePath == "motion/planner.cpp" && a.FQSymbol == "Planner::BroadcastEstop" && a.EvidenceLevel == verifier.EvidenceLevelProposedDesign {
			foundDeclaredProposed = true
		}
	}
	if !foundDeclaredProposed {
		t.Fatalf("已声明的 (motion/planner.cpp, Planner::BroadcastEstop) 应归入 proposed_design，实际=%+v", res4.SectionEvidences["design_and_contracts"])
	}
}
