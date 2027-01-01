package verifier

import (
	"regexp"
	"strings"
	"unicode"
)

// UnverifiedRef 表示 Gate 1 检出的未验证路径、符号或参考文档引用。
type UnverifiedRef struct {
	SlotID   string `json:"slot_id"`
	RefKind  string `json:"ref_kind"` // file_path | symbol | route | table | config_key | ref_doc | external_term
	Value    string `json:"value"`
	Severity string `json:"severity"` // warning | error
	Reason   string `json:"reason,omitempty"`
	Message  string `json:"message,omitempty"`
}

var (
	reFencedBlock   = regexp.MustCompile("(?s)```[^`]*```")
	reInlineCode    = regexp.MustCompile("`([^`\r\n]{2,140})`")
	reKnownFilePath = regexp.MustCompile(`^[A-Za-z0-9_.-]+(?:/[A-Za-z0-9_.-]+)+\.(?:c|cc|cpp|cxx|h|hpp|hh|hxx|proto|yaml|yml|json|sql|java|py|go|ts|tsx|cmake|txt|ini|toml|conf)$`)
	reCamelClass    = regexp.MustCompile(`^[A-Z][a-z0-9]+(?:[A-Z][a-z0-9]+)+$`)
)

// commonTechTerms 常见非仓库专有驼峰词白名单（避免 Gate 1 误报）
var commonTechTerms = map[string]bool{
	"CodeBench": true, "PostgreSQL": true, "MySQL": true, "JavaScript": true, "TypeScript": true,
	"GitLab": true, "GitHub": true, "OpenAI": true, "ChatGPT": true, "FastAPI": true,
	"SQLAlchemy": true, "MyBatis": true, "CMakeLists": true, "FrontMatter": true, "DevOps": true,
	"ProtoBuf": true, "GraphQL": true, "WebSocket": true, "ClickHouse": true, "MongoDB": true,
	"SimpleRouter": true,
}

func hasAtLeastTwoUpperHumps(s string) bool {
	upper := 0
	for _, r := range s {
		if unicode.IsUpper(r) {
			upper++
		}
	}
	return upper >= 2
}

func splitPathLineSuffix(raw string) (string, bool) {
	idx := strings.LastIndexByte(raw, ':')
	if idx <= 0 || idx >= len(raw)-1 {
		return raw, false
	}
	suffix := raw[idx+1:]
	for _, ch := range suffix {
		if (ch < '0' || ch > '9') && ch != '-' && ch != 'L' {
			return raw, false
		}
	}
	return raw[:idx], true
}
