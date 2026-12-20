package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

type mockBackend struct{}

func (mockBackend) SearchArchitecture(_ context.Context, req SearchRequest) (*SearchResponse, error) {
	return &SearchResponse{
		Query:         req.Query,
		Release:       req.Release,
		ExpandedTerms: []string{req.Query, "急停"},
		Hits:          []SearchHit{{LogicalID: "doc://motion/planner/architecture", Title: "运动规划", Score: 0.032, Snippet: "STO"}},
	}, nil
}

func (mockBackend) TraceImpact(_ context.Context, req TraceImpactRequest) (*TraceImpactResponse, error) {
	return &TraceImpactResponse{
		TargetID:  req.TargetID,
		Direction: req.Direction,
		MaxHops:   req.MaxHops,
		Nodes:     []TraceNode{{NodeID: "doc://sys/safety/interlock", Depth: 2}},
	}, nil
}

func (mockBackend) ReadDoc(_ context.Context, req ReadDocRequest) (*ReadDocResponse, error) {
	if req.ID == "doc://missing" {
		return nil, errors.New("document not found")
	}
	return &ReadDocResponse{
		LogicalID: req.ID,
		Title:     "运动规划",
		Content:   "# 架构正文",
	}, nil
}

func TestMCPStdioAndHTTP(t *testing.T) {
	srv := NewServer(mockBackend{}, ServerConfig{Version: "v2.0.0-test", DefaultTopK: 8, MaxHops: 5})

	// 1. stdio 握手 + tools/list + 3 个工具调用 + notification
	input := strings.Join([]string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-03-26"}}`,
		`{"jsonrpc":"2.0","method":"notifications/initialized"}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/list"}`,
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"search_architecture","arguments":{"query":"STO","release":"V2.1.0"}}}`,
		`{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"trace_impact","arguments":{"target_id":"contract://proto/cros.bus.EtherCATService","max_hops":99}}}`,
		`{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"read_doc","arguments":{"id":"doc://motion/planner/architecture"}}}`,
		`{"jsonrpc":"2.0","id":6,"method":"tools/call","params":{"name":"read_doc","arguments":{"id":"doc://missing"}}}`,
	}, "\n") + "\n"

	var out bytes.Buffer
	if err := srv.ServeStdio(context.Background(), strings.NewReader(input), &out); err != nil {
		t.Fatalf("ServeStdio 失败: %v", err)
	}
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	// 7 条输入含 1 条 notification，期望 6 条响应
	if len(lines) != 6 {
		t.Fatalf("期望 6 条 JSON-RPC 响应，实际 %d: %s", len(lines), out.String())
	}
	if !strings.Contains(lines[0], "2025-03-26") || !strings.Contains(lines[0], "code-archdoc-mcp") {
		t.Fatalf("initialize 响应异常: %s", lines[0])
	}
	if !strings.Contains(lines[1], "search_architecture") || !strings.Contains(lines[1], "trace_impact") || !strings.Contains(lines[1], "read_doc") {
		t.Fatalf("tools/list 缺少核心工具: %s", lines[1])
	}
	if !strings.Contains(lines[2], "doc://motion/planner/architecture") {
		t.Fatalf("search_architecture 响应异常: %s", lines[2])
	}
	if !strings.Contains(lines[3], `\"max_hops\": 5`) {
		t.Fatalf("期望 max_hops 被限幅到 5: %s", lines[3])
	}
	if !strings.Contains(lines[4], "# 架构正文") {
		t.Fatalf("read_doc 响应异常: %s", lines[4])
	}
	if !strings.Contains(lines[5], `"isError":true`) {
		t.Fatalf("业务错误应设置 isError=true: %s", lines[5])
	}

	// 2. HTTP /healthz 与 POST /mcp
	h := srv.HTTPHandler()
	req := httptest.NewRequest(http.MethodGet, "/healthz", nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "code-archdoc-mcp") {
		t.Fatalf("/healthz 异常: %d %s", rec.Code, rec.Body.String())
	}

	mcpReq := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":10,"method":"tools/call","params":{"name":"trace_impact","arguments":{"target_id":"","direction":"bad"}}}`))
	mcpRec := httptest.NewRecorder()
	h.ServeHTTP(mcpRec, mcpReq)
	var rpcResp jsonRPCResponse
	if err := json.Unmarshal(mcpRec.Body.Bytes(), &rpcResp); err != nil || rpcResp.Error == nil || rpcResp.Error.Code != -32602 {
		t.Fatalf("期望非法参数返回 -32602，实际: %s", mcpRec.Body.String())
	}
}
