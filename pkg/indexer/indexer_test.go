package indexer

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

func TestExtractRepoMarkdownAndProto(t *testing.T) {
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

	mustWrite("AGENTS.md", "# AGENTS - svc-motion-planner\n\n禁止在实时线程分配堆内存。\n")
	mustWrite("docs/architecture.md", `---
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
  - "contract://proto/cros.bus.EtherCATService"
code_paths:
  - "src/planner/**"
---

# 运动规划服务架构

## 急停响应链路

当收到 E-Stop 信号时在 1ms 内触发 STO 安全转矩关断。

## 状态机

IDLE -> RUNNING -> ESTOP
`)
	mustWrite("proto/bus.proto", `syntax = "proto3";
package cros.bus;
import "common/header.proto";

// EtherCAT 总线控制服务
service EtherCATService {
  // 触发安全转矩关断
  rpc TriggerSTO(STORequest) returns (STOResponse);
}

message STORequest {
  string reason = 1;
}

message STOResponse {
  bool ok = 1;
}
`)

	snap, err := ExtractRepo(context.Background(), dir, ExtractOptions{
		RepoSlug:         "svc-motion-planner",
		CommitSHA:        "abc12345",
		DefaultSubsystem: "motion",
	})
	if err != nil {
		t.Fatalf("ExtractRepo 失败: %v", err)
	}
	if len(snap.Documents) != 3 {
		t.Fatalf("期望抽取 3 篇文档 (AGENTS/architecture/proto)，实际 %d", len(snap.Documents))
	}
	if len(snap.Chunks) < 3 {
		t.Fatalf("期望至少 3 个检索切片，实际 %d", len(snap.Chunks))
	}

	var foundArchNode, foundProtoSvcNode, foundDependsEdge, foundImportEdge bool
	for _, n := range snap.Nodes {
		if n.NodeID == "doc://motion/planner/architecture" && n.SILLevel == "SIL-2" {
			foundArchNode = true
		}
		if n.NodeID == "contract://proto/cros.bus.EtherCATService" && n.NodeType == "contract" {
			foundProtoSvcNode = true
		}
	}
	for _, e := range snap.Edges {
		if e.FromNodeID == "doc://motion/planner/architecture" && e.ToNodeID == "contract://proto/cros.bus.EtherCATService" && e.EdgeType == "depends_on" {
			foundDependsEdge = true
		}
		if e.EdgeType == "imports" && strings.Contains(e.ToNodeID, "common/header.proto") {
			foundImportEdge = true
		}
	}
	if !foundArchNode || !foundProtoSvcNode || !foundDependsEdge || !foundImportEdge {
		t.Fatalf("抽取图谱要素缺失: arch=%v protoSvc=%v depends=%v import=%v nodes=%+v edges=%+v",
			foundArchNode, foundProtoSvcNode, foundDependsEdge, foundImportEdge, snap.Nodes, snap.Edges)
	}
}

func TestOpenAIEmbeddingClientBatchAndRedaction(t *testing.T) {
	var callCount int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&callCount, 1)
		if r.URL.Path != "/v1/embeddings" {
			t.Errorf("unexpected path: %s", r.URL.Path)
		}
		if got := r.Header.Get("Authorization"); got != "Bearer secret-emb-key" {
			t.Errorf("unexpected auth header: %s", got)
		}
		var req embeddingRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		if req.Model != "qwen-embedding" || req.Dimensions != 4 {
			t.Errorf("unexpected model/dim: %+v", req)
		}
		resp := map[string]any{}
		data := make([]map[string]any, 0, len(req.Input))
		for i := range req.Input {
			data = append(data, map[string]any{
				"index":     i,
				"embedding": []float32{float32(i + 1), 0.5, 0.25, 0.1},
			})
		}
		resp["data"] = data
		_ = json.NewEncoder(w).Encode(resp)
	}))
	defer srv.Close()

	client, err := NewOpenAIEmbeddingClient(OpenAIEmbeddingConfig{
		BaseURL:    srv.URL,
		APIKey:     "secret-emb-key",
		Model:      "qwen-embedding",
		Dimensions: 4,
		BatchSize:  2,
	})
	if err != nil {
		t.Fatal(err)
	}
	snap := &RepoIndexSnapshot{
		Chunks: []IndexedChunk{
			{Content: "c1"}, {Content: "c2"}, {Content: "c3"},
		},
	}
	if err := AttachEmbeddings(context.Background(), snap, client); err != nil {
		t.Fatalf("AttachEmbeddings 失败: %v", err)
	}
	if atomic.LoadInt32(&callCount) != 2 {
		t.Fatalf("期望 3 条切片按 BatchSize=2 分 2 批请求，实际 %d", callCount)
	}
	if snap.Chunks[2].EmbeddingDim != 4 || len(snap.Chunks[2].Embedding) != 4 {
		t.Fatalf("向量维度异常: %+v", snap.Chunks[2])
	}

	// 错误场景不得泄漏 APIKey
	errSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
	}))
	defer errSrv.Close()
	badClient, _ := NewOpenAIEmbeddingClient(OpenAIEmbeddingConfig{
		BaseURL: errSrv.URL,
		APIKey:  "super-secret-emb-token",
	})
	_, err = badClient.Embed(context.Background(), []string{"hello"})
	if err == nil || strings.Contains(err.Error(), "super-secret-emb-token") {
		t.Fatalf("期望返回不含密钥的错误，实际: %v", err)
	}
}
