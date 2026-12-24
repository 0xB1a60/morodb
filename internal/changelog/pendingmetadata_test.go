package changelog

import (
	"bytes"
	"path"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/0xB1a60/morodb/internal/checksum"
	"github.com/0xB1a60/morodb/internal/vfs"
)

func TestClient_PersistAndLoadPendingMetadata(t *testing.T) {
	t.Parallel()

	vfsClient, err := vfs.New(t.TempDir())
	require.NoError(t, err)
	require.NoError(t, vfsClient.Mkdir(Dir))

	writer := &Client{vfsClient: vfsClient}

	// 3 and 5 are already applied (version 5), 6 is valid, 7 loses its log, 8 gets a corrupted log
	expected := make(map[string]MetadataChange)
	for _, version := range []uint64{3, 5, 6, 7, 8} {
		position := EncodePosition(version)
		logPath := path.Join(Dir, position) + LogExtension
		require.NoError(t, vfsClient.Write(logPath, strings.NewReader("log-"+position)))

		logChecksum, checksumErr := checksum.Generate(vfsClient.Resolve(logPath))
		require.NoError(t, checksumErr)

		mc := MetadataChange{
			Checksum:    logChecksum,
			LowVersion:  new(uint64(1)),
			ContentSize: new(100 + version),
		}
		writer.pendingMetadata.Store(position, mc)

		if version == 6 {
			expected[position] = mc
		}
	}

	require.NoError(t, writer.persistPendingMetadata())

	exist, err := vfsClient.Exist(path.Join(Dir, PendingMetadataFile))
	require.NoError(t, err)
	require.True(t, exist)

	require.NoError(t, vfsClient.Remove(path.Join(Dir, EncodePosition(7))+LogExtension))
	require.NoError(t, vfsClient.Write(path.Join(Dir, EncodePosition(8))+LogExtension, strings.NewReader("corrupted")))

	reader := &Client{vfsClient: vfsClient, currentChangelog: StorageMetadata{Version: 5}}
	require.NoError(t, reader.loadPendingMetadata(t.Context()))

	require.Equal(t, expected, reader.pendingMetadata.CollectAndDrop())

	// removed on load, so it is never reused after a crash
	exist, err = vfsClient.Exist(path.Join(Dir, PendingMetadataFile))
	require.NoError(t, err)
	require.False(t, exist)
}

func TestClient_PersistPendingMetadata_EmptyWritesNoFile(t *testing.T) {
	t.Parallel()

	vfsClient, err := vfs.New(t.TempDir())
	require.NoError(t, err)
	require.NoError(t, vfsClient.Mkdir(Dir))

	c := &Client{vfsClient: vfsClient}
	require.NoError(t, c.persistPendingMetadata())

	exist, err := vfsClient.Exist(path.Join(Dir, PendingMetadataFile))
	require.NoError(t, err)
	require.False(t, exist)
}

func TestClient_LoadPendingMetadata_MissingFile(t *testing.T) {
	t.Parallel()

	vfsClient, err := vfs.New(t.TempDir())
	require.NoError(t, err)
	require.NoError(t, vfsClient.Mkdir(Dir))

	c := &Client{vfsClient: vfsClient}
	require.NoError(t, c.loadPendingMetadata(t.Context()))
	require.Empty(t, c.pendingMetadata.CollectAndDrop())
}

func TestClient_LoadPendingMetadata_InvalidFile(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		corrupt func(raw []byte) []byte
	}{
		{
			name: "flipped payload byte",
			corrupt: func(raw []byte) []byte {
				raw[0] ^= 0xFF
				return raw
			},
		},
		{
			name: "flipped checksum byte",
			corrupt: func(raw []byte) []byte {
				raw[len(raw)-1] ^= 0xFF
				return raw
			},
		},
		{
			name: "truncated",
			corrupt: func(raw []byte) []byte {
				return raw[:len(raw)-1]
			},
		},
		{
			name: "shorter than checksum",
			corrupt: func(raw []byte) []byte {
				return raw[:pendingMetadataChecksumSize-1]
			},
		},
		{
			name: "empty",
			corrupt: func(raw []byte) []byte {
				return raw[:0]
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			vfsClient, err := vfs.New(t.TempDir())
			require.NoError(t, err)
			require.NoError(t, vfsClient.Mkdir(Dir))

			position := EncodePosition(1)
			logPath := path.Join(Dir, position) + LogExtension
			require.NoError(t, vfsClient.Write(logPath, strings.NewReader("log")))

			logChecksum, err := checksum.Generate(vfsClient.Resolve(logPath))
			require.NoError(t, err)

			writer := &Client{vfsClient: vfsClient}
			writer.pendingMetadata.Store(position, MetadataChange{Checksum: logChecksum})
			require.NoError(t, writer.persistPendingMetadata())

			filePath := path.Join(Dir, PendingMetadataFile)
			raw, err := vfsClient.Read(filePath)
			require.NoError(t, err)
			require.NoError(t, vfsClient.Write(filePath, bytes.NewReader(tt.corrupt(raw))))

			reader := &Client{vfsClient: vfsClient}
			require.NoError(t, reader.loadPendingMetadata(t.Context()))
			require.Empty(t, reader.pendingMetadata.CollectAndDrop())

			exist, err := vfsClient.Exist(filePath)
			require.NoError(t, err)
			require.False(t, exist)
		})
	}
}
