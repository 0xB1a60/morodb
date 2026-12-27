package primitive

import (
	"context"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"
)

func TestWaitOr(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		timeout  time.Duration
		want     bool
		wantWait time.Duration
	}{
		{name: "waits for all of the duration", timeout: 2 * time.Minute, want: true, wantWait: time.Minute},
		{name: "stops when the context is done", timeout: 30 * time.Second, want: false, wantWait: 30 * time.Second},
		{name: "context already done", timeout: 0, want: false, wantWait: 0},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx, cancelFunc := context.WithTimeout(t.Context(), tt.timeout)
				defer cancelFunc()

				start := time.Now()
				require.Equal(t, tt.want, WaitOr(ctx, time.Minute))
				require.Equal(t, tt.wantWait, time.Since(start))
			})
		})
	}
}
