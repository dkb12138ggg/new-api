package controller

import (
	"strconv"
	"time"
	_ "time/tzdata"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/setting/operation_setting"

	"github.com/gin-gonic/gin"
)

func GetUserTokenUsage(c *gin.Context) {
	days, err := strconv.Atoi(c.Query("days"))
	if err != nil || days < 1 {
		common.ApiErrorT(c, "Invalid time range")
		return
	}
	maxDays := min(90, max(1, operation_setting.GetLogSetting().MaxRangeDays))
	if days > maxDays {
		common.ApiErrorT(c, "The time range cannot exceed {{days}} days", map[string]any{"days": maxDays})
		return
	}
	timezone := c.DefaultQuery("timezone", "UTC")
	location, err := time.LoadLocation(timezone)
	if err != nil || timezone == "Local" {
		common.ApiErrorT(c, "Invalid time zone")
		return
	}

	now := time.Now()
	year, month, day := now.In(location).Date()
	today := time.Date(year, month, day, 0, 0, 0, 0, time.UTC)
	type dailyUsage struct {
		Date         string `json:"date"`
		InputTokens  int64  `json:"input_tokens"`
		OutputTokens int64  `json:"output_tokens"`
	}
	result := make([]dailyUsage, days)
	starts := make([]int64, days)
	for i := range days {
		date := today.AddDate(0, 0, i+1-days)
		result[i].Date = date.Format(time.DateOnly)
		starts[i] = tokenUsageDayStart(date, location).Unix()
	}
	rows, err := model.GetUserTokenUsage(c.Request.Context(), c.GetInt("id"), starts, now.Unix())
	if err != nil {
		common.ApiError(c, err)
		return
	}
	for _, row := range rows {
		result[row.DayIndex].InputTokens = row.InputTokens
		result[row.DayIndex].OutputTokens = row.OutputTokens
	}
	common.ApiSuccess(c, result)
}

// tokenUsageDayStart finds the first instant of a calendar date, including
// when a zone skips or repeats midnight. date carries the calendar fields in UTC.
func tokenUsageDayStart(date time.Time, location *time.Location) time.Time {
	for cursor := date.Add(-24 * time.Hour).In(location); ; {
		_, offset := cursor.Zone()
		midnight := date.Add(-time.Duration(offset) * time.Second)
		if midnight.Before(cursor) {
			return cursor
		}
		_, next := cursor.ZoneBounds()
		if next.IsZero() || midnight.Before(next) {
			return midnight
		}
		cursor = next
	}
}
