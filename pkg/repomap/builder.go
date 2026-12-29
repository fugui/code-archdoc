package repomap

import (
	"context"
	"fmt"
	"path"
	"sort"
	"strings"
)

// BuildOptions 配置纯 Go RepoMap 构图输入。
type BuildOptions struct {
	ScopePath           string         // "" 表示整仓，否则为规范化子目录
	TargetModule        string         // 若需推导轻量跨模块边界，传入目标模块相对路径
	Modules             []string       // 同仓已发现模块列表
	Files               []FileInput    // 服务层经降噪过滤后的有效文件列表
	SkippedFiles        int            // 被降噪跳过的文件数
	SkippedNoiseSummary map[string]int // 降噪分类统计
	Reader              FileReader     // 受限只读文件读取函数
}

var entryMarkerNames = map[string]bool{
	"cmakelists.txt":   true,
	"makefile":         true,
	"go.mod":           true,
	"pom.xml":          true,
	"build.gradle":     true,
	"build.gradle.kts": true,
	"build":            true,
	"build.bazel":      true,
	"pyproject.toml":   true,
	"requirements.txt": true,
	"package.json":     true,
	"dockerfile":       true,
	"main.go":          true,
	"main.cpp":         true,
	"main.cc":          true,
	"main.c":           true,
	"main.py":          true,
	"app.py":           true,
	"readme.md":        true,
	"agents.md":        true,
}

// DetectLanguage 根据文件名/扩展名轻量推断语言标识。
func DetectLanguage(relPath string) string {
	base := strings.ToLower(path.Base(relPath))
	if base == "cmakelists.txt" || base == "makefile" || base == "build" || base == "build.bazel" || base == "dockerfile" {
		return "build"
	}
	switch strings.ToLower(path.Ext(relPath)) {
	case ".proto":
		return "proto"
	case ".c":
		return "c"
	case ".cc", ".cpp", ".cxx", ".hpp", ".hh", ".hxx", ".h":
		return "cpp"
	case ".go":
		return "go"
	case ".java":
		return "java"
	case ".py":
		return "python"
	case ".ts", ".tsx":
		return "typescript"
	case ".js", ".jsx":
		return "javascript"
	case ".sql":
		return "sql"
	case ".yaml", ".yml", ".json", ".toml", ".ini", ".conf", ".properties":
		return "config"
	case ".md":
		return "markdown"
	case ".sh", ".bash":
		return "shell"
	default:
		return "other"
	}
}

// BuildRepoMap 构建纯 Go 轻量仓库地图（零 CGO、零 DB/Gin 耦合）。
func BuildRepoMap(ctx context.Context, opts BuildOptions) (*RepoMap, error) {
	if ctx != nil && ctx.Err() != nil {
		return nil, ctx.Err()
	}

	rm := &RepoMap{
		ScopePath:           normalizeRelPath(opts.ScopePath),
		SkippedFiles:        opts.SkippedFiles,
		LanguageStats:       make(map[string]LangStat),
		Directories:         make([]DirSummary, 0),
		Files:               make([]FileSummary, 0, len(opts.Files)),
		SkippedNoiseSummary: cloneIntMap(opts.SkippedNoiseSummary),
	}

	// 按路径排序确保输出 100% 确定性
	sortedFiles := append([]FileInput(nil), opts.Files...)
	sort.Slice(sortedFiles, func(i, j int) bool {
		return sortedFiles[i].RelPath < sortedFiles[j].RelPath
	})

	dirMap := make(map[string]*DirSummary)

	for _, f := range sortedFiles {
		if ctx != nil && ctx.Err() != nil {
			return nil, ctx.Err()
		}
		clean := normalizeRelPath(f.RelPath)
		if clean == "" {
			continue
		}
		lang := strings.TrimSpace(f.Language)
		if lang == "" {
			lang = DetectLanguage(clean)
		}

		var content []byte
		if opts.Reader != nil {
			b, err := opts.Reader(f.RelPath)
			if err != nil {
				rm.ParseDiagnostics = append(rm.ParseDiagnostics, ParseDiagnostic{
					FilePath: clean,
					Message:  fmt.Sprintf("读取文件失败: %v", err),
				})
				continue
			}
			content = b
		}

		loc := countLines(content)
		size := f.Size
		if size <= 0 {
			size = int64(len(content))
		}

		rm.TotalFiles++
		rm.TotalLOC += loc
		ls := rm.LanguageStats[lang]
		ls.Files++
		ls.LOC += loc
		ls.Bytes += size
		rm.LanguageStats[lang] = ls

		rm.Files = append(rm.Files, FileSummary{
			RelPath:  clean,
			Language: lang,
			LOC:      loc,
			Size:     size,
		})

		dirPath := path.Dir(clean)
		if dirPath == "." {
			dirPath = ""
		}
		ds, ok := dirMap[dirPath]
		if !ok {
			ds = &DirSummary{
				Path:          dirPath,
				LanguageStats: make(map[string]LangStat),
			}
			dirMap[dirPath] = ds
		}
		ds.FileCount++
		ds.LOC += loc
		dls := ds.LanguageStats[lang]
		dls.Files++
		dls.LOC += loc
		dls.Bytes += size
		ds.LanguageStats[lang] = dls

		if isEntryMarker(clean) {
			rm.EntryMarkers = append(rm.EntryMarkers, clean)
			ds.EntryMarkers = append(ds.EntryMarkers, path.Base(clean))
		}

		if lang == "proto" || strings.EqualFold(path.Ext(clean), ".proto") {
			pRes, err := ParseProtoFile(ctx, clean, content)
			if err != nil {
				return nil, err
			}
			if pRes != nil {
				if pRes.Contract != nil {
					rm.ProtoContracts = append(rm.ProtoContracts, *pRes.Contract)
				}
				if len(pRes.Diagnostics) > 0 {
					rm.ParseDiagnostics = append(rm.ParseDiagnostics, pRes.Diagnostics...)
				}
			}
		}
	}

	dirKeys := make([]string, 0, len(dirMap))
	for k := range dirMap {
		dirKeys = append(dirKeys, k)
	}
	sort.Strings(dirKeys)
	for _, k := range dirKeys {
		ds := dirMap[k]
		sort.Strings(ds.EntryMarkers)
		rm.Directories = append(rm.Directories, *ds)
	}
	sort.Strings(rm.EntryMarkers)

	if strings.TrimSpace(opts.TargetModule) != "" {
		rm.CrossModuleBoundary = DeriveCrossModuleBoundary(
			opts.TargetModule,
			opts.Modules,
			sortedFiles,
			opts.Reader,
			rm.ProtoContracts,
		)
	}

	return rm, nil
}

func isEntryMarker(relPath string) bool {
	base := strings.ToLower(path.Base(relPath))
	if entryMarkerNames[base] {
		return true
	}
	return strings.HasSuffix(base, "application.java")
}

func cloneIntMap(m map[string]int) map[string]int {
	if len(m) == 0 {
		return nil
	}
	out := make(map[string]int, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}
