package grpc

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"time"

	"go.opentelemetry.io/contrib/instrumentation/google.golang.org/grpc/otelgrpc"
	"google.golang.org/grpc"
	"google.golang.org/grpc/health"
	"google.golang.org/grpc/health/grpc_health_v1"
	"google.golang.org/grpc/keepalive"
	"google.golang.org/grpc/reflection"

	"github.com/0xB1a60/morodb/cmd/client/grpc/morodbv1"
	"github.com/0xB1a60/morodb/cmd/client/grpc/service"
	"github.com/0xB1a60/morodb/pkg/morodb"
)

type Config struct {
	Port int
}

func Serve(ctx context.Context, cfg Config, db morodb.Database) error {
	listener, err := (&net.ListenConfig{}).Listen(ctx, "tcp", fmt.Sprintf(":%d", cfg.Port))
	if err != nil {
		return fmt.Errorf("listening: %w", err)
	}

	const maxRequestSize = 1 << 30 // 1GB, same as the HTTP API
	server := grpc.NewServer(
		grpc.MaxRecvMsgSize(maxRequestSize),
		grpc.StatsHandler(otelgrpc.NewServerHandler()),
		grpc.ChainUnaryInterceptor(unaryInterceptor),
		grpc.ChainStreamInterceptor(streamInterceptor),
		grpc.KeepaliveParams(keepalive.ServerParameters{
			Time: time.Minute,
		}),
		grpc.KeepaliveEnforcementPolicy(keepalive.EnforcementPolicy{
			MinTime:             10 * time.Second,
			PermitWithoutStream: true,
		}),
	)

	morodbv1.RegisterMoroDBServer(server, service.New(ctx, db))

	healthServer := health.NewServer()
	healthServer.SetServingStatus(morodbv1.MoroDB_ServiceDesc.ServiceName, grpc_health_v1.HealthCheckResponse_SERVING)
	grpc_health_v1.RegisterHealthServer(server, healthServer)

	reflection.Register(server)

	stopped := make(chan struct{})
	cancelStop := context.AfterFunc(ctx, func() {
		defer close(stopped)

		healthServer.Shutdown()

		const gracefulTimeout = 15 * time.Second
		forceStop := time.AfterFunc(gracefulTimeout, server.Stop)
		defer forceStop.Stop()

		server.GracefulStop()
	})

	slog.InfoContext(ctx, "grpc server started",
		"address", listener.Addr().String())

	err = server.Serve(listener)
	if !cancelStop() {
		// shutdown is in progress, wait for the running requests
		<-stopped
	}

	if err != nil && !errors.Is(err, grpc.ErrServerStopped) {
		return fmt.Errorf("serving: %w", err)
	}
	return nil
}
