package stopchctx

import (
	"context"
)

// For returns a context, canceled early if stopCh is closed.
func For(stopCh chan struct{}) (context.Context, context.CancelFunc) {
	ctx, cancelFunc := context.WithCancel(context.Background())

	go func() {
		select {
		case <-stopCh:
			cancelFunc()
		case <-ctx.Done():
		}
	}()
	return ctx, cancelFunc
}
