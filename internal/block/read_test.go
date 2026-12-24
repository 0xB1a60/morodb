package block

import (
	"context"
	"testing"

	_ "github.com/mattn/go-sqlite3"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/metric/noop"
	"go.uber.org/goleak"

	"github.com/0xB1a60/morodb/internal/changelog"
	"github.com/0xB1a60/morodb/internal/changelog/storage"
	"github.com/0xB1a60/morodb/internal/vfs"
)

// not parallel, the goroutines of the other tests would be reported as leaked
func TestLoadDB_CancelledDoesNotLeakDatabase(t *testing.T) {
	vfsClient, err := vfs.New(t.TempDir())
	require.NoError(t, err)
	client, err := New(vfsClient, nil, noop.NewMeterProvider(), 16, changelog.StorageMetadata{})
	require.NoError(t, err)
	readBlock, err := client.loadReadBlock(&blockFiles{}, storage.BlockFile{KeyspacePath: "users", Name: "name"}, 1, false)
	require.NoError(t, err)

	existing := goleak.IgnoreCurrent()
	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	_, err = readBlock.loadDB(ctx)
	require.ErrorIs(t, err, context.Canceled)
	goleak.VerifyNone(t, existing)
}
