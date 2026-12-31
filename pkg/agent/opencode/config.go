package opencode

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"path/filepath"
	"strings"

	"code-archdoc/pkg/agent"
)

// ProviderBridgeConfig 描述从管理员 LLMConfig 桥接到 opencode.json 的内网 OpenAI Compatible 端点配置。
type ProviderBridgeConfig struct {
	ProviderID string
	BaseURL    string
	APIKey     string
	UserAgent  string
	Models     []string
}

type servePermissionRule struct {
	Action   string `json:"action"`
	Resource string `json:"resource"`
	Effect   string `json:"effect"`
}

// BuildServeConfigJSON 生成 ADR-15 §5.2 极简只读 opencode.json（权限 0600 落盘）：
// - 默认只读 Agent archdoc-readonly-docgen；
// - 显式禁用 edit/write/patch/shell/bash/webfetch/websearch/subagent/skill/browser/question/external_directory 及 *.env*；
// - 仅对脱敏只读的平级 RefDir 精确放行 external_directory。
func BuildServeConfigJSON(providers []ProviderBridgeConfig, allowedRefDirs []string) ([]byte, error) {
	perms := []servePermissionRule{
		{Action: "*", Resource: "*", Effect: "deny"},
		{Action: "read", Resource: "*", Effect: "allow"},
		{Action: "grep", Resource: "*", Effect: "allow"},
		{Action: "glob", Resource: "*", Effect: "allow"},
		{Action: "list", Resource: "*", Effect: "allow"},
		// 基础敏感文件禁读（ADR-15 §5.2）
		{Action: "read", Resource: "*.env", Effect: "deny"},
		{Action: "read", Resource: "*.env.*", Effect: "deny"},
		{Action: "read", Resource: "**/.env", Effect: "deny"},
		{Action: "read", Resource: "**/.env.*", Effect: "deny"},
		{Action: "grep", Resource: "*.env", Effect: "deny"},
		{Action: "grep", Resource: "*.env.*", Effect: "deny"},
		// 显式禁用写操作、命令执行、外网与越界
		{Action: "edit", Resource: "*", Effect: "deny"},
		{Action: "write", Resource: "*", Effect: "deny"},
		{Action: "patch", Resource: "*", Effect: "deny"},
		{Action: "shell", Resource: "*", Effect: "deny"},
		{Action: "bash", Resource: "*", Effect: "deny"},
		{Action: "webfetch", Resource: "*", Effect: "deny"},
		{Action: "websearch", Resource: "*", Effect: "deny"},
		{Action: "subagent", Resource: "*", Effect: "deny"},
		{Action: "skill", Resource: "*", Effect: "deny"},
		{Action: "browser", Resource: "*", Effect: "deny"},
		{Action: "question", Resource: "*", Effect: "deny"},
		{Action: "external_directory", Resource: "*", Effect: "deny"},
	}

	seenRefRules := make(map[string]bool, len(allowedRefDirs)*2)
	addRefRule := func(dir string) {
		norm := strings.TrimRight(filepath.ToSlash(dir), "/")
		if norm == "" {
			return
		}
		res := norm + "/*"
		if seenRefRules[res] {
			return
		}
		seenRefRules[res] = true
		perms = append(perms, servePermissionRule{
			Action:   "external_directory",
			Resource: res,
			Effect:   "allow",
		})
	}
	for _, refDir := range allowedRefDirs {
		cleaned := strings.TrimSpace(refDir)
		if cleaned == "" {
			continue
		}
		absDir, err := filepath.Abs(cleaned)
		if err != nil {
			absDir = filepath.Clean(cleaned)
		}
		addRefRule(absDir)
		if canon, err := filepath.EvalSymlinks(absDir); err == nil && canon != absDir {
			addRefRule(canon)
		}
	}

	providerMap := make(map[string]any, len(providers))
	for _, p := range providers {
		pid := strings.TrimSpace(p.ProviderID)
		if pid == "" {
			pid = "archdoc_ep"
		}
		modelsMap := make(map[string]any, len(p.Models))
		for _, m := range p.Models {
			m = strings.TrimSpace(m)
			if m != "" {
				modelsMap[m] = map[string]any{"name": m}
			}
		}
		settings := map[string]any{
			"baseURL": strings.TrimSpace(p.BaseURL),
		}
		if strings.TrimSpace(p.APIKey) != "" {
			settings["apiKey"] = p.APIKey
		}
		entry := map[string]any{
			"package":  "aisdk:@ai-sdk/openai-compatible",
			"name":     pid,
			"settings": settings,
			"models":   modelsMap,
		}
		if strings.TrimSpace(p.UserAgent) != "" {
			entry["headers"] = map[string]string{"User-Agent": strings.TrimSpace(p.UserAgent)}
		}
		providerMap[pid] = entry
	}

	cfg := map[string]any{
		"$schema":       "https://opencode.ai/config.json",
		"default_agent": agent.ReadonlyAgentName,
		"agents": map[string]any{
			agent.ReadonlyAgentName: map[string]any{
				"description": "Code-Archdoc 受控只读文档反推与精修 Agent",
				"mode":        "primary",
				"permissions": perms,
			},
		},
		"permissions": perms,
	}
	if len(providerMap) > 0 {
		cfg["providers"] = providerMap
	}
	return json.MarshalIndent(cfg, "", "  ")
}

// GenerateRandomPassword 生成 32 字节随机十六进制密码，用于 OPENCODE_SERVER_PASSWORD Basic Auth。
func GenerateRandomPassword() (string, error) {
	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return hex.EncodeToString(buf), nil
}
