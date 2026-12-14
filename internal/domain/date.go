package domain

import (
	"fmt"
	"strings"
	"time"
)

// MaxDateRangeYears bounds query intervals while comfortably supporting >= 10 years of history (K41).
const MaxDateRangeYears = 50

// ParseISODate strictly validates an ISO-8601 calendar date YYYY-MM-DD (rejecting 2025-02-31, 2025-2-1, etc.).
func ParseISODate(raw string) (time.Time, error) {
	s := strings.TrimSpace(raw)
	if len(s) != 10 || s[4] != '-' || s[7] != '-' {
		return time.Time{}, ValidationError("INVALID_DATE", "date must be a valid ISO-8601 calendar date YYYY-MM-DD")
	}
	for i := 0; i < 10; i++ {
		if i == 4 || i == 7 {
			continue
		}
		if s[i] < '0' || s[i] > '9' {
			return time.Time{}, ValidationError("INVALID_DATE", "date must be a valid ISO-8601 calendar date YYYY-MM-DD")
		}
	}
	t, err := time.Parse("2006-01-02", s)
	if err != nil || t.Format("2006-01-02") != s {
		return time.Time{}, ValidationError("INVALID_DATE", "date is not a valid calendar date")
	}
	return t, nil
}

// ValidateDateRange strictly validates [from, to] calendar dates, from <= to, and max interval span.
func ValidateDateRange(fromStr, toStr string) (time.Time, time.Time, error) {
	from, err := ParseISODate(fromStr)
	if err != nil {
		return time.Time{}, time.Time{}, ValidationError("INVALID_DATE", "from must be a valid YYYY-MM-DD calendar date")
	}
	to, err := ParseISODate(toStr)
	if err != nil {
		return time.Time{}, time.Time{}, ValidationError("INVALID_DATE", "to must be a valid YYYY-MM-DD calendar date")
	}
	if from.After(to) {
		return time.Time{}, time.Time{}, ValidationError("INVALID_DATE_RANGE", "from date must not be after to date")
	}
	maxEnd := from.AddDate(MaxDateRangeYears, 0, 1)
	if to.After(maxEnd) {
		return time.Time{}, time.Time{}, ValidationError("DATE_RANGE_TOO_LARGE",
			fmt.Sprintf("date range exceeds maximum supported span of %d years", MaxDateRangeYears))
	}
	return from, to, nil
}

// TodayInTimezone returns YYYY-MM-DD for now in tzName (falling back to UTC if tzName is invalid).
func TodayInTimezone(now time.Time, tzName string) string {
	loc, err := time.LoadLocation(tzName)
	if err != nil || loc == nil {
		loc = time.UTC
	}
	return now.In(loc).Format("2006-01-02")
}
