package repomap

import (
	"path"
	"regexp"
	"sort"
	"strings"
)

var (
	cmakeIncludeDirsRe = regexp.MustCompile(`(?is)(?:target_)?include_directories\s*\(([^)]+)\)`)
	cmakeLinkLibsRe    = regexp.MustCompile(`(?is)target_link_libraries\s*\(([^)]+)\)`)
	cmakeAddSubdirRe   = regexp.MustCompile(`(?is)add_subdirectory\s*\(\s*([^\s\)]+)`)
	goModReplaceRe     = regexp.MustCompile(`(?m)^\s*replace\s+\S+\s*=>\s*(\.{1,2}/[^\s]+)`)
	pomModuleRe        = regexp.MustCompile(`(?is)<module>\s*([^<]+?)\s*</module>`)
	bazelLabelRe       = regexp.MustCompile(`//([a-zA-Z0-9_./-]+):`)
)

// DeriveCrossModuleBoundary 使用纯 Go 解析构建清单（CMake/go.mod/pom.xml/BUILD）+ .proto import + 路径边界，
// 推导目标模块的候选跨模块依赖，并与仓库授权文件集合取交集输出 scope="repo" 白名单（ADR-15 D-1，零 CGO）。
func DeriveCrossModuleBoundary(
	targetModule string,
	modules []string,
	files []FileInput,
	reader FileReader,
	protoFiles []ProtoFileContract,
) *CrossModuleBoundary {
	normTarget := normalizeRelPath(targetModule)
	if normTarget == "" {
		return nil
	}

	authorizedSet := make(map[string]bool, len(files))
	moduleFiles := make(map[string][]string)
	modList := normalizeModules(modules)
	for _, f := range files {
		clean := normalizeRelPath(f.RelPath)
		if clean == "" {
			continue
		}
		authorizedSet[clean] = true
		if owner := matchOwnerModule(clean, modList); owner != "" {
			moduleFiles[owner] = append(moduleFiles[owner], clean)
		}
	}

	var allEdges []CrossModuleEdge
	edgeDedup := make(map[string]bool)
	addEdge := func(e CrossModuleEdge) {
		if e.From == "" || e.To == "" || e.From == e.To {
			return
		}
		key := e.From + "->" + e.To + "|" + e.Kind + "|" + e.SourceFile + "|" + e.TargetFile
		if edgeDedup[key] {
			return
		}
		edgeDedup[key] = true
		allEdges = append(allEdges, e)
	}

	candidateRepoFiles := make(map[string]bool)

	// 1. 解析 .proto import 依赖
	for _, pf := range protoFiles {
		srcFile := normalizeRelPath(pf.FilePath)
		fromMod := matchOwnerModule(srcFile, modList)
		for _, imp := range pf.Imports {
			resolved := resolveProtoImport(imp, srcFile, authorizedSet)
			if resolved == "" {
				continue
			}
			toMod := matchOwnerModule(resolved, modList)
			if fromMod != "" && toMod != "" && fromMod != toMod {
				addEdge(CrossModuleEdge{
					From:       fromMod,
					To:         toMod,
					Kind:       "proto_import",
					SourceFile: srcFile,
					TargetFile: resolved,
				})
				if fromMod == normTarget {
					candidateRepoFiles[resolved] = true
				}
			}
		}
	}

	// 2. 解析构建清单文件（CMakeLists.txt / go.mod / pom.xml / BUILD / BUILD.bazel）
	if reader != nil {
		for _, f := range files {
			clean := normalizeRelPath(f.RelPath)
			base := path.Base(clean)
			fromMod := matchOwnerModule(clean, modList)

			switch {
			case strings.EqualFold(base, "CMakeLists.txt"):
				raw, err := reader(f.RelPath)
				if err != nil {
					continue
				}
				text := string(raw)
				// 根级或模块级 CMakeLists 均可能为目标模块提供构建线索
				if fromMod == "" && clean == "CMakeLists.txt" {
					// 根 CMakeLists 属于公共根构建上下文
					if matches := cmakeAddSubdirRe.FindAllStringSubmatch(text, -1); len(matches) > 0 {
						candidateRepoFiles[clean] = true
					}
					continue
				}
				if fromMod == "" {
					continue
				}
				for _, m := range cmakeIncludeDirsRe.FindAllStringSubmatch(text, -1) {
					tokens := strings.Fields(m[1])
					for _, tok := range tokens {
						refMod, refPrefix := matchCMakePathToModule(tok, fromMod, modList)
						if refMod != "" && refMod != fromMod {
							addEdge(CrossModuleEdge{
								From:       fromMod,
								To:         refMod,
								Kind:       "cmake",
								SourceFile: clean,
								TargetFile: refPrefix,
							})
							if fromMod == normTarget {
								collectModulePrefixFiles(refPrefix, moduleFiles[refMod], candidateRepoFiles)
							}
						}
					}
				}
				for _, m := range cmakeLinkLibsRe.FindAllStringSubmatch(text, -1) {
					tokens := strings.Fields(m[1])
					for _, tok := range tokens {
						refMod := matchCMakeTargetToModule(tok, modList)
						if refMod != "" && refMod != fromMod {
							addEdge(CrossModuleEdge{
								From:       fromMod,
								To:         refMod,
								Kind:       "cmake",
								SourceFile: clean,
							})
							if fromMod == normTarget {
								collectModulePublicFiles(moduleFiles[refMod], candidateRepoFiles)
							}
						}
					}
				}

			case base == "go.mod":
				if fromMod == "" {
					continue
				}
				raw, err := reader(f.RelPath)
				if err != nil {
					continue
				}
				dir := path.Dir(clean)
				for _, m := range goModReplaceRe.FindAllStringSubmatch(string(raw), -1) {
					joined := normalizeRelPath(path.Clean(path.Join(dir, m[1])))
					refMod := matchOwnerModule(joined+"/go.mod", modList)
					if refMod == "" {
						refMod = matchExactModule(joined, modList)
					}
					if refMod != "" && refMod != fromMod {
						addEdge(CrossModuleEdge{
							From:       fromMod,
							To:         refMod,
							Kind:       "gomod",
							SourceFile: clean,
						})
						if fromMod == normTarget {
							collectModulePublicFiles(moduleFiles[refMod], candidateRepoFiles)
						}
					}
				}

			case base == "pom.xml":
				raw, err := reader(f.RelPath)
				if err != nil {
					continue
				}
				if fromMod == "" && clean == "pom.xml" {
					if pomModuleRe.MatchString(string(raw)) {
						candidateRepoFiles[clean] = true
					}
					continue
				}
				if fromMod == "" {
					continue
				}
				text := string(raw)
				for _, candMod := range modList {
					if candMod == fromMod {
						continue
					}
					modBase := path.Base(candMod)
					if strings.Contains(text, "<artifactId>"+modBase+"</artifactId>") {
						addEdge(CrossModuleEdge{
							From:       fromMod,
							To:         candMod,
							Kind:       "maven",
							SourceFile: clean,
						})
						if fromMod == normTarget {
							collectModulePublicFiles(moduleFiles[candMod], candidateRepoFiles)
						}
					}
				}

			case base == "BUILD" || base == "BUILD.bazel":
				if fromMod == "" {
					continue
				}
				raw, err := reader(f.RelPath)
				if err != nil {
					continue
				}
				for _, m := range bazelLabelRe.FindAllStringSubmatch(string(raw), -1) {
					refPath := normalizeRelPath(m[1])
					refMod := matchExactModule(refPath, modList)
					if refMod == "" {
						refMod = matchOwnerModule(refPath+"/BUILD", modList)
					}
					if refMod != "" && refMod != fromMod {
						addEdge(CrossModuleEdge{
							From:       fromMod,
							To:         refMod,
							Kind:       "bazel",
							SourceFile: clean,
						})
						if fromMod == normTarget {
							collectModulePublicFiles(moduleFiles[refMod], candidateRepoFiles)
						}
					}
				}
			}
		}
	}

	outboundSet := make(map[string]bool)
	inboundSet := make(map[string]bool)
	var relevantEdges []CrossModuleEdge
	for _, e := range allEdges {
		if e.From == normTarget {
			outboundSet[e.To] = true
			relevantEdges = append(relevantEdges, e)
		} else if e.To == normTarget {
			inboundSet[e.From] = true
			relevantEdges = append(relevantEdges, e)
		}
	}

	// 与仓库授权文件集合严格取交集，绝不放行越权或不存在路径
	var whitelist []string
	for cand := range candidateRepoFiles {
		if authorizedSet[cand] && matchOwnerModule(cand, modList) != normTarget {
			whitelist = append(whitelist, cand)
		}
	}
	sort.Strings(whitelist)

	sort.Slice(relevantEdges, func(i, j int) bool {
		if relevantEdges[i].From != relevantEdges[j].From {
			return relevantEdges[i].From < relevantEdges[j].From
		}
		if relevantEdges[i].To != relevantEdges[j].To {
			return relevantEdges[i].To < relevantEdges[j].To
		}
		return relevantEdges[i].SourceFile < relevantEdges[j].SourceFile
	})

	return &CrossModuleBoundary{
		TargetModule:        normTarget,
		OutboundModules:     sortedKeys(outboundSet),
		InboundModules:      sortedKeys(inboundSet),
		Dependencies:        relevantEdges,
		AuthorizedRepoFiles: whitelist,
	}
}

func resolveProtoImport(imp, sourceFile string, authorizedSet map[string]bool) string {
	clean := normalizeRelPath(imp)
	if clean == "" {
		return ""
	}
	if authorizedSet[clean] {
		return clean
	}
	// 尝试相对于当前 proto 所在目录解析
	relJoined := normalizeRelPath(path.Join(path.Dir(sourceFile), clean))
	if authorizedSet[relJoined] {
		return relJoined
	}
	// 尝试按后缀唯一匹配仓库内已授权 proto 文件
	var matches []string
	suffix := "/" + clean
	for cand := range authorizedSet {
		if strings.HasSuffix(cand, suffix) {
			matches = append(matches, cand)
		}
	}
	if len(matches) == 1 {
		return matches[0]
	}
	return ""
}

func matchCMakePathToModule(token, fromMod string, modules []string) (string, string) {
	cleaned := strings.Trim(token, `"'`)
	if cleaned == "" || strings.EqualFold(cleaned, "PUBLIC") || strings.EqualFold(cleaned, "PRIVATE") || strings.EqualFold(cleaned, "INTERFACE") {
		return "", ""
	}
	// 剥离常见 CMake 根变量前缀
	for _, prefix := range []string{
		"${CMAKE_SOURCE_DIR}/",
		"${PROJECT_SOURCE_DIR}/",
		"${CMAKE_CURRENT_SOURCE_DIR}/../",
		"../",
	} {
		if strings.HasPrefix(cleaned, prefix) {
			cleaned = strings.TrimPrefix(cleaned, prefix)
			break
		}
	}
	cleaned = normalizeRelPath(cleaned)
	if cleaned == "" {
		return "", ""
	}
	for _, m := range modules {
		if m == fromMod {
			continue
		}
		if cleaned == m || strings.HasPrefix(cleaned, m+"/") {
			return m, cleaned
		}
	}
	return "", ""
}

func matchCMakeTargetToModule(token string, modules []string) string {
	cleaned := strings.Trim(token, `"'`)
	lower := strings.ToLower(cleaned)
	if lower == "" || lower == "public" || lower == "private" || lower == "interface" {
		return ""
	}
	for _, m := range modules {
		base := strings.ToLower(path.Base(m))
		if lower == base || lower == base+"_lib" || lower == "lib"+base || strings.HasPrefix(lower, base+"::") {
			return m
		}
	}
	return ""
}

func collectModulePrefixFiles(prefix string, modFiles []string, dst map[string]bool) {
	if prefix == "" {
		collectModulePublicFiles(modFiles, dst)
		return
	}
	matched := false
	for _, f := range modFiles {
		if f == prefix || strings.HasPrefix(f, prefix+"/") {
			dst[f] = true
			matched = true
		}
	}
	if !matched {
		collectModulePublicFiles(modFiles, dst)
	}
}

func collectModulePublicFiles(modFiles []string, dst map[string]bool) {
	for _, f := range modFiles {
		ext := strings.ToLower(path.Ext(f))
		base := strings.ToLower(path.Base(f))
		if ext == ".proto" || ext == ".h" || ext == ".hpp" || ext == ".hh" || base == "cmakelists.txt" || base == "go.mod" || base == "pom.xml" {
			dst[f] = true
		}
	}
}

func normalizeModules(modules []string) []string {
	seen := make(map[string]bool, len(modules))
	out := make([]string, 0, len(modules))
	for _, m := range modules {
		nm := normalizeRelPath(m)
		if nm != "" && !seen[nm] {
			seen[nm] = true
			out = append(out, nm)
		}
	}
	// 按长度降序优先匹配更深层模块
	sort.Slice(out, func(i, j int) bool {
		if len(out[i]) != len(out[j]) {
			return len(out[i]) > len(out[j])
		}
		return out[i] < out[j]
	})
	return out
}

func matchExactModule(rel string, modules []string) string {
	for _, m := range modules {
		if rel == m {
			return m
		}
	}
	return ""
}

func matchOwnerModule(rel string, modules []string) string {
	for _, m := range modules {
		if rel == m || strings.HasPrefix(rel, m+"/") {
			return m
		}
	}
	return ""
}

func normalizeRelPath(p string) string {
	cleaned := strings.ReplaceAll(strings.TrimSpace(p), "\\", "/")
	cleaned = strings.TrimPrefix(path.Clean(cleaned), "./")
	cleaned = strings.TrimPrefix(cleaned, "/")
	if cleaned == "." || cleaned == "" || strings.HasPrefix(cleaned, "..") {
		return ""
	}
	return cleaned
}

func sortedKeys(m map[string]bool) []string {
	if len(m) == 0 {
		return nil
	}
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
