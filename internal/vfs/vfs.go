package vfs

import (
	"io"
	"os"

	"github.com/0xB1a60/morodb/internal/vfs/localfs"
)

// Client allows Filesystem abstraction that enables interchangeable implementations,
// such as an in-memory filesystem.
//
// Note: Usage is limited because SQLite VFS performance is significantly slower.
// Currently used to limit FS API surface
type Client interface {
	Resolve(filepaths ...string) string
	Mkdir(dir string) error
	ListFiles(dir string) (map[string]os.FileInfo, error)
	Exist(filepath string) (bool, error)
	Read(filepath string) ([]byte, error)
	Reader(filepath string) (io.ReadSeekCloser, error)
	Stat(filepath string) (os.FileInfo, error)
	Remove(filepath string) error
	Write(filepath string, reader io.Reader) error
	Copy(src string, dst string) error
	Move(src string, dst string) error
}

func New(baseDir string) (Client, error) {
	return localfs.New(baseDir)
}
