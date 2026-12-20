package mcp

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
)

const (
	defaultProtocolVersion = "2024-11-05"
	maxJSONRPCMessageBytes = 4 * 1024 * 1024 // 4 MB
)

// ServerConfig 配置 MCP Server 默认限额与版本标识。
type ServerConfig struct {
	Version     string
	DefaultTopK int
	MaxHops     int
}

// Server 实现零外部依赖的标准 MCP JSON-RPC 2.0 服务端（支持 stdio 与 Streamable HTTP）。
type Server struct {
	backend     KnowledgeBackend
	version     string
	defaultTopK int
	maxHops     int
}

// NewServer 构造只读 MCP 跨仓雷达服务端。
func NewServer(backend KnowledgeBackend, cfg ServerConfig) *Server {
	ver := strings.TrimSpace(cfg.Version)
	if ver == "" {
		ver = "v2.0.0"
	}
	topK := cfg.DefaultTopK
	if topK <= 0 || topK > 30 {
		topK = 8
	}
	maxHops := cfg.MaxHops
	if maxHops <= 0 || maxHops > 5 {
		maxHops = 5
	}
	return &Server{
		backend:     backend,
		version:     ver,
		defaultTopK: topK,
		maxHops:     maxHops,
	}
}

type jsonRPCRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

type jsonRPCError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

type jsonRPCResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Result  any             `json:"result,omitempty"`
	Error   *jsonRPCError   `json:"error,omitempty"`
}

type toolDefinition struct {
	Name        string         `json:"name"`
	Description string         `json:"description"`
	InputSchema map[string]any `json:"inputSchema"`
}

func (s *Server) toolDefinitions() []toolDefinition {
	return []toolDefinition{
		{
			Name:        "search_architecture",
			Description: "按关键词 + 语义 + 版本基线混合检索跨仓架构文档、ADR 与 .proto 契约切片（自动扩展工控同义词）。",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"query":     map[string]any{"type": "string", "description": "检索问题或关键词（支持中英文工控术语）"},
					"release":   map[string]any{"type": "string", "description": "可选整机 Release Manifest 版本号（如 V2.1.0）"},
					"subsystem": map[string]any{"type": "string", "description": "可选子系统标识过滤"},
					"layer":     map[string]any{"type": "string", "description": "可选层级过滤：system|subsystem|service|module"},
					"doc_kind":  map[string]any{"type": "string", "description": "可选文档类型过滤：architecture|contract|runbook|adr|proposal|agents"},
					"top_k":     map[string]any{"type": "integer", "description": "返回条数（默认 8，上限 30）", "minimum": 1, "maximum": 30},
				},
				"required": []string{"query"},
			},
		},
		{
			Name:        "trace_impact",
			Description: "基于 PostgreSQL 轻量依赖图谱执行 1-5 跳上下游影响面追踪（带环路防护），用于修改接口/.proto/总线周期前评估受影响组件。",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"target_id": map[string]any{"type": "string", "description": "起点逻辑 ID（如 doc://sys/safety/interlock 或 contract://proto/cros.bus.EtherCATService）"},
					"release":   map[string]any{"type": "string", "description": "可选整机 Release Manifest 版本号"},
					"direction": map[string]any{"type": "string", "enum": []string{"upstream", "downstream", "both"}, "description": "追踪方向（默认 both）"},
					"max_hops":  map[string]any{"type": "integer", "description": "最大跳数（默认 3，上限 5）", "minimum": 1, "maximum": 5},
				},
				"required": []string{"target_id"},
			},
		},
		{
			Name:        "read_doc",
			Description: "按全局逻辑 ID 与可选发版基线精确读取指定架构文档/ADR/契约全文或章节切片。",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"id":         map[string]any{"type": "string", "description": "文档或契约全局逻辑 ID（如 doc://motion/planner/architecture）"},
					"release":    map[string]any{"type": "string", "description": "可选整机 Release Manifest 版本号"},
					"section_id": map[string]any{"type": "string", "description": "可选章节 section_id，仅读取指定小节"},
				},
				"required": []string{"id"},
			},
		},
	}
}

// HandleMessage 处理单条 JSON-RPC 2.0 请求消息。对于 notification（无 id），返回 nil。
func (s *Server) HandleMessage(ctx context.Context, raw []byte) *jsonRPCResponse {
	var req jsonRPCRequest
	if err := json.Unmarshal(raw, &req); err != nil {
		return &jsonRPCResponse{
			JSONRPC: "2.0",
			Error:   &jsonRPCError{Code: -32700, Message: "invalid JSON payload"},
		}
	}
	if req.JSONRPC == "" {
		req.JSONRPC = "2.0"
	}

	isNotification := len(req.ID) == 0 || strings.TrimSpace(string(req.ID)) == "null"

	switch req.Method {
	case "initialize":
		var initParams struct {
			ProtocolVersion string `json:"protocolVersion"`
		}
		_ = json.Unmarshal(req.Params, &initParams)
		protoVer := defaultProtocolVersion
		if initParams.ProtocolVersion == "2025-03-26" || initParams.ProtocolVersion == "2024-11-05" {
			protoVer = initParams.ProtocolVersion
		}
		return &jsonRPCResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result: map[string]any{
				"protocolVersion": protoVer,
				"capabilities":    map[string]any{"tools": map[string]any{}},
				"serverInfo": map[string]any{
					"name":    "code-archdoc-mcp",
					"version": s.version,
				},
			},
		}
	case "notifications/initialized":
		if isNotification {
			return nil
		}
		return &jsonRPCResponse{JSONRPC: "2.0", ID: req.ID, Result: map[string]any{}}
	case "ping":
		return &jsonRPCResponse{JSONRPC: "2.0", ID: req.ID, Result: map[string]any{}}
	case "tools/list":
		return &jsonRPCResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result:  map[string]any{"tools": s.toolDefinitions()},
		}
	case "tools/call":
		return s.handleToolCall(ctx, req)
	default:
		if isNotification {
			return nil
		}
		return &jsonRPCResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Error:   &jsonRPCError{Code: -32601, Message: fmt.Sprintf("method not found: %s", req.Method)},
		}
	}
}

func (s *Server) handleToolCall(ctx context.Context, req jsonRPCRequest) *jsonRPCResponse {
	var params struct {
		Name      string          `json:"name"`
		Arguments json.RawMessage `json:"arguments"`
	}
	if err := json.Unmarshal(req.Params, &params); err != nil {
		return &jsonRPCResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Error:   &jsonRPCError{Code: -32602, Message: "invalid tools/call params"},
		}
	}

	var (
		result any
		err    error
	)

	switch params.Name {
	case "search_architecture":
		var arg SearchRequest
		if len(params.Arguments) > 0 {
			if uErr := json.Unmarshal(params.Arguments, &arg); uErr != nil {
				return invalidParamResp(req.ID, "invalid search_architecture arguments")
			}
		}
		if strings.TrimSpace(arg.Query) == "" {
			return invalidParamResp(req.ID, "query is required")
		}
		if arg.TopK <= 0 {
			arg.TopK = s.defaultTopK
		}
		if arg.TopK > 30 {
			arg.TopK = 30
		}
		result, err = s.backend.SearchArchitecture(ctx, arg)

	case "trace_impact":
		var arg TraceImpactRequest
		if len(params.Arguments) > 0 {
			if uErr := json.Unmarshal(params.Arguments, &arg); uErr != nil {
				return invalidParamResp(req.ID, "invalid trace_impact arguments")
			}
		}
		if strings.TrimSpace(arg.TargetID) == "" {
			return invalidParamResp(req.ID, "target_id is required")
		}
		arg.Direction = strings.ToLower(strings.TrimSpace(arg.Direction))
		if arg.Direction == "" {
			arg.Direction = "both"
		}
		if arg.Direction != "upstream" && arg.Direction != "downstream" && arg.Direction != "both" {
			return invalidParamResp(req.ID, "direction must be upstream, downstream, or both")
		}
		if arg.MaxHops <= 0 {
			arg.MaxHops = 3
		}
		if arg.MaxHops > s.maxHops {
			arg.MaxHops = s.maxHops
		}
		result, err = s.backend.TraceImpact(ctx, arg)

	case "read_doc":
		var arg ReadDocRequest
		if len(params.Arguments) > 0 {
			if uErr := json.Unmarshal(params.Arguments, &arg); uErr != nil {
				return invalidParamResp(req.ID, "invalid read_doc arguments")
			}
		}
		if strings.TrimSpace(arg.ID) == "" {
			return invalidParamResp(req.ID, "id is required")
		}
		result, err = s.backend.ReadDoc(ctx, arg)

	default:
		return &jsonRPCResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Error:   &jsonRPCError{Code: -32601, Message: fmt.Sprintf("unknown tool: %s", params.Name)},
		}
	}

	if err != nil {
		return &jsonRPCResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result: map[string]any{
				"isError": true,
				"content": []map[string]any{{"type": "text", "text": err.Error()}},
			},
		}
	}

	encoded, mErr := json.MarshalIndent(result, "", "  ")
	if mErr != nil {
		return &jsonRPCResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Error:   &jsonRPCError{Code: -32603, Message: mErr.Error()},
		}
	}
	return &jsonRPCResponse{
		JSONRPC: "2.0",
		ID:      req.ID,
		Result: map[string]any{
			"content": []map[string]any{{"type": "text", "text": string(encoded)}},
		},
	}
}

func invalidParamResp(id json.RawMessage, msg string) *jsonRPCResponse {
	return &jsonRPCResponse{
		JSONRPC: "2.0",
		ID:      id,
		Error:   &jsonRPCError{Code: -32602, Message: msg},
	}
}

// ServeStdio 以逐行 JSON-RPC 2.0 运行 stdio MCP 服务（单行上限 4MB）。
func (s *Server) ServeStdio(ctx context.Context, r io.Reader, w io.Writer) error {
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 64*1024), maxJSONRPCMessageBytes)
	for scanner.Scan() {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		resp := s.HandleMessage(ctx, []byte(line))
		if resp == nil {
			continue
		}
		encoded, err := json.Marshal(resp)
		if err != nil {
			return err
		}
		if _, err := fmt.Fprintf(w, "%s\n", encoded); err != nil {
			return err
		}
	}
	return scanner.Err()
}

// HTTPHandler 返回 Streamable HTTP MCP 处理器（POST /mcp 与 GET /healthz）。
func (s *Server) HTTPHandler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"status": "ok", "service": "code-archdoc-mcp", "version": s.version})
	})
	mux.HandleFunc("POST /mcp", func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(io.LimitReader(r.Body, maxJSONRPCMessageBytes))
		if err != nil {
			http.Error(w, "failed to read body", http.StatusBadRequest)
			return
		}
		resp := s.HandleMessage(r.Context(), body)
		if resp == nil {
			w.WriteHeader(http.StatusAccepted)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(resp)
	})
	return mux
}
