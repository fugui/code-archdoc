package repomap

import (
	"path"
	"sort"
	"strings"

	"code-archdoc/pkg/sandbox"
)

// DefaultModuleExcludeDirs 默认排除的非业务顶层目录名单（沿用 ADR-04 D-1）。
var DefaultModuleExcludeDirs = []string{
	"docs", "doc", "scripts", "tools", "test", "tests", "examples", "demo",
	"third_party", "vendor", "build", "dist", "node_modules", "cmake", ".github", ".gitlab", ".vscode",
}

// ModuleDiscoveryPolicy 仓库级模块发现策略（纯值对象，零 DB 依赖）。
type ModuleDiscoveryPolicy struct {
	Strategy          string   // arch_elements | top_level_dirs | merged（默认 merged）
	ExcludeGlobs      []string // 叠加在 DefaultModuleExcludeDirs 之上的额外排除模式
	MinEffectiveFiles int      // 降噪后有效文件数下限（默认 3，<=0 时回退 3）
}

// ArchElementScope 传入发现引擎的架构元素子目录声明（零 DB 模型依赖）。
type ArchElementScope struct {
	ID           uint
	Subdirectory string
}

// DiscoveredModule 模块发现纯函数的确定性输出条目。
type DiscoveredModule struct {
	Subdirectory   string
	Source         string // arch_element | discovered
	ArchElementID  *uint
	EffectiveFiles int
	TotalLOC       int
}

// DiscoverModules 基于降噪后的有效文件列表、策略与架构元素集合，确定性推导仓库下所有一层业务模块。
// 纯函数、零 I/O、零数据库依赖；负责人仍以 architecture_elements 为唯一事实源。
func DiscoverModules(files []FileSummary, policy ModuleDiscoveryPolicy, archElements []ArchElementScope) []DiscoveredModule {
	strategy := strings.TrimSpace(policy.Strategy)
	if strategy == "" {
		strategy = "merged"
	}
	minFiles := policy.MinEffectiveFiles
	if minFiles <= 0 {
		minFiles = 3
	}

	topStats := make(map[string]struct {
		files int
		loc   int
	})
	for _, f := range files {
		clean := strings.TrimPrefix(path.Clean(strings.ReplaceAll(f.RelPath, "\\", "/")), "./")
		if clean == "" || clean == "." || !strings.Contains(clean, "/") {
			continue
		}
		top := strings.SplitN(clean, "/", 2)[0]
		if top == "" || strings.HasPrefix(top, ".") {
			continue
		}
		st := topStats[top]
		st.files++
		st.loc += f.LOC
		topStats[top] = st
	}

	countSubdirStats := func(subdir string) (int, int) {
		if !strings.Contains(subdir, "/") {
			st := topStats[subdir]
			return st.files, st.loc
		}
		prefix := subdir + "/"
		fc, loc := 0, 0
		for _, f := range files {
			clean := strings.TrimPrefix(path.Clean(strings.ReplaceAll(f.RelPath, "\\", "/")), "./")
			if strings.HasPrefix(clean, prefix) {
				fc++
				loc += f.LOC
			}
		}
		return fc, loc
	}

	resultBySub := make(map[string]DiscoveredModule)
	coveredTopDirs := make(map[string]bool)

	if strategy == "arch_elements" || strategy == "merged" {
		for _, el := range archElements {
			normSub, err := sandbox.NormalizeSubdir(el.Subdirectory)
			if err != nil || normSub == "" {
				continue
			}
			if _, exists := resultBySub[normSub]; exists {
				continue
			}
			fc, loc := countSubdirStats(normSub)
			idCopy := el.ID
			var idPtr *uint
			if idCopy > 0 {
				idPtr = &idCopy
			}
			resultBySub[normSub] = DiscoveredModule{
				Subdirectory:   normSub,
				Source:         "arch_element",
				ArchElementID:  idPtr,
				EffectiveFiles: fc,
				TotalLOC:       loc,
			}
			top := strings.SplitN(normSub, "/", 2)[0]
			if top != "" {
				coveredTopDirs[top] = true
			}
		}
	}

	if strategy == "top_level_dirs" || strategy == "merged" {
		excludeSet := make(map[string]bool, len(DefaultModuleExcludeDirs))
		for _, d := range DefaultModuleExcludeDirs {
			excludeSet[strings.ToLower(strings.TrimSpace(d))] = true
		}

		for top, st := range topStats {
			if st.files < minFiles {
				continue
			}
			if isExcludedModuleDir(top, excludeSet, policy.ExcludeGlobs) {
				continue
			}
			if strategy == "merged" {
				if _, exists := resultBySub[top]; exists {
					continue
				}
				if coveredTopDirs[top] {
					continue
				}
			}
			if _, exists := resultBySub[top]; exists {
				continue
			}
			resultBySub[top] = DiscoveredModule{
				Subdirectory:   top,
				Source:         "discovered",
				ArchElementID:  nil,
				EffectiveFiles: st.files,
				TotalLOC:       st.loc,
			}
		}
	}

	out := make([]DiscoveredModule, 0, len(resultBySub))
	for _, m := range resultBySub {
		out = append(out, m)
	}
	sort.Slice(out, func(i, j int) bool {
		return out[i].Subdirectory < out[j].Subdirectory
	})
	return out
}

func isExcludedModuleDir(dir string, defaultExclude map[string]bool, customGlobs []string) bool {
	lower := strings.ToLower(strings.TrimSpace(dir))
	if lower == "" || strings.HasPrefix(lower, ".") {
		return true
	}
	if defaultExclude[lower] {
		return true
	}
	for _, rawGlob := range customGlobs {
		pattern := strings.TrimSpace(rawGlob)
		pattern = strings.TrimSuffix(pattern, "/")
		pattern = strings.TrimSuffix(pattern, "/**")
		pattern = strings.TrimSuffix(pattern, "/*")
		if pattern == "" {
			continue
		}
		if strings.EqualFold(dir, pattern) {
			return true
		}
		if matched, err := path.Match(strings.ToLower(pattern), lower); err == nil && matched {
			return true
		}
	}
	return false
}
