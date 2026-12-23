package main

import (
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/testcontainers/testcontainers-go"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/health/grpc_health_v1"
	"google.golang.org/grpc/reflection/grpc_reflection_v1"
	"google.golang.org/protobuf/proto"

	"github.com/0xB1a60/morodb/cmd/client/grpc/morodbv1"
)

func requireGrpcHealthy(t *testing.T, conn *grpc.ClientConn) {
	t.Helper()

	client := grpc_health_v1.NewHealthClient(conn)
	for _, service := range []string{"", morodbv1.MoroDB_ServiceDesc.ServiceName} {
		res, err := client.Check(t.Context(), &grpc_health_v1.HealthCheckRequest{Service: service}, grpc.WaitForReady(true))
		require.NoError(t, err)
		require.Equal(t, grpc_health_v1.HealthCheckResponse_SERVING, res.GetStatus())
	}
}

func TestGrpc_Health(t *testing.T) {
	t.Parallel()

	conn := connectGrpc(t, firstGrpcServerEndpoint)
	requireGrpcHealthy(t, conn)

	_, err := grpc_health_v1.NewHealthClient(conn).Check(t.Context(), &grpc_health_v1.HealthCheckRequest{Service: "unknown"})
	requireGrpcError(t, err, codes.NotFound, "")
}

func TestGrpc_Reflection(t *testing.T) {
	t.Parallel()

	stream, err := grpc_reflection_v1.NewServerReflectionClient(connectGrpc(t, firstGrpcServerEndpoint)).ServerReflectionInfo(t.Context())
	require.NoError(t, err)
	require.NoError(t, stream.Send(&grpc_reflection_v1.ServerReflectionRequest{
		MessageRequest: &grpc_reflection_v1.ServerReflectionRequest_ListServices{},
	}))
	res, err := stream.Recv()
	require.NoError(t, err)
	require.NoError(t, stream.CloseSend())

	var services []string
	for _, service := range res.GetListServicesResponse().GetService() {
		services = append(services, service.GetName())
	}
	require.Contains(t, services, morodbv1.MoroDB_ServiceDesc.ServiceName)
}

func TestGrpc_ServerGrpcOnly(t *testing.T) {
	t.Parallel()

	container, conn := startIsolatedGrpcApp(t, "grpc-only")
	requireGrpcHealthy(t, conn)

	// HTTP is not served
	endpoint, err := container.PortEndpoint(t.Context(), "8080/tcp", "http")
	require.NoError(t, err)
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, endpoint+"/readyz", nil)
	require.NoError(t, err)
	res, err := http.DefaultClient.Do(req)
	if err == nil {
		_ = res.Body.Close()
	}
	require.Error(t, err)
}

func TestGrpc_ServerDisabled(t *testing.T) {
	t.Parallel()

	container, _, err := startApp(t.Context(), "grpc-disabled", map[string]string{
		"MORODB_GRPC_ENABLED":               "false",
		"MORODB_OBJECT_STORAGE_BUCKET_NAME": "testbucket-grpc-disabled",
	})
	testcontainers.CleanupContainer(t, container)
	require.NoError(t, err)

	endpoint, err := grpcEndpoint(t.Context(), container)
	require.NoError(t, err)
	_, err = morodbv1.NewMoroDBClient(connectGrpc(t, endpoint)).ListKeyspaces(t.Context(), &morodbv1.ListKeyspacesRequest{})
	requireGrpcError(t, err, codes.Unavailable, "")
}

// a watch never ends on its own, so it must not block the shutdown
func TestGrpc_ServerShutdown(t *testing.T) {
	t.Parallel()

	container, conn := startIsolatedGrpcApp(t, "grpc-shutdown")
	requireGrpcHealthy(t, conn)

	client := morodbv1.NewMoroDBClient(conn)
	w := newGrpcWatch(t, client, watchKeyspaceRequest(t))
	version := grpcSetKey(t, client, "key", `{"n":1}`)
	requireGrpcChange(t, w.take(t, 1)["key"], version, `{"n":1}`)

	// less than the graceful timeout of the server
	start := time.Now()
	require.NoError(t, container.Stop(t.Context(), new(time.Minute)))
	require.Less(t, time.Since(start), 12*time.Second)

	_, err := w.stream.Recv()
	requireGrpcError(t, err, codes.Unavailable, "server is shutting down")

	state, err := container.State(t.Context())
	require.NoError(t, err)
	require.Zero(t, state.ExitCode)
}

// settings can be changed only once until they are applied, and other tests depend on those of the shared instances
func TestGrpc_Settings(t *testing.T) {
	t.Parallel()

	_, conn := startIsolatedGrpcApp(t, "grpc-settings")
	requireGrpcHealthy(t, conn)
	client := morodbv1.NewMoroDBClient(conn)

	requireSettings := func(expected *morodbv1.GetSettingsResponse) {
		t.Helper()
		settings, err := client.GetSettings(t.Context(), &morodbv1.GetSettingsRequest{})
		require.NoError(t, err)
		require.True(t, proto.Equal(expected, settings), settings.String())
	}
	requireSetError := func(req *morodbv1.SetSettingsRequest, contains string) {
		t.Helper()
		_, err := client.SetSettings(t.Context(), req)
		requireGrpcError(t, err, codes.InvalidArgument, contains)
	}

	expected := &morodbv1.GetSettingsResponse{Compression: true, BlockIndex: true}
	requireSettings(expected)

	requireSetError(&morodbv1.SetSettingsRequest{}, "cannot change settings")
	requireSetError(&morodbv1.SetSettingsRequest{Compression: new(true)}, "compression is already")
	requireSetError(&morodbv1.SetSettingsRequest{BlockIndex: new(true)}, "block index is already")
	requireSettings(expected)

	first, err := client.SetSettings(t.Context(), &morodbv1.SetSettingsRequest{Compression: new(false)})
	require.NoError(t, err)
	expected.NextCompression = new(false)
	requireSettings(expected)
	requireSetError(&morodbv1.SetSettingsRequest{Compression: new(false)}, "next compression is already")

	second, err := client.SetSettings(t.Context(), &morodbv1.SetSettingsRequest{BlockIndex: new(false)})
	require.NoError(t, err)
	require.Greater(t, second.GetVersion(), first.GetVersion())
	expected.NextBlockIndex = new(false)
	requireSettings(expected)
}
