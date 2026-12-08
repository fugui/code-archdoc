package testutil

import (
	"testing"

	"code-archdoc/config"
	"code-archdoc/models"
	"code-common/backend/testdb"

	"gorm.io/gorm"
)

const archdocSchemaTemplateKey = "archdoc_full_schema_v1"

// SetupArchdocDB 创建并初始化物理隔离测试库（启用 testdb.RunMain 时自动复用进程级模板库）。
func SetupArchdocDB(t *testing.T) *gorm.DB {
	t.Helper()
	db := testdb.SetupIsolatedDBWithInit(t, config.ModuleKey, archdocSchemaTemplateKey, func(tplDB *gorm.DB) error {
		if err := models.EnsureSharedTablesForTest(tplDB); err != nil {
			return err
		}
		return models.SetupWithDB(tplDB)
	})
	models.DB = db
	return db
}
