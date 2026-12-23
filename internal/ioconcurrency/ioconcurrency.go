package ioconcurrency

import (
	"runtime"
)

var (
	Max = min(16*runtime.NumCPU(), 256)

	// 16x CPU cores, capped at 256
	limiterCh = make(chan struct{}, Max)
)

func Limit() func() {
	limiterCh <- struct{}{}
	return release
}

func release() {
	<-limiterCh
}
