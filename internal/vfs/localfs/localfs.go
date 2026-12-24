package localfs

import (
	"fmt"
	"os"
	"path"
	"path/filepath"
)

type LocalFS struct {
	baseDir string
}

func New(baseDir string) (*LocalFS, error) {
	if err := os.MkdirAll(baseDir, 0755); err != nil {
		return nil, err
	}

	writeTestFile := filepath.Join(baseDir, ".writetest")
	f, err := os.Create(writeTestFile)
	if err != nil {
		return nil, fmt.Errorf("creating write test file: %w", err)
	}

	if err := f.Close(); err != nil {
		return nil, fmt.Errorf("closing write test file: %w", err)
	}

	if err := os.Remove(writeTestFile); err != nil {
		return nil, fmt.Errorf("removing write test file: %w", err)
	}

	return &LocalFS{
		baseDir: baseDir,
	}, nil
}

func (lfs *LocalFS) Resolve(filepaths ...string) string {
	return filepath.Join(lfs.baseDir, toDiskPath(path.Join(filepaths...)))
}
