package controller

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/service"
	"github.com/QuantumNous/new-api/setting/operation_setting"

	"github.com/alicebob/miniredis/v2"
	"github.com/gin-gonic/gin"
	"github.com/go-redis/redis/v8"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

// callLogHandler runs a log handler as the given user and returns the JSON
// lines of the response.
func callLogHandler(t *testing.T, handler gin.HandlerFunc, userId int, role int, query string) []map[string]any {
	t.Helper()
	recorder := httptest.NewRecorder()
	ctx, _ := gin.CreateTestContext(recorder)
	ctx.Request = httptest.NewRequest(http.MethodGet, "/api/log?"+query, nil)
	ctx.Set("id", userId)
	ctx.Set("role", role)
	handler(ctx)
	var lines []map[string]any
	for line := range strings.SplitSeq(strings.TrimSpace(recorder.Body.String()), "\n") {
		var value map[string]any
		require.NoError(t, common.UnmarshalJsonStr(line, &value))
		lines = append(lines, value)
	}
	return lines
}

func exportedRequestIds(lines []map[string]any) []any {
	ids := make([]any, 0, len(lines))
	for _, line := range lines[:len(lines)-1] {
		ids = append(ids, line["request_id"])
	}
	return ids
}

// seedExportLogs stores logs of two users: three in the last hour and one
// from 400 days ago.
func seedExportLogs(t *testing.T, mainDB *gorm.DB, logDB *gorm.DB, now int64) {
	t.Helper()
	require.NoError(t, mainDB.Create(&model.Channel{Id: 9, Name: "primary"}).Error)
	logs := []model.Log{
		{UserId: 1, Username: "alice", CreatedAt: now - 3600, Type: model.LogTypeConsume, ModelName: "gpt-a", ChannelId: 9, Quota: 10, RequestId: "a-1", Other: `{"admin_info":{"use_channel":["9"]}}`},
		{UserId: 2, Username: "bob", CreatedAt: now - 1800, Type: model.LogTypeConsume, ModelName: "gpt-b", ChannelId: 9, Quota: 20, RequestId: "b-1"},
		{UserId: 1, Username: "alice", CreatedAt: now - 60, Type: model.LogTypeError, ModelName: "gpt-a", RequestId: "a-2"},
		{UserId: 1, Username: "alice", CreatedAt: now - 400*24*3600, Type: model.LogTypeConsume, ModelName: "gpt-a", RequestId: "a-old"},
	}
	for i := range logs {
		require.NoError(t, logDB.Create(&logs[i]).Error)
	}
}

func useLogExportDatabases(t *testing.T, mainDB *gorm.DB, logDB *gorm.DB, mainType common.DatabaseType, logType common.DatabaseType) {
	t.Helper()
	previousDB, previousLogDB := model.DB, model.LOG_DB
	previousMain, previousLog := common.MainDatabaseType(), common.LogDatabaseType()
	previousRedis, previousMemory := common.RedisEnabled, common.MemoryCacheEnabled
	model.DB, model.LOG_DB = mainDB, logDB
	common.SetDatabaseTypes(mainType, logType)
	common.RedisEnabled, common.MemoryCacheEnabled = false, false
	t.Cleanup(func() {
		model.DB, model.LOG_DB = previousDB, previousLogDB
		common.SetDatabaseTypes(previousMain, previousLog)
		common.RedisEnabled, common.MemoryCacheEnabled = previousRedis, previousMemory
	})
}

func TestLogExportDatabaseMatrix(t *testing.T) {
	gin.SetMode(gin.TestMode)
	previousMaster := common.IsMasterNode
	common.IsMasterNode = true
	t.Cleanup(func() { common.IsMasterNode = previousMaster })
	for _, tc := range []struct {
		kind, env string
		typ       common.DatabaseType
	}{
		{"sqlite", "", common.DatabaseTypeSQLite},
		{"mysql", "AUDIT_MYSQL_DSN", common.DatabaseTypeMySQL},
		{"postgres", "AUDIT_POSTGRES_DSN", common.DatabaseTypePostgreSQL},
		{"clickhouse", "AUDIT_CLICKHOUSE_DSN", common.DatabaseTypeClickHouse},
	} {
		t.Run(tc.kind, func(t *testing.T) {
			dsn := os.Getenv(tc.env)
			if tc.env != "" && dsn == "" {
				t.Skip(tc.env + " is not configured")
			}
			db, isolatedDSN := newAuditTestDatabase(t, tc.kind, dsn)
			mainDB, mainType := db, tc.typ
			if tc.kind == "clickhouse" {
				mainDB, _ = newAuditTestDatabase(t, "sqlite", "")
				mainType = common.DatabaseTypeSQLite
			}
			useLogExportDatabases(t, mainDB, db, mainType, tc.typ)
			require.NoError(t, mainDB.AutoMigrate(&model.Channel{}))
			require.NoError(t, mainDB.AutoMigrate(&model.User{}, &model.Token{}))
			if tc.kind == "clickhouse" {
				t.Setenv("LOG_SQL_DSN", isolatedDSN)
				require.NoError(t, model.InitLogDB())
			} else {
				require.NoError(t, db.AutoMigrate(&model.Log{}))
			}
			versionSQL := "SELECT version()"
			if tc.kind == "sqlite" {
				versionSQL = "SELECT sqlite_version()"
			}
			var version string
			require.NoError(t, model.LOG_DB.Raw(versionSQL).Scan(&version).Error)
			t.Logf("log database: %s %s", tc.kind, version)
			now := time.Now().Unix()
			seedExportLogs(t, mainDB, model.LOG_DB, now)
			query := fmt.Sprintf("start_timestamp=%d&end_timestamp=%d", now-2*24*3600, now+3600)

			listed := callLogHandler(t, GetUserLogs, 1, common.RoleCommonUser, query)[0]
			require.Equal(t, true, listed["success"])
			assert.EqualValues(t, 2, listed["data"].(map[string]any)["total"])
			listed = callLogHandler(t, GetAllLogs, 3, common.RoleAdminUser, query+"&username=alice")[0]
			require.Equal(t, true, listed["success"])
			assert.EqualValues(t, 2, listed["data"].(map[string]any)["total"])

			own := callLogHandler(t, ExportUserLogs, 1, common.RoleCommonUser, query)
			require.Len(t, own, 3)
			assert.Equal(t, []any{"a-2", "a-1"}, exportedRequestIds(own))
			assert.Equal(t, map[string]any{"success": true, "message": "", "data": map[string]any{"count": float64(2)}}, own[2])
			assert.Equal(t, float64(1), own[0]["id"], "user exports carry list positions, not row ids")
			assert.Empty(t, own[1]["channel_name"])
			assert.NotContains(t, own[1]["other"], "admin_info")

			all := callLogHandler(t, ExportAllLogs, 3, common.RoleAdminUser, query+"&model_name=gpt-%25")
			require.Len(t, all, 4)
			assert.Equal(t, []any{"a-2", "b-1", "a-1"}, exportedRequestIds(all))
			assert.Equal(t, "primary", all[2]["channel_name"])
			assert.Contains(t, all[2]["other"], "admin_info")
			assert.Equal(t, true, all[3]["success"])
			t.Run("token_usage", func(t *testing.T) {
				verifyAllTokenUsage(t)
				verifyTokenUsageByKey(t, mainDB)
			})
			t.Run("key_filter", func(t *testing.T) {
				verifyLogKeyFilter(t, mainDB)
			})
		})
	}
}

func verifyLogKeyFilter(t *testing.T, mainDB *gorm.DB) {
	t.Helper()
	key := model.Token{Id: 201, UserId: 31, Name: "renamed", Key: "TestLogFilterKey"}
	require.NoError(t, mainDB.Create(&key).Error)
	require.NoError(t, mainDB.Delete(&key).Error)
	for _, tc := range []struct {
		handler gin.HandlerFunc
		userID  int
		input   string
		found   bool
	}{
		{ResolveUserLogKey, 31, " sk-" + key.Key + " ", true},
		{ResolveLogKey, 32, key.Key, true},
		{ResolveUserLogKey, 32, key.Key, false},
		{ResolveUserLogKey, 31, strings.ToLower(key.Key), false},
		{ResolveUserLogKey, 31, "%FilterKey", false},
		{ResolveUserLogKey, 31, "sk-", false},
	} {
		body, err := common.Marshal(gin.H{"key": tc.input})
		require.NoError(t, err)
		response := httptest.NewRecorder()
		ctx, _ := gin.CreateTestContext(response)
		ctx.Set("id", tc.userID)
		ctx.Request = httptest.NewRequest(http.MethodPost, "/api/log/resolve-key", strings.NewReader(string(body)))
		tc.handler(ctx)
		var result map[string]any
		require.NoError(t, common.Unmarshal(response.Body.Bytes(), &result))
		assert.Equal(t, tc.found, result["success"], tc.input)
		if tc.found {
			assert.Equal(t, map[string]any{"token_id": float64(201)}, result["data"])
		} else {
			assert.Equal(t, "No keys found", result["message"])
		}
		assert.NotContains(t, response.Body.String(), key.Key)
	}

	now := time.Now().Unix()
	logs := []model.Log{
		{UserId: 31, TokenId: 201, TokenName: "shared", Type: model.LogTypeConsume, CreatedAt: now, RequestId: "match", Quota: 5, PromptTokens: 7, CompletionTokens: 3},
		{UserId: 31, TokenId: 201, TokenName: "old", Type: model.LogTypeConsume, CreatedAt: now - 600, RequestId: "older", Quota: 6},
		{UserId: 31, TokenId: 202, TokenName: "shared", Type: model.LogTypeConsume, CreatedAt: now, RequestId: "other", Quota: 20, PromptTokens: 40},
	}
	for i := range logs {
		require.NoError(t, model.LOG_DB.Create(&logs[i]).Error)
	}
	const query = "token_id=201"
	listed := callLogHandler(t, GetUserLogs, 31, common.RoleCommonUser, query+"&page_size=1")[0]
	require.Equal(t, true, listed["success"], listed)
	page := listed["data"].(map[string]any)
	assert.EqualValues(t, 2, page["total"])
	require.Len(t, page["items"], 1)
	assert.Equal(t, []any{"match", "older"}, exportedRequestIds(callLogHandler(t, ExportAllLogs, 32, common.RoleAdminUser, query)))
	assert.Equal(t, []any{"match"}, exportedRequestIds(callLogHandler(t, ExportUserLogs, 31, common.RoleCommonUser, query+"&token_name=shared")))
	want := map[string]any{"quota": float64(11), "rpm": float64(1), "tpm": float64(10)}
	assert.Equal(t, want, callLogHandler(t, GetLogsStat, 32, common.RoleAdminUser, query)[0]["data"])
	assert.Equal(t, want, callLogHandler(t, GetLogsSelfStat, 31, common.RoleCommonUser, query)[0]["data"])
	assert.Equal(t, map[string]any{"quota": float64(0), "rpm": float64(0), "tpm": float64(0)}, callLogHandler(t, GetLogsSelfStat, 32, common.RoleCommonUser, query)[0]["data"])
	assert.Empty(t, exportedRequestIds(callLogHandler(t, ExportUserLogs, 32, common.RoleCommonUser, query)))
	for _, handler := range []gin.HandlerFunc{GetAllLogs, GetLogsStat, ExportAllLogs} {
		assert.Equal(t, false, callLogHandler(t, handler, 32, common.RoleAdminUser, "token_id=invalid")[0]["success"])
	}
}

func verifyTokenUsageByKey(t *testing.T, mainDB *gorm.DB) {
	t.Helper()
	users := []model.User{
		{Id: 21, Username: "usage-alice", Password: "test-password", AffCode: "usage-alice"},
		{Id: 22, Username: "usage-bob", Password: "test-password", AffCode: "usage-bob"},
	}
	for i := range users {
		require.NoError(t, mainDB.Create(&users[i]).Error)
	}
	tokens := []model.Token{
		{Id: 101, UserId: 21, Key: "5434d98cab53be6e", Name: "Current API"},
		{Id: 102, UserId: 22, Key: "phjqycfgunk6606170", Name: "Renamed API"},
		{Id: 103, UserId: 21, Key: "harddeleted0123456", Name: "Deleted API"},
	}
	for i := range tokens {
		require.NoError(t, mainDB.Create(&tokens[i]).Error)
	}
	require.NoError(t, mainDB.Delete(&tokens[1]).Error)
	require.NoError(t, mainDB.Unscoped().Delete(&tokens[2]).Error)

	now := time.Now().Unix()
	logs := []model.Log{
		{UserId: 21, Username: "usage-alice", TokenId: 101, TokenName: "shared snapshot", CreatedAt: now, Type: model.LogTypeConsume, PromptTokens: 10, CompletionTokens: 5, RequestId: "token-use-101-a", Other: `{"cache_tokens":7,"cache_creation_tokens":2}`},
		{UserId: 21, Username: "usage-alice", TokenId: 101, TokenName: "older snapshot", CreatedAt: now, Type: model.LogTypeConsume, PromptTokens: 5, RequestId: "token-use-101-b", Other: `{"cache_tokens":4}`},
		{UserId: 22, Username: "usage-bob", TokenId: 102, TokenName: "shared snapshot", CreatedAt: now, Type: model.LogTypeConsume, PromptTokens: 30, CompletionTokens: 4, RequestId: "token-use-102"},
		{UserId: 21, Username: "usage-alice", TokenId: 103, TokenName: "Deleted snapshot", CreatedAt: now, Type: model.LogTypeConsume, PromptTokens: 4, CompletionTokens: 6, RequestId: "token-use-103"},
		{UserId: 22, Username: "usage-bob", TokenId: 0, TokenName: "", CreatedAt: now, Type: model.LogTypeConsume, PromptTokens: 1, CompletionTokens: 2, RequestId: "token-use-0"},
	}
	for i := range logs {
		require.NoError(t, model.LOG_DB.Create(&logs[i]).Error)
	}
	today := time.Now().UTC().Format(time.DateOnly)
	baseQuery := "start_date=" + today + "&end_date=" + today + "&timezone=UTC"

	response := callLogHandler(t, GetTokenUsageByKey, 3, common.RoleAdminUser, baseQuery+"&p=1&page_size=2&sort_by=input_tokens&sort_order=asc")[0]
	require.Equal(t, true, response["success"], response)
	page := response["data"].(map[string]any)
	assert.EqualValues(t, 4, page["total"])
	items := page["items"].([]any)
	require.Len(t, items, 2)
	assert.EqualValues(t, 0, items[0].(map[string]any)["token_id"])
	assert.EqualValues(t, 103, items[1].(map[string]any)["token_id"])
	assert.EqualValues(t, 0, items[1].(map[string]any)["cache_read_tokens"])
	response = callLogHandler(t, GetTokenUsageByKey, 3, common.RoleAdminUser, baseQuery+"&sort_by=cache_read_tokens&page_size=1")[0]
	require.Equal(t, true, response["success"], response)
	first := response["data"].(map[string]any)["items"].([]any)[0].(map[string]any)
	assert.EqualValues(t, 101, first["token_id"])
	assert.EqualValues(t, 11, first["cache_read_tokens"])
	assert.EqualValues(t, 20, first["total_tokens"])
	assert.Equal(t, false, callLogHandler(t, GetTokenUsageByKey, 3, common.RoleAdminUser, baseQuery+"&p=-1")[0]["success"])
	assert.Equal(t, false, callLogHandler(t, GetTokenUsageByKey, 3, common.RoleAdminUser, baseQuery+"&page_size=-1")[0]["success"])

	response = callLogHandler(t, GetTokenUsageByKey, 3, common.RoleAdminUser, "start_date=2000-01-01&end_date=2000-01-01&timezone=UTC")[0]
	require.Equal(t, true, response["success"], response)
	emptyItems := response["data"].(map[string]any)["items"].([]any)
	assert.Empty(t, emptyItems)

	response = callLogHandler(t, GetTokenUsageByKey, 3, common.RoleAdminUser, baseQuery+"&keyword=alice")[0]
	require.Equal(t, true, response["success"], response)
	items = response["data"].(map[string]any)["items"].([]any)
	require.Len(t, items, 3)
	assert.EqualValues(t, 101, items[0].(map[string]any)["token_id"])
	assert.EqualValues(t, 103, items[1].(map[string]any)["token_id"])

	keySearch := url.QueryEscape("sk-" + tokens[0].Key)
	response = callLogHandler(t, GetTokenUsageByKey, 3, common.RoleAdminUser, baseQuery+"&keyword="+keySearch)[0]
	require.Equal(t, true, response["success"], response)
	items = response["data"].(map[string]any)["items"].([]any)
	require.Len(t, items, 1)
	activeKey := items[0].(map[string]any)
	assert.EqualValues(t, 101, activeKey["token_id"])
	assert.Equal(t, "Current API", activeKey["token_name"])
	assert.Equal(t, tokens[0].GetMaskedKey(), activeKey["key_masked"])
	assert.Equal(t, false, activeKey["deleted"])
	assert.NotEqual(t, tokens[0].Key, activeKey["key_masked"])

	response = callLogHandler(t, GetTokenUsageByKey, 3, common.RoleAdminUser, baseQuery+"&keyword=shared")[0]
	require.Equal(t, true, response["success"], response)
	items = response["data"].(map[string]any)["items"].([]any)
	require.Len(t, items, 2)
	softDeleted := items[0].(map[string]any)
	assert.EqualValues(t, 102, softDeleted["token_id"])
	assert.Equal(t, "Renamed API", softDeleted["token_name"])
	assert.Equal(t, true, softDeleted["deleted"])

	response = callLogHandler(t, GetTokenUsageByKey, 3, common.RoleAdminUser, baseQuery+"&keyword=103")[0]
	require.Equal(t, true, response["success"], response)
	items = response["data"].(map[string]any)["items"].([]any)
	require.Len(t, items, 1)
	hardDeleted := items[0].(map[string]any)
	assert.Equal(t, "Deleted snapshot", hardDeleted["token_name"])
	assert.Equal(t, true, hardDeleted["deleted"])

	response = callLogHandler(t, GetAllTokenUsage, 3, common.RoleAdminUser, baseQuery+"&token_id=101")[0]
	require.Equal(t, true, response["success"], response)
	daily := response["data"].([]any)
	require.Len(t, daily, 1)
	assert.Equal(t, float64(15), daily[0].(map[string]any)["input_tokens"])
	assert.Equal(t, float64(5), daily[0].(map[string]any)["output_tokens"])
	assert.EqualValues(t, 11, daily[0].(map[string]any)["cache_read_tokens"])
	assert.Equal(t, false, callLogHandler(t, GetAllTokenUsage, 3, common.RoleAdminUser, baseQuery+"&token_id=-1")[0]["success"])
}

func verifyAllTokenUsage(t *testing.T) {
	setting := operation_setting.GetLogSetting()
	previousRange := setting.MaxRangeDays
	setting.MaxRangeDays = 365
	t.Cleanup(func() { setting.MaxRangeDays = previousRange })

	location, err := time.LoadLocation("Asia/Kolkata")
	require.NoError(t, err)
	year, month, day := time.Now().In(location).Date()
	today := time.Date(year, month, day, 0, 0, 0, 0, location)
	for i, log := range []model.Log{
		{UserId: 10, Type: model.LogTypeConsume, CreatedAt: today.Add(-time.Second).Unix(), PromptTokens: 11, CompletionTokens: 3},
		{UserId: 10, Type: model.LogTypeConsume, CreatedAt: today.Unix(), PromptTokens: 1_600_000_000, CompletionTokens: 5},
		{UserId: 10, Type: model.LogTypeConsume, CreatedAt: today.Unix(), PromptTokens: 1_600_000_000, CompletionTokens: 7},
		{UserId: 10, Type: model.LogTypeError, CreatedAt: today.Unix(), PromptTokens: 800},
		{UserId: 11, Type: model.LogTypeConsume, CreatedAt: today.Unix(), PromptTokens: 900, CompletionTokens: 9},
		{UserId: 10, Type: model.LogTypeConsume, CreatedAt: today.AddDate(0, 0, 1).Unix(), PromptTokens: 600},
		{UserId: 10, Type: model.LogTypeConsume, CreatedAt: today.AddDate(0, 0, -3).Add(-time.Second).Unix(), PromptTokens: 500},
		{UserId: 10, Type: model.LogTypeConsume, CreatedAt: today.AddDate(0, 0, -365).Unix(), PromptTokens: 53, CompletionTokens: 17},
		{UserId: 10, Type: model.LogTypeConsume, CreatedAt: today.AddDate(0, 0, -365).Add(-time.Second).Unix(), PromptTokens: 71, CompletionTokens: 19},
	} {
		log.RequestId = fmt.Sprintf("usage-%d", i)
		require.NoError(t, model.LOG_DB.Create(&log).Error)
	}
	for _, days := range []int{1, 4, 365} {
		response := callLogHandler(t, GetAllTokenUsage, 10, common.RoleAdminUser, fmt.Sprintf("days=%d&timezone=Asia%%2FKolkata", days))[0]
		require.Equal(t, true, response["success"], response)
		rows := response["data"].([]any)
		require.Len(t, rows, days)
		assert.Equal(t, map[string]any{"date": today.Format(time.DateOnly), "input_tokens": float64(3_200_000_900), "output_tokens": float64(21), "cache_read_tokens": float64(0)}, rows[days-1])
		if days == 4 {
			assert.Equal(t, map[string]any{"date": today.AddDate(0, 0, -1).Format(time.DateOnly), "input_tokens": float64(11), "output_tokens": float64(3), "cache_read_tokens": float64(0)}, rows[2])
			assert.Equal(t, map[string]any{"date": today.AddDate(0, 0, -3).Format(time.DateOnly), "input_tokens": float64(0), "output_tokens": float64(0), "cache_read_tokens": float64(0)}, rows[0])
		}
	}

	startDate := today.AddDate(0, 0, -2).Format(time.DateOnly)
	endDate := today.AddDate(0, 0, -1).Format(time.DateOnly)
	query := fmt.Sprintf("start_date=%s&end_date=%s&timezone=Asia%%2FKolkata", startDate, endDate)
	response := callLogHandler(t, GetAllTokenUsage, 10, common.RoleAdminUser, query)[0]
	require.Equal(t, true, response["success"], response)
	assert.Equal(t, []any{
		map[string]any{"date": startDate, "input_tokens": float64(0), "output_tokens": float64(0), "cache_read_tokens": float64(0)},
		map[string]any{"date": endDate, "input_tokens": float64(11), "output_tokens": float64(3), "cache_read_tokens": float64(0)},
	}, response["data"])

	for _, tc := range []struct {
		maxDays, startDaysAgo int
	}{
		{365, 365},
		{400, 366},
	} {
		setting.MaxRangeDays = tc.maxDays
		startDate := today.AddDate(0, 0, -tc.startDaysAgo).Format(time.DateOnly)
		endDate := today.Format(time.DateOnly)
		query := fmt.Sprintf("start_date=%s&end_date=%s&timezone=Asia%%2FKolkata", startDate, endDate)
		response := callLogHandler(t, GetAllTokenUsage, 10, common.RoleAdminUser, query)[0]
		require.Equal(t, true, response["success"], response)
		rows := response["data"].([]any)
		require.Len(t, rows, tc.startDaysAgo+1)
		assert.Equal(t, map[string]any{"date": today.AddDate(0, 0, -365).Format(time.DateOnly), "input_tokens": float64(53), "output_tokens": float64(17), "cache_read_tokens": float64(0)}, rows[tc.startDaysAgo-365])
		if tc.startDaysAgo > 365 {
			assert.Equal(t, map[string]any{"date": startDate, "input_tokens": float64(71), "output_tokens": float64(19), "cache_read_tokens": float64(0)}, rows[0])
		}
		assert.Equal(t, map[string]any{"date": endDate, "input_tokens": float64(3_200_000_900), "output_tokens": float64(21), "cache_read_tokens": float64(0)}, rows[len(rows)-1])
	}
}

func TestTokenUsageTimeRange(t *testing.T) {
	setting := operation_setting.GetLogSetting()
	previousRange := setting.MaxRangeDays
	setting.MaxRangeDays = 7
	t.Cleanup(func() { setting.MaxRangeDays = previousRange })
	for _, query := range []string{
		"days=0",
		"days=8",
		"days=2&timezone=Local",
		"days=2&timezone=Invalid/Zone",
		"days=3&start_date=2024-12-01",
		"start_date=2024-02-30&end_date=2024-03-01",
		"start_date=2024-12-02&end_date=2024-12-01",
		"start_date=2024-12-01&end_date=2024-12-09",
		"start_date=9999-12-01&end_date=9999-12-01",
	} {
		response := callLogHandler(t, GetAllTokenUsage, 10, common.RoleAdminUser, query)[0]
		assert.Equal(t, false, response["success"], query)
	}
}

func TestTokenUsageDayStartAcrossMidnightTransitions(t *testing.T) {
	for _, tc := range []struct{ zone, date, start string }{
		{"America/Santiago", "2025-09-07", "2025-09-07T04:00:00Z"}, // skips midnight
		{"America/Havana", "2025-11-02", "2025-11-02T04:00:00Z"},   // repeats midnight
	} {
		t.Run(tc.zone, func(t *testing.T) {
			location, err := time.LoadLocation(tc.zone)
			require.NoError(t, err)
			date, err := time.Parse(time.DateOnly, tc.date)
			require.NoError(t, err)
			assert.Equal(t, tc.start, tokenUsageDayStart(date, location).UTC().Format(time.RFC3339))
		})
	}
}

func TestLogExportRules(t *testing.T) {
	gin.SetMode(gin.TestMode)
	db, _ := newAuditTestDatabase(t, "sqlite", "")
	useLogExportDatabases(t, db, db, common.DatabaseTypeSQLite, common.DatabaseTypeSQLite)
	require.NoError(t, db.AutoMigrate(&model.Channel{}, &model.Log{}, &model.QuotaData{}))
	now := time.Now().Unix()
	seedExportLogs(t, db, db, now)
	logSetting := operation_setting.GetLogSetting()
	previousSetting := *logSetting
	t.Cleanup(func() { *logSetting = previousSetting })
	recent := fmt.Sprintf("start_timestamp=%d&end_timestamp=%d", now-2*24*3600, now)
	tooLong := fmt.Sprintf("start_timestamp=%d&end_timestamp=%d", now-366*24*3600, now)

	t.Run("time range", func(t *testing.T) {
		rejected := callLogHandler(t, ExportAllLogs, 3, common.RoleAdminUser, tooLong)
		require.Len(t, rejected, 1)
		assert.Equal(t, false, rejected[0]["success"])
		assert.Equal(t, "The time range cannot exceed {{days}} days", rejected[0]["message_key"])
		assert.Equal(t, map[string]any{"days": float64(365)}, rejected[0]["message_params"])

		assert.Equal(t, false, callLogHandler(t, GetUserLogs, 1, common.RoleCommonUser, tooLong)[0]["success"])
		assert.Equal(t, false, callLogHandler(t, GetLogsSelfStat, 1, common.RoleCommonUser, tooLong)[0]["success"])
		assert.Equal(t, true, callLogHandler(t, GetUserLogs, 3, common.RoleAdminUser, tooLong)[0]["success"], "administrators search their own logs without a limit")

		// The dashboard follows the same range instead of its old one-month limit.
		fortyDays := fmt.Sprintf("start_timestamp=%d&end_timestamp=%d", now-40*24*3600, now)
		for _, handler := range []gin.HandlerFunc{GetUserQuotaDates, GetUserFlowQuotaDates} {
			assert.Equal(t, "The time range cannot exceed {{days}} days", callLogHandler(t, handler, 1, common.RoleCommonUser, tooLong)[0]["message_key"])
			assert.Equal(t, true, callLogHandler(t, handler, 1, common.RoleCommonUser, fortyDays)[0]["success"])
		}

		// Without a start, a user's search reaches back the whole range.
		listed := callLogHandler(t, GetUserLogs, 1, common.RoleCommonUser, "")[0]
		assert.Equal(t, true, listed["success"])
		assert.EqualValues(t, 2, listed["data"].(map[string]any)["total"])

		logSetting.MaxRangeDays = 400
		assert.Equal(t, true, callLogHandler(t, GetUserLogs, 1, common.RoleCommonUser, tooLong)[0]["success"])
		logSetting.MaxRangeDays = previousSetting.MaxRangeDays
	})

	t.Run("user export switch", func(t *testing.T) {
		logSetting.UserExportEnabled = false
		t.Cleanup(func() { logSetting.UserExportEnabled = previousSetting.UserExportEnabled })
		disabled := callLogHandler(t, ExportUserLogs, 1, common.RoleCommonUser, recent)
		require.Len(t, disabled, 1)
		assert.Equal(t, "Log export is disabled", disabled[0]["message_key"])
		assert.Equal(t, true, callLogHandler(t, ExportUserLogs, 3, common.RoleAdminUser, recent)[0]["success"], "administrators export their own logs even when users cannot")
	})

	t.Run("one export per user", func(t *testing.T) {
		release, ok, err := service.AcquireLogExportLock(1)
		require.NoError(t, err)
		require.True(t, ok)
		busy := callLogHandler(t, ExportUserLogs, 1, common.RoleCommonUser, recent)
		require.Len(t, busy, 1)
		assert.Equal(t, "Another log export is running. Try again after it finishes.", busy[0]["message_key"])
		other := callLogHandler(t, ExportUserLogs, 2, common.RoleCommonUser, recent)
		assert.Equal(t, true, other[len(other)-1]["success"], "other users are not blocked")
		release()
		assert.Len(t, callLogHandler(t, ExportUserLogs, 1, common.RoleCommonUser, recent), 3)
	})
}

func TestAcquireLogExportLock(t *testing.T) {
	for _, useRedis := range []bool{false, true} {
		t.Run(fmt.Sprintf("redis=%v", useRedis), func(t *testing.T) {
			previousRedis, previousClient := common.RedisEnabled, common.RDB
			common.RedisEnabled = useRedis
			if useRedis {
				server := miniredis.RunT(t)
				common.RDB = redis.NewClient(&redis.Options{Addr: server.Addr()})
				require.NoError(t, common.RDB.Ping(context.Background()).Err())
			}
			t.Cleanup(func() { common.RedisEnabled, common.RDB = previousRedis, previousClient })

			release, ok, err := service.AcquireLogExportLock(1)
			require.NoError(t, err)
			require.True(t, ok)
			_, ok, err = service.AcquireLogExportLock(1)
			require.NoError(t, err)
			assert.False(t, ok, "a second export of the same user must wait")
			releaseOther, ok, err := service.AcquireLogExportLock(2)
			require.NoError(t, err)
			assert.True(t, ok)
			releaseOther()
			release()
			releaseAgain, ok, err := service.AcquireLogExportLock(1)
			require.NoError(t, err)
			assert.True(t, ok, "a finished export frees the user")
			releaseAgain()
		})
	}
}
