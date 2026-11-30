package engine

import (
	"time"
	_ "time/tzdata"
)

const DefaultTimestampTimeZone = "Asia/Shanghai"

var defaultTimestampLocation = func() *time.Location {
	location, err := time.LoadLocation(DefaultTimestampTimeZone)
	if err != nil {
		panic(err)
	}
	return location
}()

func TimestampLocation(zone string) *time.Location {
	if zone != "" && zone != DefaultTimestampTimeZone {
		if location, err := time.LoadLocation(zone); err == nil {
			return location
		}
	}
	return defaultTimestampLocation
}

// LocalTimestamp interprets a database wall-clock value in Shanghai, regardless
// of the location the driver assigned while decoding its calendar components.
func LocalTimestamp(value time.Time) time.Time {
	return time.Date(value.Year(), value.Month(), value.Day(), value.Hour(), value.Minute(), value.Second(), value.Nanosecond(), defaultTimestampLocation)
}

var localTimestampLayouts = []string{
	"2006-01-02 15:04:05",
	"2006-01-02T15:04:05",
	"2006/01/02 15:04:05",
	"2006.01.02 15:04:05",
	"20060102150405",
	"2006-01-02 15:04",
	"2006-01-02T15:04",
}

func ParseLocalTimestamp(text, zone string) (string, bool) {
	location := TimestampLocation(zone)
	for _, layout := range localTimestampLayouts {
		wall, err := time.Parse(layout, text)
		if err != nil || wall.Year() < 1 {
			continue
		}
		at := time.Date(wall.Year(), wall.Month(), wall.Day(), wall.Hour(), wall.Minute(), wall.Second(), wall.Nanosecond(), location)
		if at.Format(layout) != wall.Format(layout) {
			continue // A clock transition may skip the requested local time.
		}
		at = at.UTC()
		if at.Year() >= 1 && at.Year() <= 9999 {
			return at.Format(time.RFC3339Nano), true
		}
	}
	return "", false
}
