package frontmatter

import (
	"fmt"
	"strings"

	"gopkg.in/yaml.v3"
)

// DocFrontmatter 定义 Docs-as-Code YAML Frontmatter 1.0 契约（对齐 docs/01-features/02-docs-as-code-repo-spec.md §3.1）。
type DocFrontmatter struct {
	ID        string   `yaml:"id" json:"id"`
	Title     string   `yaml:"title,omitempty" json:"title,omitempty"`
	Layer     string   `yaml:"layer" json:"layer"`
	Subsystem string   `yaml:"subsystem" json:"subsystem"`
	Service   string   `yaml:"service,omitempty" json:"service,omitempty"`
	DocKind   string   `yaml:"doc_kind" json:"doc_kind"`
	Status    string   `yaml:"status" json:"status"`
	Owner     string   `yaml:"owner" json:"owner"`
	SILLevel  string   `yaml:"sil_level,omitempty" json:"sil_level,omitempty"`
	DependsOn []string `yaml:"depends_on,omitempty" json:"depends_on,omitempty"`
	CodePaths []string `yaml:"code_paths,omitempty" json:"code_paths,omitempty"`
}

// CatalogService 描述 catalog.yaml 中登记的单个服务仓条目。
type CatalogService struct {
	Name     string `yaml:"name" json:"name"`
	Repo     string `yaml:"repo" json:"repo"`
	IDPrefix string `yaml:"id_prefix" json:"id_prefix"`
	Owner    string `yaml:"owner" json:"owner"`
	SILLevel string `yaml:"sil_level,omitempty" json:"sil_level,omitempty"`
}

// CatalogSubsystem 描述 catalog.yaml 中登记的单个子系统及其下辖服务。
type CatalogSubsystem struct {
	ID       string           `yaml:"id" json:"id"`
	Name     string           `yaml:"name" json:"name"`
	ArchRepo string           `yaml:"arch_repo" json:"arch_repo"`
	Owner    string           `yaml:"owner" json:"owner"`
	Services []CatalogService `yaml:"services" json:"services"`
}

// CatalogSpec 描述 arch-system/catalog.yaml 全局逻辑注册表。
type CatalogSpec struct {
	Version    string             `yaml:"version" json:"version"`
	Subsystems []CatalogSubsystem `yaml:"subsystems" json:"subsystems"`
}

// GlossaryTermSpec 描述 glossary.yaml 中的单个工控术语与同义词条。
type GlossaryTermSpec struct {
	Canonical   string   `yaml:"canonical" json:"canonical"`
	Aliases     []string `yaml:"aliases" json:"aliases"`
	Domain      string   `yaml:"domain,omitempty" json:"domain,omitempty"`
	Description string   `yaml:"description,omitempty" json:"description,omitempty"`
}

// GlossarySpec 描述 arch-system/glossary.yaml 全局同义词典。
type GlossarySpec struct {
	Version string             `yaml:"version" json:"version"`
	Terms   []GlossaryTermSpec `yaml:"terms" json:"terms"`
}

// ReleaseManifestSpec 描述 arch-system/releases/<ver>/manifest.yaml 整机发版基线清单。
type ReleaseManifestSpec struct {
	Release      string            `yaml:"release" json:"release"`
	FrozenAt     string            `yaml:"frozen_at,omitempty" json:"frozen_at,omitempty"`
	ArchRepos    map[string]string `yaml:"arch_repos" json:"arch_repos"`
	ServiceRepos map[string]string `yaml:"service_repos" json:"service_repos"`
}

// Parse 解析 Markdown 文档头部的 YAML Frontmatter 1.0 块并返回剥离后的正文。
// 若文首不是 "---" 分隔符，返回 (nil, markdown, false, nil)。
func Parse(markdown string) (fm *DocFrontmatter, body string, hasFrontmatter bool, err error) {
	normalized := strings.ReplaceAll(markdown, "\r\n", "\n")
	if !strings.HasPrefix(normalized, "---\n") {
		return nil, normalized, false, nil
	}

	rest := normalized[len("---\n"):]
	// 寻找独立闭合行 "---"
	closeIdx := -1
	offset := 0
	for {
		nl := strings.IndexByte(rest[offset:], '\n')
		var line string
		var nextOffset int
		if nl == -1 {
			line = rest[offset:]
			nextOffset = len(rest)
		} else {
			line = rest[offset : offset+nl]
			nextOffset = offset + nl + 1
		}
		if strings.TrimSpace(line) == "---" {
			closeIdx = offset
			body = rest[nextOffset:]
			break
		}
		if nl == -1 {
			break
		}
		offset = nextOffset
	}
	if closeIdx == -1 {
		return nil, normalized, true, fmt.Errorf("YAML Frontmatter 缺少闭合行 '---'")
	}

	yamlBlock := rest[:closeIdx]
	var parsed DocFrontmatter
	if err := yaml.Unmarshal([]byte(yamlBlock), &parsed); err != nil {
		return nil, body, true, fmt.Errorf("解析 YAML Frontmatter 失败: %w", err)
	}
	return &parsed, body, true, nil
}

// ParseCatalog 解析 catalog.yaml 字节流。
func ParseCatalog(data []byte) (*CatalogSpec, error) {
	var spec CatalogSpec
	if err := yaml.Unmarshal(data, &spec); err != nil {
		return nil, fmt.Errorf("解析 catalog.yaml 失败: %w", err)
	}
	return &spec, nil
}

// ParseGlossary 解析 glossary.yaml 字节流。
func ParseGlossary(data []byte) (*GlossarySpec, error) {
	var spec GlossarySpec
	if err := yaml.Unmarshal(data, &spec); err != nil {
		return nil, fmt.Errorf("解析 glossary.yaml 失败: %w", err)
	}
	return &spec, nil
}

// ParseReleaseManifest 解析 manifest.yaml 字节流。
func ParseReleaseManifest(data []byte) (*ReleaseManifestSpec, error) {
	var spec ReleaseManifestSpec
	if err := yaml.Unmarshal(data, &spec); err != nil {
		return nil, fmt.Errorf("解析 release manifest.yaml 失败: %w", err)
	}
	if strings.TrimSpace(spec.Release) == "" {
		return nil, fmt.Errorf("manifest.yaml 缺少必填字段 release")
	}
	return &spec, nil
}
