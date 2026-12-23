package expiremarker

import (
	"log"
	"strconv"
	"strings"
	"time"
)

const (
	TTLMarker = "+"
)

// ToStorage returns the TTL with its marker, or the time in unix seconds
func ToStorage(marker ExpireMarker) string {
	if marker.Time == nil && marker.TTL == nil {
		log.Panic("BUG: time and ttl cannot be nil")
	}

	if marker.TTL != nil {
		return TTLMarker + strconv.FormatUint(*marker.TTL, 10)
	}
	return strconv.FormatInt(marker.Time.Unix(), 10)
}

func FromStorage(rawValue string, fetchWriteTimestampByVersion func() (*time.Time, error)) (*time.Time, error) {
	if secondsRaw, ok := strings.CutPrefix(rawValue, TTLMarker); ok {
		seconds, err := strconv.ParseUint(secondsRaw, 10, 64)
		if err != nil {
			log.Panicf("BUG: ttl numeric value is invalid: %v", err)
		}

		serverTimestamp, err := fetchWriteTimestampByVersion()
		if err != nil {
			return nil, err
		}
		// in whole seconds, as compaction stores the result as a time
		return new(time.Unix(serverTimestamp.Unix()+int64(seconds), 0).UTC()), nil
	}
	return new(ResolveTime(rawValue)), nil
}

func IsExpired(markerRaw string, fetchWriteTimestampByVersion func() (*time.Time, error), currentTime time.Time) (*time.Time, bool, error) {
	value, err := FromStorage(markerRaw, fetchWriteTimestampByVersion)
	if err != nil {
		return nil, false, err
	}
	return value, currentTime.After(*value), nil
}

// ResolveTime returns the stored unix seconds in UTC, as an expire marker time must be given in UTC
func ResolveTime(value string) time.Time {
	seconds, err := strconv.ParseInt(value, 10, 64)
	if err != nil {
		log.Panicf("BUG: numeric value is invalid: %v", err)
	}
	return time.Unix(seconds, 0).UTC()
}
