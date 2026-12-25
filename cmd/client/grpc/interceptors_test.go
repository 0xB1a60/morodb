package grpc

import (
	"fmt"
	"testing"

	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/0xB1a60/morodb/pkg/morodb"
)

func TestToStatusErr_User(t *testing.T) {
	t.Parallel()

	userErr := func(err error) error {
		return &morodb.Error{Kind: morodb.KindUser, Err: err}
	}

	// a snapshot that is too old is a user error too, but has a code of its own
	err := toStatusErr(t.Context(), "method", userErr(fmt.Errorf("%w, version", morodb.ErrSnapshotTooOld)))
	require.Equal(t, codes.OutOfRange, status.Code(err))

	err = toStatusErr(t.Context(), "method", userErr(fmt.Errorf("other")))
	require.Equal(t, codes.InvalidArgument, status.Code(err))
}
