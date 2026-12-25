package grpc

import (
	"context"
	"errors"
	"log/slog"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/0xB1a60/morodb/pkg/morodb"
)

func unaryInterceptor(ctx context.Context, req any, info *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (any, error) {
	res, err := handler(ctx, req)
	if err != nil {
		return nil, toStatusErr(ctx, info.FullMethod, err)
	}
	return res, nil
}

func streamInterceptor(srv any, ss grpc.ServerStream, info *grpc.StreamServerInfo, handler grpc.StreamHandler) error {
	if err := handler(srv, ss); err != nil {
		return toStatusErr(ss.Context(), info.FullMethod, err)
	}
	return nil
}

func toStatusErr(ctx context.Context, method string, err error) error {
	// already a status, e.g. from the handler or from sending to a stream
	if _, ok := status.FromError(err); ok {
		return err
	}

	if errors.Is(err, morodb.ErrClosed) {
		return status.Error(codes.Unavailable, err.Error())
	}

	if errors.Is(err, morodb.ErrSnapshotTooOld) {
		return status.Error(codes.OutOfRange, err.Error())
	}

	if dbErr, ok := errors.AsType[*morodb.Error](err); ok {
		switch {
		case dbErr.IsUser():
			return status.Error(codes.InvalidArgument, dbErr.Error())
		case dbErr.IsPreconditionFailed():
			return status.Error(codes.FailedPrecondition, dbErr.Error())
		case dbErr.IsRetriesExhausted():
			return status.Error(codes.Unavailable, dbErr.Error())
		}
	}

	// the client is gone or its deadline has passed
	if ctx.Err() != nil {
		return status.FromContextError(ctx.Err()).Err()
	}

	slog.ErrorContext(ctx, "Internal error in grpc method",
		"method", method,
		"err", err)
	return status.Error(codes.Internal, err.Error())
}
