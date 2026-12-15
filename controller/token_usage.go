package controller

import (
	"strconv"
	"strings"
	"time"
	_ "time/tzdata"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/setting/operation_setting"

	"github.com/gin-gonic/gin"
)

type tokenUsageRange struct {
	Location       *time.Location
	Days           int
	DayStarts      []int64
	StartTimestamp int64
	EndTimestamp   int64
}

func GetAllTokenUsage(c *gin.Context) {
	rangeInfo, ok := parseTokenUsageRange(c)
	if !ok {
		return
	}
	tokenID, valid := tokenUsageIDFilter(c)
	if !valid {
		return
	}

	type dailyUsage struct {
		Date            string `json:"date"`
		InputTokens     int64  `json:"input_tokens"`
		OutputTokens    int64  `json:"output_tokens"`
		CacheReadTokens int64  `json:"cache_read_tokens"`
	}
	result := make([]dailyUsage, rangeInfo.Days)
	for i := range rangeInfo.Days {
		date := time.Unix(rangeInfo.DayStarts[i], 0).In(rangeInfo.Location)
		result[i].Date = date.Format(time.DateOnly)
	}

	const queryBatchDays = 366
	for offset := 0; offset < rangeInfo.Days; offset += queryBatchDays {
		next := min(offset+queryBatchDays, rangeInfo.Days)
		batchEnd := rangeInfo.EndTimestamp
		if next < rangeInfo.Days {
			batchEnd = min(batchEnd, rangeInfo.DayStarts[next]-1)
		}
		rows, err := model.GetTokenUsageByDay(c.Request.Context(), rangeInfo.DayStarts[offset:next], batchEnd, tokenID)
		if err != nil {
			common.ApiError(c, err)
			return
		}
		for _, row := range rows {
			bucket := &result[offset+row.DayIndex]
			bucket.InputTokens = row.InputTokens
			bucket.OutputTokens = row.OutputTokens
			bucket.CacheReadTokens = row.CacheReadTokens
		}
	}
	common.ApiSuccess(c, result)
}

func GetTokenUsageByKey(c *gin.Context) {
	rangeInfo, ok := parseTokenUsageRange(c)
	if !ok {
		return
	}
	pageInfo := common.GetPageQuery(c)
	if pageInfo.Page < 1 || pageInfo.PageSize < 1 || pageInfo.Page-1 > int(^uint(0)>>1)/pageInfo.PageSize {
		common.ApiErrorT(c, "Invalid page")
		return
	}

	filter := model.TokenUsageByKeyFilter{
		StartTimestamp: rangeInfo.StartTimestamp,
		EndTimestamp:   rangeInfo.EndTimestamp,
		SortBy:         c.DefaultQuery("sort_by", "total_tokens"),
		SortOrder:      c.DefaultQuery("sort_order", "desc"),
		Offset:         pageInfo.GetStartIdx(),
		Limit:          pageInfo.GetPageSize(),
		Username:       c.Query("username"),
	}
	keyword := strings.TrimSpace(c.Query("keyword"))
	if tokenID, err := strconv.Atoi(keyword); err == nil {
		if tokenID < 0 {
			common.ApiErrorT(c, "Invalid token ID")
			return
		}
		filter.TokenID = &tokenID
	} else if len(keyword) > 3 && keyword[:3] == "sk-" {
		filter.ExactKey = keyword
	} else {
		filter.Keyword = keyword
	}

	items, total, err := model.GetTokenUsageByKey(c.Request.Context(), filter)
	if err != nil {
		common.ApiError(c, err)
		return
	}
	pageInfo.SetTotal(int(total))
	pageInfo.SetItems(items)
	common.ApiSuccess(c, pageInfo)
}

func tokenUsageIDFilter(c *gin.Context) (*int, bool) {
	value, present := c.GetQuery("token_id")
	if !present {
		return nil, true
	}
	tokenID, err := strconv.Atoi(value)
	if err != nil || tokenID < 0 {
		common.ApiErrorT(c, "Invalid token ID")
		return nil, false
	}
	return &tokenID, true
}

func parseTokenUsageRange(c *gin.Context) (*tokenUsageRange, bool) {
	const secondsPerDay = 24 * 60 * 60

	timezone := c.DefaultQuery("timezone", "UTC")
	location, err := time.LoadLocation(timezone)
	if err != nil || timezone == "Local" {
		common.ApiErrorT(c, "Invalid time zone")
		return nil, false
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
			return nil, false
		}
		spanDays = int((end.Unix() - start.Unix()) / secondsPerDay)
		days = spanDays + 1
	} else {
		days, err = strconv.Atoi(c.Query("days"))
		availableDays := (today.Unix()-time.Time{}.Unix())/secondsPerDay + 1
		if err != nil || days < 1 || int64(days) > availableDays {
			common.ApiErrorT(c, "Invalid time range")
			return nil, false
		}
		end = today
		spanDays = days
	}
	maxDays := max(1, operation_setting.GetLogSetting().MaxRangeDays)
	if spanDays > maxDays {
		common.ApiErrorT(c, "The time range cannot exceed {{days}} days", map[string]any{"days": maxDays})
		return nil, false
	}
	start = end.AddDate(0, 0, 1-days)
	dayStarts := make([]int64, days)
	for i := range days {
		date := start.AddDate(0, 0, i)
		dayStarts[i] = tokenUsageDayStart(date, location).Unix()
	}
	endTimestamp := min(now.Unix(), tokenUsageDayStart(end.AddDate(0, 0, 1), location).Unix()-1)
	return &tokenUsageRange{
		Location:       location,
		Days:           days,
		DayStarts:      dayStarts,
		StartTimestamp: dayStarts[0],
		EndTimestamp:   endTimestamp,
	}, true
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
