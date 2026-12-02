package model

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/setting/system_setting"
	"github.com/glebarez/sqlite"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/mysql"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	"gorm.io/gorm/schema"
)

func TestValidateOptionValueRejectsInvalidMaxTokenAutoGroups(t *testing.T) {
	for _, value := range []string{"", "0", "-1", "1.5", "invalid"} {
		t.Run(value, func(t *testing.T) {
			assert.Error(t, validateOptionValue("MaxTokenAutoGroups", value))
		})
	}
	require.NoError(t, validateOptionValue("MaxTokenAutoGroups", "999999"))
}

func TestValidateOptionValueRejectsSystemTaskRetentionBelowOneDay(t *testing.T) {
	for _, value := range []string{"", "0", "-1", "1.5", "invalid"} {
		t.Run(value, func(t *testing.T) {
			assert.Error(t, validateOptionValue("system_task_setting.retention_days", value))
		})
	}
	require.NoError(t, validateOptionValue("system_task_setting.retention_days", "1"))
	require.NoError(t, validateOptionValue("system_task_setting.retention_days", "30"))
}

func TestPayloadArchiveOptionPersistsAndReloads(t *testing.T) {
	for _, name := range []string{"sqlite", "mysql", "postgres"} {
		t.Run(name, func(t *testing.T) {
			var dialector gorm.Dialector
			versionQuery := "SELECT VERSION()"
			switch name {
			case "sqlite":
				dialector = sqlite.Open(filepath.Join(t.TempDir(), "archive.db"))
				versionQuery = "SELECT sqlite_version()"
			case "mysql":
				dsn := os.Getenv("TEST_MYSQL_DSN")
				if dsn == "" {
					t.Skip("TEST_MYSQL_DSN is not configured")
				}
				dialector = mysql.Open(dsn)
			case "postgres":
				dsn := os.Getenv("TEST_POSTGRES_DSN")
				if dsn == "" {
					t.Skip("TEST_POSTGRES_DSN is not configured")
				}
				dialector = postgres.Open(dsn)
			}
			db, err := gorm.Open(dialector, &gorm.Config{NamingStrategy: schema.NamingStrategy{TablePrefix: "payload_policy_test_"}})
			require.NoError(t, err)
			previousDB, previousMap, previousPolicy := DB, common.OptionMap, system_setting.GetPayloadArchivePolicy()
			DB, common.OptionMap = db, map[string]string{}
			t.Cleanup(func() {
				_ = db.Migrator().DropTable(&Option{}, &SystemTask{})
				DB, common.OptionMap = previousDB, previousMap
				system_setting.SetPayloadArchivePolicy(previousPolicy)
			})
			var version string
			require.NoError(t, db.Raw(versionQuery).Scan(&version).Error)
			t.Logf("%s", version)
			require.NoError(t, db.AutoMigrate(&Option{}, &SystemTask{}))
			const key = system_setting.PayloadArchivePolicyOption
			require.NoError(t, UpdateOption(key, `{"enabled":true,"sample_percent":25,"scope":{"channel_ids":[3]}}`))
			assert.True(t, system_setting.GetPayloadArchivePolicy().Enabled)
			require.Error(t, UpdateOption(key, `{"enabled":false,"sample_percent":101}`))
			system_setting.SetPayloadArchivePolicy(system_setting.PayloadArchivePolicy{})
			require.NoError(t, LoadOptionsFromDatabase())
			reloaded := system_setting.GetPayloadArchivePolicy()
			assert.True(t, reloaded.Enabled)
			assert.Equal(t, 25, reloaded.SamplePercent)
			assert.Equal(t, []int{3}, reloaded.Scope.ChannelIDs)
			var tasks int64
			require.NoError(t, db.Model(&SystemTask{}).Where("type = ?", SyncTaskType(SyncTopicOptions)).Count(&tasks).Error)
			assert.EqualValues(t, 1, tasks)
		})
	}
}
