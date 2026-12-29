package drift

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"regexp"
	"strconv"
	"strings"

	"code-archdoc/pkg/repomap"
)

// DiffU0Reader 读取单文件在 oldSHA..newSHA 间的 git diff -U0 原始文本。
type DiffU0Reader func(ctx context.Context, oldSHA, newSHA, repoRelPath string) (string, error)

// DiffHunk 表示 git diff -U0 中的单个 @@ -a[,b] +c[,d] @@ 变更块。
type DiffHunk struct {
	OldStart int
	OldCount int
	NewStart int
	NewCount int
}

// RelocationStatus 表示无 AST 文本锚点重定位结果。
type RelocationStatus string

const (
	RelocationUnchanged RelocationStatus = "unchanged"
	RelocationModified  RelocationStatus = "modified"
	RelocationRemoved   RelocationStatus = "removed"
	RelocationAmbiguous RelocationStatus = "ambiguous"
)

var reDiffU0Hunk = regexp.MustCompile(`(?m)^@@\s+-(\d+)(?:,(\d+))?\s+\+(\d+)(?:,(\d+))?\s+@@`)

// ParseUnifiedDiffU0Hunks 解析 git diff -U0 的全部 hunk 坐标。
func ParseUnifiedDiffU0Hunks(diffText string) []DiffHunk {
	matches := reDiffU0Hunk.FindAllStringSubmatch(diffText, -1)
	if len(matches) == 0 {
		return nil
	}
	out := make([]DiffHunk, 0, len(matches))
	for _, m := range matches {
		oldStart, _ := strconv.Atoi(m[1])
		oldCount := 1
		if m[2] != "" {
			oldCount, _ = strconv.Atoi(m[2])
		}
		newStart, _ := strconv.Atoi(m[3])
		newCount := 1
		if m[4] != "" {
			newCount, _ = strconv.Atoi(m[4])
		}
		out = append(out, DiffHunk{
			OldStart: oldStart,
			OldCount: oldCount,
			NewStart: newStart,
			NewCount: newCount,
		})
	}
	return out
}

// RelocateLineRange 按 git diff -U0 累计旧/新侧行偏移，映射 [oldStart..oldEnd] 到新文件坐标，并判断是否落入变更窗口。
func RelocateLineRange(oldStart, oldEnd int, hunks []DiffHunk) (mappedStart, mappedEnd int, overlapped bool, deletedAll bool) {
	if oldStart <= 0 {
		return 0, 0, false, false
	}
	if oldEnd < oldStart {
		oldEnd = oldStart
	}

	delta := 0
	for _, h := range hunks {
		if h.OldCount == 0 {
			// 纯插入：在 h.OldStart 行之后插入 h.NewCount 行
			if h.OldStart < oldStart {
				delta += h.NewCount
			} else if h.OldStart >= oldStart && h.OldStart < oldEnd {
				overlapped = true
			}
			continue
		}

		hOldEnd := h.OldStart + h.OldCount - 1
		if hOldEnd < oldStart {
			delta += h.NewCount - h.OldCount
			continue
		}
		if h.OldStart > oldEnd {
			break
		}
		// hunk 与 [oldStart..oldEnd] 有交集
		overlapped = true
		if h.OldStart <= oldStart && hOldEnd >= oldEnd && h.NewCount == 0 {
			deletedAll = true
		}
	}

	mappedStart = oldStart + delta
	mappedEnd = oldEnd + delta
	if mappedStart < 1 {
		mappedStart = 1
	}
	if mappedEnd < mappedStart {
		mappedEnd = mappedStart
	}
	return mappedStart, mappedEnd, overlapped, deletedAll
}

// RelocateAndCompareSnippet 执行 ADR-15 D-5 无 AST 文本重定位与 snippet_hash 比对：
// 1. 先检查 git diff -U0 映射后的新行区间：若 snippet_hash 完全一致 -> 纯行号平移、零漂移；
// 2. 若未命中或落入变更窗口，先在 ±20 行邻域查找唯一匹配内容，再在全文件查找唯一匹配内容；
// 3. 唯一命中且 snippet_hash 一致 -> 零漂移；多处命中 -> ambiguous；完全删除 -> removed；其余 -> modified。
func RelocateAndCompareSnippet(oldStart, oldEnd int, expectedSnippetHash string, hunks []DiffHunk, newContent []byte) RelocationStatus {
	if expectedSnippetHash == "" {
		return RelocationAmbiguous
	}
	normNew := strings.ReplaceAll(string(newContent), "\r\n", "\n")
	lines := strings.Split(normNew, "\n")
	if len(lines) > 0 && lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	if len(lines) == 0 {
		return RelocationRemoved
	}

	windowLen := 1
	if oldStart > 0 && oldEnd >= oldStart {
		windowLen = oldEnd - oldStart + 1
	}

	mappedStart, mappedEnd, overlapped, deletedAll := RelocateLineRange(oldStart, oldEnd, hunks)

	// 1. 优先核验映射位置（未落入重叠变更窗口时直接精准验证）
	if !overlapped && mappedStart >= 1 && mappedEnd <= len(lines) {
		candidate := strings.Join(lines[mappedStart-1:mappedEnd], "\n")
		if computeNormalizedSnippetHash(candidate) == expectedSnippetHash {
			return RelocationUnchanged
		}
	}

	// 2. 在映射位置 ±20 行邻域内搜索唯一匹配窗口
	if windowLen <= len(lines) {
		center := mappedStart
		if center < 1 {
			center = 1
		}
		searchLow := center - 20
		if searchLow < 1 {
			searchLow = 1
		}
		searchHigh := center + 20
		if maxStart := len(lines) - windowLen + 1; searchHigh > maxStart {
			searchHigh = maxStart
		}
		nearHits := countHashMatchesInRange(lines, windowLen, searchLow, searchHigh, expectedSnippetHash)
		if nearHits == 1 {
			// 确认全文件是否也存在多个拷贝（仅当全文件存在多个拷贝且 hunk 重叠才判歧义）
			if overlapped {
				totalHits := countHashMatchesInRange(lines, windowLen, 1, len(lines)-windowLen+1, expectedSnippetHash)
				if totalHits > 1 {
					return RelocationAmbiguous
				}
			}
			return RelocationUnchanged
		}
		if nearHits > 1 {
			return RelocationAmbiguous
		}

		// 3. 全文件兜底唯一匹配检索
		totalHits := countHashMatchesInRange(lines, windowLen, 1, len(lines)-windowLen+1, expectedSnippetHash)
		if totalHits == 1 {
			return RelocationUnchanged
		}
		if totalHits > 1 {
			return RelocationAmbiguous
		}
	}

	// 4. 全文件均未匹配到原片段
	if deletedAll || mappedStart > len(lines) {
		return RelocationRemoved
	}
	return RelocationModified
}

func countHashMatchesInRange(lines []string, windowLen, startLine, endLine int, expectedHash string) int {
	if windowLen <= 0 || startLine > endLine || len(lines) < windowLen {
		return 0
	}
	if startLine < 1 {
		startLine = 1
	}
	maxStart := len(lines) - windowLen + 1
	if endLine > maxStart {
		endLine = maxStart
	}
	hits := 0
	for s := startLine; s <= endLine; s++ {
		seg := strings.Join(lines[s-1:s-1+windowLen], "\n")
		if computeNormalizedSnippetHash(seg) == expectedHash {
			hits++
		}
	}
	return hits
}

func computeNormalizedSnippetHash(snippet string) string {
	norm := strings.ReplaceAll(snippet, "\r\n", "\n")
	sum := sha256.Sum256([]byte(norm))
	return "sha256:" + hex.EncodeToString(sum[:])[:16]
}

// extractProtoContractFingerprints 使用纯 Go pkg/repomap.ParseProtoFile 提取单文件全部 Proto 符号指纹。
func extractProtoContractFingerprints(ctx context.Context, relPath string, content []byte) (map[string]string, bool) {
	res, err := repomap.ParseProtoFile(ctx, relPath, content)
	if err != nil || res == nil || res.Contract == nil || len(res.Diagnostics) > 0 {
		return nil, false
	}
	out := make(map[string]string)
	for _, svc := range res.Contract.Services {
		out[svc.FullName] = svc.ContentFingerprint
		out[svc.Name] = svc.ContentFingerprint
		for _, rpc := range svc.RPCs {
			out[svc.FullName+"/"+rpc.MethodName] = rpc.ContentFingerprint
		}
	}
	for _, msg := range res.Contract.Messages {
		out[msg.FullName] = msg.ContentFingerprint
		out[msg.Name] = msg.ContentFingerprint
	}
	for _, en := range res.Contract.Enums {
		out[en.FullName] = en.ContentFingerprint
		out[en.Name] = en.ContentFingerprint
	}
	return out, true
}
