package doctype

import (
	"embed"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sort"
	"time"

	"code-archdoc/pkg/sandbox"

	"github.com/google/uuid"
)

//go:embed builtin
var builtinFS embed.FS

// BuiltinSlugs 固定顺序的 6 类内置 DocType 标识（ADR-16 新增第 6 个内置模板 feature-design）
var BuiltinSlugs = []string{
	"system-architecture",
	"data-and-contract",
	"ops-and-config",
	"code-walkthrough",
	"agents-context",
	"feature-design",
}

// SeedBuiltinDocTypes 将编译期内嵌的 6 类 v2 默认 DocType 幂等初始化至 docTypesRoot。
// ADR-15 D-3 升级策略：
//  1. 若目标 <slug>/ 不存在：原子写入 v2 内置资产；
//  2. 若目标 <slug>/ 已存在且 meta.json 仍为 v1（schema_version < 2）：先完整备份原目录至
//     <docTypesRoot>/.backup_v1/<slug>-<timestamp>/，再原子替换为 v2 内置资产；
//  3. 若目标 <slug>/ 已是 v2（schema_version >= 2）：绝不覆盖管理员已修改的目录资产。
func SeedBuiltinDocTypes(docTypesRoot string) ([]string, error) {
	if err := os.MkdirAll(docTypesRoot, 0750); err != nil {
		return nil, fmt.Errorf("创建 doc_types 根目录失败: %w", err)
	}

	var seeded []string
	for _, slug := range BuiltinSlugs {
		if err := ValidateSlug(slug); err != nil {
			return nil, err
		}
		targetDir, err := sandbox.SafeJoin(docTypesRoot, slug)
		if err != nil {
			return nil, err
		}

		needUpgrade := false
		if st, statErr := os.Stat(targetDir); statErr == nil && st.IsDir() {
			v1, checkErr := isLegacyV1Dir(targetDir)
			if checkErr != nil {
				return nil, fmt.Errorf("检查内置 DocType %s 版本失败: %w", slug, checkErr)
			}
			if !v1 {
				// 已是 v2：绝不覆盖管理员修改
				continue
			}
			needUpgrade = true
		}

		// 先将内置 v2 资产写入同父目录下的临时暂存目录，全部 fsync 落盘后再切换
		stageDir := filepath.Join(docTypesRoot, ".tmp-seed-"+slug+"-"+uuid.NewString())
		if err := writeBuiltinToDir(slug, stageDir); err != nil {
			_ = os.RemoveAll(stageDir)
			return nil, err
		}

		if needUpgrade {
			backupRoot := filepath.Join(docTypesRoot, ".backup_v1")
			if err := os.MkdirAll(backupRoot, 0750); err != nil {
				_ = os.RemoveAll(stageDir)
				return nil, fmt.Errorf("创建 v1 备份目录失败: %w", err)
			}
			backupDir := filepath.Join(backupRoot, fmt.Sprintf("%s-%s", slug, time.Now().UTC().Format("20060102T150405Z")))
			if _, statErr := os.Stat(backupDir); statErr == nil {
				backupDir = backupDir + "-" + uuid.NewString()[:8]
			}
			// 原子迁移旧 v1 目录至备份目录，再原子将新 v2 暂存目录落位
			if err := os.Rename(targetDir, backupDir); err != nil {
				_ = os.RemoveAll(stageDir)
				return nil, fmt.Errorf("备份 v1 DocType %s 失败: %w", slug, err)
			}
			if err := os.Rename(stageDir, targetDir); err != nil {
				// 尽力回滚备份目录
				_ = os.Rename(backupDir, targetDir)
				_ = os.RemoveAll(stageDir)
				return nil, fmt.Errorf("原子替换 v2 DocType %s 失败: %w", slug, err)
			}
		} else {
			if err := os.Rename(stageDir, targetDir); err != nil {
				_ = os.RemoveAll(stageDir)
				return nil, fmt.Errorf("原子落位内置 DocType %s 失败: %w", slug, err)
			}
		}

		seeded = append(seeded, slug)
	}

	sort.Strings(seeded)
	return seeded, nil
}

func isLegacyV1Dir(dirPath string) (bool, error) {
	metaPath := filepath.Join(dirPath, "meta.json")
	raw, err := os.ReadFile(metaPath)
	if err != nil {
		if os.IsNotExist(err) {
			return true, nil
		}
		return false, err
	}
	var probe struct {
		SchemaVersion int `json:"schema_version"`
	}
	if err := json.Unmarshal(raw, &probe); err != nil {
		return false, err
	}
	return probe.SchemaVersion < CurrentSchemaVersion, nil
}

func writeBuiltinToDir(slug, destDir string) error {
	srcDir := path.Join("builtin", slug)
	entries, err := fs.ReadDir(builtinFS, srcDir)
	if err != nil {
		return fmt.Errorf("读取内置 DocType %s 资产失败: %w", slug, err)
	}
	if err := os.MkdirAll(destDir, 0750); err != nil {
		return fmt.Errorf("创建暂存目录 %s 失败: %w", destDir, err)
	}
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		data, readErr := fs.ReadFile(builtinFS, path.Join(srcDir, entry.Name()))
		if readErr != nil {
			return fmt.Errorf("读取内置文件 %s/%s 失败: %w", slug, entry.Name(), readErr)
		}
		destPath := filepath.Join(destDir, entry.Name())
		if writeErr := atomicWriteAssetFile(destPath, data); writeErr != nil {
			return fmt.Errorf("写入内置文件 %s/%s 失败: %w", slug, entry.Name(), writeErr)
		}
	}
	return nil
}
