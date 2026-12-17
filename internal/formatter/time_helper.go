package formatter

import "time"

func unixTime(sec, nsec int64) time.Time {
	return time.Unix(sec, nsec).Local()
}
