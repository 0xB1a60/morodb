package localfs

import (
	"fmt"
	"io"
	"os"
)

func (lfs *LocalFS) Exist(filepath string) (bool, error) {
	_, err := os.Stat(lfs.Resolve(filepath))
	if err == nil {
		return true, nil
	}
	if os.IsNotExist(err) {
		return false, nil
	}
	return false, err
}

func (lfs *LocalFS) Read(filepath string) ([]byte, error) {
	return os.ReadFile(lfs.Resolve(filepath))
}

func (lfs *LocalFS) Reader(filepath string) (io.ReadSeekCloser, error) {
	fullPath := lfs.Resolve(filepath)
	f, err := os.Open(fullPath)
	if err != nil {
		return nil, fmt.Errorf("opening file (%s): %w", fullPath, err)
	}

	return f, nil
}

func (lfs *LocalFS) Stat(filepath string) (os.FileInfo, error) {
	fullPath := lfs.Resolve(filepath)
	stat, err := os.Stat(fullPath)
	if err != nil {
		return nil, fmt.Errorf("getting stat of file (%s): %w", fullPath, err)
	}
	return stat, nil
}
