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
	const secondsPerDay = 24 * 60 * 60
	const queryBatchDays = 366

	timezone := c.DefaultQuery("timezone", "UTC")
	location, err := time.LoadLocation(timezone)
	if err != nil || timezone == "Local" {
		common.ApiErrorT(c, "Invalid time zone")
		return
	}

	now := time.Now()
	year, month, day := now.In(location).Date()
	today := time.Date(year, month, day, 0, 0, 0, 0, time.UTC)
	startDate, hasStartDate := c.GetQuery("start_date")
	endDate, hasEndDate := c.GetQuery("end_date")
	var start, end time.Time
	var days, spanDays int
	if hasStartDate || hasEndDate {
		var startErr, endErr error
		start, startErr = time.Parse(time.DateOnly, startDate)
		end, endErr = time.Parse(time.DateOnly, endDate)
		if startErr != nil || endErr != nil || start.Year() < 1 || start.After(end) || end.After(today) {
			common.ApiErrorT(c, "Invalid time range")
			return
		}
		// The range limit measures the distance between the dates. Both dates get a bucket.
		spanDays = int((end.Unix() - start.Unix()) / secondsPerDay)
		days = spanDays + 1
	} else {
		days, err = strconv.Atoi(c.Query("days"))
		availableDays := (today.Unix()-time.Time{}.Unix())/secondsPerDay + 1
		if err != nil || days < 1 || int64(days) > availableDays {
			common.ApiErrorT(c, "Invalid time range")
			return
		}
		end = today
		spanDays = days
	}
	maxDays := max(1, operation_setting.GetLogSetting().MaxRangeDays)
	if spanDays > maxDays {
		common.ApiErrorT(c, "The time range cannot exceed {{days}} days", map[string]any{"days": maxDays})
		return
	}
	start = end.AddDate(0, 0, 1-days)
	endTimestamp := min(now.Unix(), tokenUsageDayStart(end.AddDate(0, 0, 1), location).Unix()-1)

	type dailyUsage struct {
		Date         string `json:"date"`
		InputTokens  int64  `json:"input_tokens"`
		OutputTokens int64  `json:"output_tokens"`
	}
	result := make([]dailyUsage, days)
	starts := make([]int64, days)
	for i := range days {
		date := start.AddDate(0, 0, i)
		result[i].Date = date.Format(time.DateOnly)
		starts[i] = tokenUsageDayStart(date, location).Unix()
	}
	// Each query uses one CASE branch per date. Bound its size for longer ranges.
	for offset := 0; offset < days; offset += queryBatchDays {
		next := min(offset+queryBatchDays, days)
		batchEnd := endTimestamp
		if next < days {
			batchEnd = min(batchEnd, starts[next]-1)
		}
		rows, err := model.GetUserTokenUsage(c.Request.Context(), c.GetInt("id"), starts[offset:next], batchEnd)
		if err != nil {
			common.ApiError(c, err)
			return
		}
		for _, row := range rows {
			bucket := &result[offset+row.DayIndex]
			bucket.InputTokens = row.InputTokens
			bucket.OutputTokens = row.OutputTokens
		}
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
