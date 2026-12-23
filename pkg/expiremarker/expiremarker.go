package expiremarker

import (
	"time"
)

// ExpireMarker needs either Time or TTL, specifying both is not valid
type ExpireMarker struct {
	Time *time.Time // expires at this time, with a precision of seconds: any fraction is dropped
	TTL  *uint64    // expires after N seconds
}
