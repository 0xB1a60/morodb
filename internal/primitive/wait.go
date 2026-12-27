package primitive

import (
	"context"
	"time"
)

// WaitOr reports whether it waited for all of d, and not until ctx was done
func WaitOr(ctx context.Context, d time.Duration) bool {
	select {
	case <-time.After(d):
		return true
	case <-ctx.Done():
		return false
	}
}
