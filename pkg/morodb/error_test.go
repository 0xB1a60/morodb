package morodb

import (
	"errors"
	"fmt"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestError_Error(t *testing.T) {
	t.Parallel()

	e := Error{Kind: KindUser, Err: fmt.Errorf("something broke")}

	require.Equal(t, "something broke", e.Error())
}

func TestError_Unwrap(t *testing.T) {
	t.Parallel()

	inner := fmt.Errorf("inner")
	e := Error{Kind: KindUser, Err: inner}

	require.Equal(t, inner, e.Unwrap())
	require.Same(t, inner, errors.Unwrap(e))
}

func TestError_ErrorsIsThroughWrap(t *testing.T) {
	t.Parallel()

	sentinel := fmt.Errorf("sentinel")
	var err error = &Error{Kind: KindUser, Err: fmt.Errorf("ctx: %w", sentinel)}

	require.ErrorIs(t, err, sentinel)
}

func TestError_ErrorsAs(t *testing.T) {
	t.Parallel()

	var err error = &Error{Kind: KindRetriesExhausted, Err: fmt.Errorf("x")}
	wrapped := fmt.Errorf("outer: %w", err)

	got, ok := errors.AsType[*Error](wrapped)
	require.True(t, ok)
	require.Equal(t, KindRetriesExhausted, got.Kind)
}

func TestError_IsUser(t *testing.T) {
	t.Parallel()

	require.True(t, Error{Kind: KindUser}.IsUser())
	require.False(t, Error{Kind: KindRetriesExhausted}.IsUser())
}

func TestError_IsRetriesExhausted(t *testing.T) {
	t.Parallel()

	require.True(t, Error{Kind: KindRetriesExhausted}.IsRetriesExhausted())
	require.False(t, Error{Kind: KindUser}.IsRetriesExhausted())
}

func TestError_KindsAreMutuallyExclusive(t *testing.T) {
	t.Parallel()

	for _, kind := range []ErrKind{KindUser, KindRetriesExhausted, KindPreconditionFailed} {
		e := Error{Kind: kind}
		require.Equal(t, kind == KindUser, e.IsUser())
		require.Equal(t, kind == KindRetriesExhausted, e.IsRetriesExhausted())
		require.Equal(t, kind == KindPreconditionFailed, e.IsPreconditionFailed())
	}
}

func TestError_ZeroKindIsUser(t *testing.T) {
	t.Parallel()

	require.Equal(t, KindUser, ErrKind(0))
	require.True(t, Error{}.IsUser())
}

func TestErrClosed_Message(t *testing.T) {
	t.Parallel()

	require.EqualError(t, ErrClosed, "closed")
}
