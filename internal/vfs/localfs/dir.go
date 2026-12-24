package localfs

import (
	"fmt"
	"os"
	"path"
)

func (lfs *LocalFS) Mkdir(dir string) error {
	if err := os.MkdirAll(lfs.Resolve(dir), os.ModePerm); err != nil {
		return fmt.Errorf("creating dir: %w", err)
	}
	return nil
}

func (lfs *LocalFS) ListFiles(dir string) (map[string]os.FileInfo, error) {
	names := make(map[string]os.FileInfo)

	dirs := []string{dir}

	for i := 0; i < len(dirs); i++ {
		current := dirs[i]

		entries, err := os.ReadDir(lfs.Resolve(current))
		if err != nil {
			return nil, err
		}

		for _, entry := range entries {
			relPath := path.Join(current, fromDiskName(entry.Name()))

			if entry.IsDir() {
				dirs = append(dirs, relPath)
				continue
			}

			info, err := entry.Info()
			if err != nil {
				// file was deleted by other process such as post set cleanup
				if os.IsNotExist(err) {
					continue
				}
				return nil, fmt.Errorf("reading file info: %w", err)
			}
			names[relPath] = info
		}
	}
	return names, nil
}
