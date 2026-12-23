package service

import (
	"context"
	"time"

	"github.com/samber/lo"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/0xB1a60/morodb/cmd/client/grpc/morodbv1"
	"github.com/0xB1a60/morodb/pkg/jqf"
	"github.com/0xB1a60/morodb/pkg/morodb"
	"github.com/0xB1a60/morodb/pkg/morodb/types"
)

type Service struct {
	morodbv1.UnimplementedMoroDBServer

	db morodb.Database

	// closed on shutdown, used to end the streams that otherwise never do
	shutdownCh <-chan struct{}
}

func New(serverCtx context.Context, db morodb.Database) *Service {
	return &Service{
		db:         db,
		shutdownCh: serverCtx.Done(),
	}
}

func toKVGets(keys []*morodbv1.Key) []types.KVGet {
	return lo.Map(keys, func(item *morodbv1.Key, _ int) types.KVGet {
		return types.KVGet{
			Keyspace: item.GetKeyspace(),
			Key:      item.GetKey(),
		}
	})
}

func toTimestamp(t *time.Time) *timestamppb.Timestamp {
	if t == nil {
		return nil
	}
	return timestamppb.New(*t)
}

func parseFilter(raw string) (*jqf.Filter, error) {
	filter, err := jqf.Parse(raw)
	if err != nil {
		return nil, status.Errorf(codes.InvalidArgument, "invalid filter: %v", err)
	}
	return filter, nil
}
