package repomap_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"code-archdoc/pkg/repomap"
)

func TestParseProtoFileFingerprintPrecisionAndDiagnostics(t *testing.T) {
	baseProto := `
syntax = "proto3";
package trade.v1;

import "common/types.proto";

option (cros.service_group) = "trade";

// 订单服务 api_key=sk-1234567890abcdef1234567890abcdef
service OrderService {
  option (cros.timeout_ms) = "3000";
  rpc CreateOrder (CreateOrderReq) returns (CreateOrderResp);
  rpc StreamEvents (EventReq) returns (stream EventResp);
}

message CreateOrderReq {
  string order_id = 1;
  int64 amount = 2;
  oneof payment_method {
    string card_no = 3;
    string wallet_id = 4;
  }
}
`
	resBase, err := repomap.ParseProtoFile(context.Background(), "proto/order.proto", []byte(baseProto))
	if err != nil {
		t.Fatalf("ParseProtoFile 失败: %v", err)
	}
	if len(resBase.Diagnostics) != 0 {
		t.Fatalf("合法 proto 不应产生诊断: %+v", resBase.Diagnostics)
	}
	if resBase.Contract == nil || len(resBase.Contract.Services) != 1 || len(resBase.Contract.Messages) != 1 {
		t.Fatalf("解析结果异常: %+v", resBase.Contract)
	}
	if strings.Contains(resBase.Contract.Services[0].Comment, "sk-1234567890") {
		t.Fatalf("注释中的凭据未被脱敏: %q", resBase.Contract.Services[0].Comment)
	}
	baseSvcFP := resBase.Contract.Services[0].ContentFingerprint
	baseMsgFP := resBase.Contract.Messages[0].ContentFingerprint

	// 1. 回归断言：RPC 改名（数量不变）必须改变 Service 指纹
	renamedRPCProto := strings.Replace(baseProto, "rpc CreateOrder", "rpc PlaceOrder", 1)
	resRenamed, err := repomap.ParseProtoFile(context.Background(), "proto/order.proto", []byte(renamedRPCProto))
	if err != nil || resRenamed.Contract == nil {
		t.Fatalf("解析改名 proto 失败: err=%v", err)
	}
	if resRenamed.Contract.Services[0].ContentFingerprint == baseSvcFP {
		t.Fatalf("RPC 改名（数量不变）未触发 Service 指纹变化: %s", baseSvcFP)
	}

	// 2. 回归断言：单值字段改为 repeated 必须改变 Message 指纹
	repeatedProto := strings.Replace(baseProto, "string order_id = 1;", "repeated string order_id = 1;", 1)
	resRepeated, err := repomap.ParseProtoFile(context.Background(), "proto/order.proto", []byte(repeatedProto))
	if err != nil || resRepeated.Contract == nil {
		t.Fatalf("解析 repeated proto 失败: err=%v", err)
	}
	if resRepeated.Contract.Messages[0].ContentFingerprint == baseMsgFP {
		t.Fatalf("单值改 repeated 未触发 Message 指纹变化: %s", baseMsgFP)
	}

	// 3. 回归断言：普通字段改为 optional 必须改变 Message 指纹
	optionalProto := strings.Replace(baseProto, "int64 amount = 2;", "optional int64 amount = 2;", 1)
	resOptional, err := repomap.ParseProtoFile(context.Background(), "proto/order.proto", []byte(optionalProto))
	if err != nil || resOptional.Contract == nil {
		t.Fatalf("解析 optional proto 失败: err=%v", err)
	}
	if resOptional.Contract.Messages[0].ContentFingerprint == baseMsgFP {
		t.Fatalf("普通字段改 optional 未触发 Message 指纹变化: %s", baseMsgFP)
	}

	// 4. 回归断言：oneof 分组名变更或移出 oneof 必须改变 Message 指纹
	oneofRenamedProto := strings.Replace(baseProto, "oneof payment_method", "oneof pay_channel", 1)
	resOneof, err := repomap.ParseProtoFile(context.Background(), "proto/order.proto", []byte(oneofRenamedProto))
	if err != nil || resOneof.Contract == nil {
		t.Fatalf("解析 oneof proto 失败: err=%v", err)
	}
	if resOneof.Contract.Messages[0].ContentFingerprint == baseMsgFP {
		t.Fatalf("oneof 分组变更未触发 Message 指纹变化: %s", baseMsgFP)
	}

	// 5. 语法损坏的 .proto 必须输出诊断且 Contract 为 nil（不得报告为已验证）
	brokenProto := `syntax = "proto3"; service Broken { rpc MissingParens ;`
	resBroken, err := repomap.ParseProtoFile(context.Background(), "proto/broken.proto", []byte(brokenProto))
	if err != nil {
		t.Fatalf("语法错误应通过诊断返回而非中断错误: %v", err)
	}
	if resBroken.Contract != nil || len(resBroken.Diagnostics) == 0 {
		t.Fatalf("损坏 proto 应返回诊断且 Contract==nil，实际 contract=%+v diags=%+v", resBroken.Contract, resBroken.Diagnostics)
	}
}

func TestBuildRepoMapAndCrossModuleBoundary(t *testing.T) {
	filesContent := map[string]string{
		"CMakeLists.txt":         "cmake_minimum_required(VERSION 3.16)\nadd_subdirectory(order)\nadd_subdirectory(pay)\nadd_subdirectory(common)\n",
		"order/CMakeLists.txt":   "add_library(order_lib main.cpp)\ntarget_link_libraries(order_lib PRIVATE pay_lib common_lib)\ninclude_directories(${CMAKE_SOURCE_DIR}/common/include)\n",
		"order/main.cpp":         "#include <iostream>\nint main() { return 0; }\n",
		"order/order.proto":      "syntax = \"proto3\";\npackage order;\nimport \"pay/pay.proto\";\nimport \"unauthorized/secret.proto\";\nservice OrderSvc {\n  rpc Submit (OrderReq) returns (OrderResp);\n}\nmessage OrderReq { string id = 1; }\nmessage OrderResp { bool ok = 1; }\n",
		"pay/CMakeLists.txt":     "add_library(pay_lib pay.cpp)\n",
		"pay/pay.cpp":            "int charge() { return 0; }\n",
		"pay/pay.proto":          "syntax = \"proto3\";\npackage pay;\nservice PaySvc {\n  rpc Charge (ChargeReq) returns (ChargeResp);\n}\nmessage ChargeReq { int64 amt = 1; }\nmessage ChargeResp { int32 code = 1; }\n",
		"common/include/types.h": "#pragma once\nstruct Money { long cents; };\n",
		"common/util.cpp":        "int util() { return 1; }\n",
		"common/CMakeLists.txt":  "add_library(common_lib util.cpp)\n",
	}

	var entries []repomap.FileInput
	for p, body := range filesContent {
		entries = append(entries, repomap.FileInput{
			RelPath:  p,
			Language: repomap.DetectLanguage(p),
			Size:     int64(len(body)),
		})
	}
	reader := func(rel string) ([]byte, error) {
		body, ok := filesContent[rel]
		if !ok {
			return nil, os.ErrNotExist
		}
		return []byte(body), nil
	}

	rm, err := repomap.BuildRepoMap(context.Background(), repomap.BuildOptions{
		ScopePath:           "order",
		TargetModule:        "order",
		Modules:             []string{"order", "pay", "common"},
		Files:               entries,
		SkippedFiles:        4,
		SkippedNoiseSummary: map[string]int{"third_party": 4},
		Reader:              reader,
	})
	if err != nil {
		t.Fatalf("BuildRepoMap 失败: %v", err)
	}
	if rm.TotalFiles != len(entries) || rm.TotalLOC <= 0 || rm.SkippedFiles != 4 {
		t.Fatalf("基础统计异常: files=%d loc=%d skipped=%d", rm.TotalFiles, rm.TotalLOC, rm.SkippedFiles)
	}
	if len(rm.ProtoContracts) != 2 {
		t.Fatalf("期望解析 2 份 proto 契约，实际 %d", len(rm.ProtoContracts))
	}
	if len(rm.EntryMarkers) == 0 {
		t.Fatal("期望识别入口/构建标记文件")
	}
	if rm.CrossModuleBoundary == nil {
		t.Fatal("期望构建 CrossModuleBoundary")
	}

	// order 应识别对 pay 与 common 的出向依赖
	outSet := make(map[string]bool)
	for _, m := range rm.CrossModuleBoundary.OutboundModules {
		outSet[m] = true
	}
	if !outSet["pay"] || !outSet["common"] {
		t.Fatalf("order 出向跨模块依赖漏检: %+v", rm.CrossModuleBoundary.OutboundModules)
	}

	// 授权白名单必须与仓库已授权文件取交集：包含 pay/pay.proto、common/include/types.h，绝不含未授权的 unauthorized/secret.proto
	wlSet := make(map[string]bool)
	for _, f := range rm.CrossModuleBoundary.AuthorizedRepoFiles {
		wlSet[f] = true
	}
	if !wlSet["pay/pay.proto"] {
		t.Fatalf("白名单应包含已授权跨模块文件 pay/pay.proto: %+v", rm.CrossModuleBoundary.AuthorizedRepoFiles)
	}
	if wlSet["unauthorized/secret.proto"] {
		t.Fatalf("白名单绝不能包含仓库授权范围外的文件 unauthorized/secret.proto: %+v", rm.CrossModuleBoundary.AuthorizedRepoFiles)
	}
}

func TestDiscoverModulesPureGo(t *testing.T) {
	files := []repomap.FileSummary{
		{RelPath: "order/a.cpp", LOC: 20},
		{RelPath: "order/b.cpp", LOC: 30},
		{RelPath: "order/c.cpp", LOC: 40},
		{RelPath: "services/pay/a.go", LOC: 15},
		{RelPath: "services/pay/b.go", LOC: 25},
		{RelPath: "services/other/a.go", LOC: 10},
		{RelPath: "docs/readme.md", LOC: 50},
		{RelPath: "docs/a.md", LOC: 50},
		{RelPath: "docs/b.md", LOC: 50},
		{RelPath: "third_party/x/1.c", LOC: 100},
		{RelPath: "third_party/x/2.c", LOC: 100},
		{RelPath: "third_party/x/3.c", LOC: 100},
	}

	mods := repomap.DiscoverModules(files, repomap.ModuleDiscoveryPolicy{
		Strategy:          "merged",
		MinEffectiveFiles: 3,
	}, []repomap.ArchElementScope{
		{ID: 42, Subdirectory: "services/pay"},
	})

	if len(mods) != 2 {
		t.Fatalf("期望发现 order 与 services/pay 共 2 个模块（跳过 docs/third_party 及父目录 services），实际 %+v", mods)
	}
	if mods[0].Subdirectory != "order" || mods[0].Source != "discovered" || mods[0].EffectiveFiles != 3 {
		t.Fatalf("mods[0] 异常: %+v", mods[0])
	}
	if mods[1].Subdirectory != "services/pay" || mods[1].Source != "arch_element" || mods[1].ArchElementID == nil || *mods[1].ArchElementID != 42 {
		t.Fatalf("mods[1] 异常: %+v", mods[1])
	}
}

func TestBuildRepoMapFromDiskEmptyAndCancel(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := repomap.BuildRepoMap(ctx, repomap.BuildOptions{
		Files: []repomap.FileInput{{RelPath: "a.go", Language: "go"}},
		Reader: func(rel string) ([]byte, error) {
			return []byte("package main\n"), nil
		},
	})
	if err == nil {
		t.Fatal("已取消 context 应返回错误")
	}

	// 空文件列表正常返回零值地图
	emptyRM, err := repomap.BuildRepoMap(context.Background(), repomap.BuildOptions{
		ScopePath: "",
		Files:     nil,
		Reader:    func(rel string) ([]byte, error) { return os.ReadFile(filepath.Join("/nonexistent", rel)) },
	})
	if err != nil {
		t.Fatalf("空文件列表不应报错: %v", err)
	}
	if emptyRM.TotalFiles != 0 || emptyRM.TotalLOC != 0 {
		t.Fatalf("空地图统计异常: %+v", emptyRM)
	}
}
