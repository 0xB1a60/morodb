package objectstorage

import (
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestLoadServerInfo(t *testing.T) {
	t.Parallel()

	cases := map[string]bool{
		"MinIO":           true,
		"minio":           true,
		"MinIO/RELEASE.x": true,
		"Silo":            true,
		"garage-silo":     true,
		"AmazonS3":        false,
		"":                false,
	}
	for server, want := range cases {
		h := http.Header{}
		if server != "" {
			h.Set("Server", server)
		}
		require.Equal(t, want, loadServerInfo(h).IsMinioFamily, server)
	}
}
