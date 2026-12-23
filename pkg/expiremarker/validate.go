package expiremarker

import (
	"fmt"
	"time"
)

// maxTime is the latest expire time, clients receive it as a time (JSON, protobuf timestamp),
// which cannot represent a later year
var maxTime = time.Date(9999, 12, 31, 23, 59, 59, 0, time.UTC)

func Validate(marker ExpireMarker) error {
	if marker.TTL == nil && marker.Time == nil {
		return fmt.Errorf("time or ttl is required when specifying expire marker")
	}

	if marker.TTL != nil && marker.Time != nil {
		return fmt.Errorf("either time or ttl must be specified when specifying expire marker, not both")
	}

	// ttl
	if marker.TTL != nil {
		if *marker.TTL == 0 {
			return fmt.Errorf("ttl must be bigger than 0")
		}

		// compared in seconds, so a ttl that cannot be represented as a duration does not overflow
		maxTTL := maxTime.Unix() - time.Now().Unix()
		if *marker.TTL > uint64(maxTTL) {
			return fmt.Errorf("ttl must not expire after %s, max: %d got: %d", maxTime.Format(time.RFC3339), maxTTL, *marker.TTL)
		}
		return nil
	}

	// time
	if marker.Time.IsZero() {
		return fmt.Errorf("time must not be 0")
	}

	_, offset := marker.Time.Zone()
	if marker.Time.Location() != time.UTC && offset != 0 {
		return fmt.Errorf("time must be in UTC")
	}

	if marker.Time.After(maxTime) {
		return fmt.Errorf("time must not be after %s", maxTime.Format(time.RFC3339))
	}
	return nil
}
