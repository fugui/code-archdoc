package services

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"code-archdoc/pkg/repomap"
	"code-archdoc/pkg/sandbox"
)

// ExportReadOnlySubmoduleView 为单常驻 opencode serve 提供安全的目标工作目录（ADR-15 P0-1）：
//   - 整仓模式（subdir == ""）：直接返回受管只读工作树路径；
//   - Monorepo 子模块模式（subdir != ""）：基于固定提交导出不含顶层 .git 的纯只读子目录至 sandbox_views，
//     利用无 .git 自然收敛 OpenCode 原生文件访问边界，彻底阻断兄弟子模块串读与路径漂移。
func (s *SnapshotService) ExportReadOnlySubmoduleView(
	ctx context.Context,
	repoID uint,
	repoRoot string,
	commitSHA string,
	subdir string,
) (viewDir string, cleanup func(), err error) {
	normSub, err := sandbox.NormalizeSubdir(subdir)
	if err != nil {
		return "", nil, err
	}
	if normSub == "" {
		return repoRoot, func() {}, nil
	}

	viewsBase := filepath.Join(filepath.Dir(s.sandboxDir), "sandbox_views")
	if err := os.MkdirAll(viewsBase, 0750); err != nil {
		return "", nil, fmt.Errorf("创建只读视图根目录失败: %w", err)
	}

	shaShort := commitSHA
	if len(shaShort) > 12 {
		shaShort = shaShort[:12]
	}
	if shaShort == "" {
		shaShort = "head"
	}
	subSum := sha256.Sum256([]byte(normSub))
	viewName := fmt.Sprintf("repo_%d_%s_%s", repoID, shaShort, hex.EncodeToString(subSum[:])[:10])
	targetDir, err := sandbox.SafeJoin(viewsBase, viewName)
	if err != nil {
		return "", nil, err
	}

	// 若同一提交同一子模块视图已存在且不含 .git，直接复用
	if st, statErr := os.Stat(targetDir); statErr == nil && st.IsDir() {
		if _, gitErr := os.Stat(filepath.Join(targetDir, ".git")); os.IsNotExist(gitErr) {
			return targetDir, func() {}, nil
		}
		_ = os.RemoveAll(targetDir)
	}

	stageDir := targetDir + ".tmp"
	_ = os.RemoveAll(stageDir)
	if err := os.MkdirAll(stageDir, 0750); err != nil {
		return "", nil, err
	}

	// 优先通过 git archive <sha> -- <subdir> 从固定提交无损导出（天然不含 .git）
	archived := false
	if strings.TrimSpace(commitSHA) != "" {
		if archErr := exportViaGitArchive(ctx, repoRoot, commitSHA, normSub, stageDir); archErr == nil {
			archived = true
		}
	}
	if !archived {
		// 兜底：从沙箱受管子目录安全只读复制（严格跳过 .git 与 *.env*，阻断符号链接逃逸）
		srcSub, joinErr := sandbox.SafeJoin(repoRoot, normSub)
		if joinErr != nil {
			_ = os.RemoveAll(stageDir)
			return "", nil, joinErr
		}
		if cpErr := copySubmoduleReadOnly(srcSub, stageDir); cpErr != nil {
			_ = os.RemoveAll(stageDir)
			return "", nil, cpErr
		}
	}

	if err := os.Rename(stageDir, targetDir); err != nil {
		_ = os.RemoveAll(stageDir)
		// 并发情况下若其他协程已成功落位，复用即可
		if st, statErr := os.Stat(targetDir); statErr == nil && st.IsDir() {
			return targetDir, func() {}, nil
		}
		return "", nil, fmt.Errorf("原子落位子模块只读视图失败: %w", err)
	}
	return targetDir, func() {}, nil
}

func exportViaGitArchive(ctx context.Context, repoRoot, commitSHA, normSub, destDir string) error {
	cmd := exec.CommandContext(ctx, "git", "-C", repoRoot, "archive", "--format=tar", commitSHA, "--", normSub)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("git archive 失败: %w (%s)", err, strings.TrimSpace(stderr.String()))
	}

	tr := tar.NewReader(&stdout)
	prefix := strings.TrimRight(normSub, "/") + "/"
	extractedAny := false
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return err
		}
		cleanName := strings.TrimPrefix(filepath.ToSlash(hdr.Name), "./")
		if !strings.HasPrefix(cleanName, prefix) {
			continue
		}
		rel := strings.TrimPrefix(cleanName, prefix)
		if rel == "" || rel == "." {
			continue
		}
		if isDeniedViewPath(rel) {
			continue
		}
		// 禁止解压任何符号链接防止逃逸
		if hdr.Typeflag == tar.TypeSymlink || hdr.Typeflag == tar.TypeLink {
			continue
		}
		dstPath, joinErr := sandbox.SafeJoin(destDir, rel)
		if joinErr != nil {
			continue
		}
		switch hdr.Typeflag {
		case tar.TypeDir:
			if err := os.MkdirAll(dstPath, 0750); err != nil {
				return err
			}
		case tar.TypeReg:
			if err := os.MkdirAll(filepath.Dir(dstPath), 0750); err != nil {
				return err
			}
			f, err := os.OpenFile(dstPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0440)
			if err != nil {
				return err
			}
			if _, err := io.Copy(f, tr); err != nil {
				_ = f.Close()
				return err
			}
			if err := f.Close(); err != nil {
				return err
			}
			extractedAny = true
		}
	}
	if !extractedAny {
		return fmt.Errorf("git archive 未导出任何文件")
	}
	return nil
}

func copySubmoduleReadOnly(srcRoot, destRoot string) error {
	realSrcRoot, err := filepath.EvalSymlinks(srcRoot)
	if err != nil {
		return err
	}
	return filepath.WalkDir(realSrcRoot, func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		rel, err := filepath.Rel(realSrcRoot, p)
		if err != nil {
			return err
		}
		if rel == "." {
			return nil
		}
		relSlash := filepath.ToSlash(rel)
		if isDeniedViewPath(relSlash) {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if d.Type()&os.ModeSymlink != 0 {
			return nil
		}
		dstPath, err := sandbox.SafeJoin(destRoot, relSlash)
		if err != nil {
			return nil
		}
		if d.IsDir() {
			return os.MkdirAll(dstPath, 0750)
		}
		raw, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		if err := os.MkdirAll(filepath.Dir(dstPath), 0750); err != nil {
			return err
		}
		return os.WriteFile(dstPath, raw, 0440)
	})
}

func isDeniedViewPath(relSlash string) bool {
	parts := strings.Split(relSlash, "/")
	for _, seg := range parts {
		lower := strings.ToLower(seg)
		if lower == ".git" || lower == ".env" || strings.HasPrefix(lower, ".env.") || strings.HasSuffix(lower, ".env") {
			return true
		}
	}
	return false
}

// BuildRepoMapForScope 使用纯 Go pkg/repomap 与 pkg/sandbox.FileWalker 构建轻量仓库地图（零 CGO）。
func (s *SnapshotService) BuildRepoMapForScope(
	ctx context.Context,
	repoRoot string,
	subdir string,
	modules []string,
) (*repomap.RepoMap, error) {
	normSub, err := sandbox.NormalizeSubdir(subdir)
	if err != nil {
		return nil, err
	}
	scopeRoot := repoRoot
	if normSub != "" {
		scopeRoot, err = sandbox.SafeJoin(repoRoot, normSub)
		if err != nil {
			return nil, err
		}
	}

	walker := sandbox.NewFileWalker()
	walkOpts := sandbox.WalkOptions{MaxFileBytes: s.maxFileBytes}
	walkRes, err := walker.Walk(ctx, repoRoot, "", walkOpts)
	if err != nil {
		return nil, fmt.Errorf("遍历仓库文件失败: %w", err)
	}

	inputs := make([]repomap.FileInput, 0, len(walkRes.Files))
	for _, f := range walkRes.Files {
		inputs = append(inputs, repomap.FileInput{
			RelPath:  f.RelPath,
			Language: repomap.DetectLanguage(f.RelPath),
			Size:     f.Size,
		})
	}
	reader := func(relPath string) ([]byte, error) {
		safeAbs, jErr := sandbox.SafeJoin(repoRoot, relPath)
		if jErr != nil {
			return nil, jErr
		}
		return os.ReadFile(safeAbs)
	}

	// 若扫描目标是子模块且没有提供跨模块列表，直接针对 scopeRoot 构图
	if normSub != "" && len(modules) == 0 {
		subWalk, subErr := walker.Walk(ctx, repoRoot, normSub, walkOpts)
		if subErr != nil {
			return nil, subErr
		}
		subInputs := make([]repomap.FileInput, 0, len(subWalk.Files))
		for _, f := range subWalk.Files {
			subInputs = append(subInputs, repomap.FileInput{
				RelPath:  f.RelPath,
				Language: repomap.DetectLanguage(f.RelPath),
				Size:     f.Size,
			})
		}
		subReader := func(relPath string) ([]byte, error) {
			safeAbs, jErr := sandbox.SafeJoin(scopeRoot, relPath)
			if jErr != nil {
				return nil, jErr
			}
			return os.ReadFile(safeAbs)
		}
		return repomap.BuildRepoMap(ctx, repomap.BuildOptions{
			ScopePath:           normSub,
			Files:               subInputs,
			SkippedFiles:        subWalk.Stats.SkippedFiles,
			SkippedNoiseSummary: subWalk.Stats.SkippedByRule,
			Reader:              subReader,
		})
	}

	return repomap.BuildRepoMap(ctx, repomap.BuildOptions{
		ScopePath:           normSub,
		TargetModule:        normSub,
		Modules:             modules,
		Files:               inputs,
		SkippedFiles:        walkRes.Stats.SkippedFiles,
		SkippedNoiseSummary: walkRes.Stats.SkippedByRule,
		Reader:              reader,
	})
}
