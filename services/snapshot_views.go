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
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"code-archdoc/config"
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
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return "", nil, err
	}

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
	// 升级目录前缀为 v2_repo_，使历史并发竞态可能遗留的残缺旧视图自动失效
	viewName := fmt.Sprintf("v2_repo_%d_%s_%s", repoID, shaShort, hex.EncodeToString(subSum[:])[:10])
	targetDir, err := sandbox.SafeJoin(viewsBase, viewName)
	if err != nil {
		return "", nil, err
	}

	// 快路径：同一提交同一子模块视图已存在且不含 .git，续期 mtime 后直接复用
	if reuseReadyView(targetDir) {
		return targetDir, func() {}, nil
	}

	val, exportErr, _ := s.viewExportSF.Do(targetDir, func() (any, error) {
		if reuseReadyView(targetDir) {
			return targetDir, nil
		}
		if st, statErr := os.Stat(targetDir); statErr == nil {
			if err := os.RemoveAll(targetDir); err != nil {
				return nil, fmt.Errorf("清理无效只读视图目录失败: %w", err)
			}
			_ = st
		}

		stageDir, mkErr := os.MkdirTemp(viewsBase, "."+viewName+".tmp-*")
		if mkErr != nil {
			return nil, fmt.Errorf("创建只读视图暂存目录失败: %w", mkErr)
		}
		if chmodErr := os.Chmod(stageDir, 0750); chmodErr != nil {
			if rmErr := os.RemoveAll(stageDir); rmErr != nil {
				log.Printf("[%s] 清理暂存目录 %s 失败: %v", config.ServiceName, stageDir, rmErr)
			}
			return nil, fmt.Errorf("设置暂存目录权限失败: %w", chmodErr)
		}
		cleanupStage := true
		defer func() {
			if cleanupStage {
				if rmErr := os.RemoveAll(stageDir); rmErr != nil && !os.IsNotExist(rmErr) {
					log.Printf("[%s] 清理暂存目录 %s 失败: %v", config.ServiceName, stageDir, rmErr)
				}
			}
		}()

		// 独立派生超时上下文，避免单个调用方取消误伤 singleflight 共享等待者
		exportCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Minute)
		defer cancel()

		// 优先通过 git archive <sha> -- <subdir> 从固定提交无损导出（天然不含 .git）
		archived := false
		if strings.TrimSpace(commitSHA) != "" {
			if archErr := exportViaGitArchive(exportCtx, repoRoot, commitSHA, normSub, stageDir); archErr == nil {
				archived = true
			} else {
				log.Printf("[%s] git archive 导出子模块只读视图失败，降级为受限只读复制 (repo=%d, subdir=%q, sha=%s): %v",
					config.ServiceName, repoID, normSub, shaShort, archErr)
			}
		}
		if !archived {
			// 重建独占暂存目录，防止 git archive 半写残留的 0440 文件导致降级复制 permission denied
			if rmErr := os.RemoveAll(stageDir); rmErr != nil && !os.IsNotExist(rmErr) {
				return nil, fmt.Errorf("重建暂存目录失败: %w", rmErr)
			}
			if mkErr := os.MkdirAll(stageDir, 0750); mkErr != nil {
				return nil, fmt.Errorf("重建暂存目录失败: %w", mkErr)
			}
			// 兜底：从沙箱受管子目录安全只读复制（严格跳过 .git 与 *.env*，阻断符号链接逃逸）
			srcSub, joinErr := sandbox.SafeJoin(repoRoot, normSub)
			if joinErr != nil {
				return nil, joinErr
			}
			if cpErr := copySubmoduleReadOnly(srcSub, stageDir); cpErr != nil {
				return nil, cpErr
			}
		}

		if err := os.Rename(stageDir, targetDir); err != nil {
			// 跨进程/实例并发场景下若其他进程已成功落位且不含 .git，直接复用
			if reuseReadyView(targetDir) {
				return targetDir, nil
			}
			// 目标仍存在且含 .git 时清理后重试一次原子落位
			if _, gitErr := os.Stat(filepath.Join(targetDir, ".git")); gitErr == nil {
				if rmErr := os.RemoveAll(targetDir); rmErr == nil {
					if retryErr := os.Rename(stageDir, targetDir); retryErr == nil {
						cleanupStage = false
						touchViewDir(targetDir)
						return targetDir, nil
					}
				}
			}
			return nil, fmt.Errorf("原子落位子模块只读视图失败: %w", err)
		}
		cleanupStage = false
		touchViewDir(targetDir)
		return targetDir, nil
	})
	if exportErr != nil {
		return "", nil, exportErr
	}
	if err := ctx.Err(); err != nil {
		return "", nil, err
	}
	return val.(string), func() {}, nil
}

func reuseReadyView(targetDir string) bool {
	st, statErr := os.Stat(targetDir)
	if statErr != nil || !st.IsDir() {
		return false
	}
	if _, gitErr := os.Stat(filepath.Join(targetDir, ".git")); !os.IsNotExist(gitErr) {
		return false
	}
	touchViewDir(targetDir)
	return true
}

func touchViewDir(dir string) {
	now := time.Now()
	if err := os.Chtimes(dir, now, now); err != nil && !os.IsNotExist(err) {
		log.Printf("[%s] 刷新只读视图访问时间 %s 失败: %v", config.ServiceName, dir, err)
	}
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
