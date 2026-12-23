package stopchctx

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestFor_CancelOnStopCh(t *testing.T) {
	t.Parallel()

	stopCh := make(chan struct{})

	ctx, cancelFunc := For(stopCh)
	defer cancelFunc()

	require.NoError(t, ctx.Err())

	close(stopCh)

	select {
	case <-ctx.Done():
		// ok
	case <-time.After(2 * time.Second):
		require.Fail(t, "context not canceled")
	}
}

func TestFor_AlreadyClosedStopCh(t *testing.T) {
	t.Parallel()

	stopCh := make(chan struct{})
	close(stopCh)

	ctx, cancelFunc := For(stopCh)
	defer cancelFunc()

	select {
	case <-ctx.Done():
		require.ErrorIs(t, ctx.Err(), context.Canceled)
	case <-time.After(2 * time.Second):
		require.Fail(t, "context not canceled for already closed channel")
	}
}

func TestFor_CancelFuncCancelsContext(t *testing.T) {
	t.Parallel()

	stopCh := make(chan struct{})

	ctx, cancelFunc := For(stopCh)
	require.NoError(t, ctx.Err())

	cancelFunc()

	select {
	case <-ctx.Done():
		require.ErrorIs(t, ctx.Err(), context.Canceled)
	case <-time.After(2 * time.Second):
		require.Fail(t, "context not canceled by cancel func")
	}
}

func TestFor_CancelFuncIsIdempotent(t *testing.T) {
	t.Parallel()

	ctx, cancelFunc := For(make(chan struct{}))

	require.NotPanics(t, func() {
		cancelFunc()
		cancelFunc()
	})
	require.Error(t, ctx.Err())
}

func TestFor_NotCanceledWhileStopChOpen(t *testing.T) {
	t.Parallel()

	ctx, cancelFunc := For(make(chan struct{}))
	defer cancelFunc()

	select {
	case <-ctx.Done():
		require.Fail(t, "context canceled although stop channel is still open")
	case <-time.After(50 * time.Millisecond):
	}
	require.NoError(t, ctx.Err())
}

func TestFor_NilStopChOnlyCancelsViaCancelFunc(t *testing.T) {
	t.Parallel()

	ctx, cancelFunc := For(nil)

	select {
	case <-ctx.Done():
		require.Fail(t, "context canceled with nil stop channel")
	case <-time.After(50 * time.Millisecond):
	}

	cancelFunc()
	<-ctx.Done()
	require.ErrorIs(t, ctx.Err(), context.Canceled)
}

func TestFor_HasNoDeadline(t *testing.T) {
	t.Parallel()

	ctx, cancelFunc := For(make(chan struct{}))
	defer cancelFunc()

	_, ok := ctx.Deadline()
	require.False(t, ok)
}
