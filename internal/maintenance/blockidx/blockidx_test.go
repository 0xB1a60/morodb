package blockidx

import (
	"path/filepath"
	"testing"

	_ "github.com/mattn/go-sqlite3"
	"github.com/stretchr/testify/require"
	"go.uber.org/goleak"
)

func TestReadKeyHashes_ErrorDoesNotLeakDatabase(t *testing.T) {
	existing := goleak.IgnoreCurrent()

	_, err := readKeyHashes(t.Context(), filepath.Join(t.TempDir(), "missing.block"))
	require.Error(t, err)
	goleak.VerifyNone(t, existing)
}
