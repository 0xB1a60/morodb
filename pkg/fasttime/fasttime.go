// Package fasttime provides a fast, low-overhead alternative to
// time.Now().UnixMilli() for callers that need the current Unix time
// in milliseconds at very high call rates.
package fasttime

import (
	"sync/atomic"
	"time"
)

var currentMs atomic.Int64

func init() {
	currentMs.Store(time.Now().UnixMilli())
	go func() {
		ticker := time.NewTicker(time.Millisecond)
		defer ticker.Stop()
		for range ticker.C {
			currentMs.Store(time.Now().UnixMilli())
		}
	}()
}

func Now() int64 {
	return currentMs.Load()
}
