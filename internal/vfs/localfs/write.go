package localfs

import (
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
)

func (lfs *LocalFS) Remove(filepath string) error {
	return os.RemoveAll(lfs.Resolve(filepath))
}

func (lfs *LocalFS) Write(filepath string, reader io.Reader) error {
	outFile, err := os.Create(lfs.Resolve(filepath))
	if err != nil {
		return fmt.Errorf("creating file: %w", err)
	}

	if _, err = io.Copy(outFile, reader); err != nil {
		// close the file, or every failed write leaks a file descriptor
		return errors.Join(fmt.Errorf("copying file: %w", err), outFile.Close())
	}

	if err = outFile.Close(); err != nil {
		return fmt.Errorf("closing file: %w", err)
	}
	return nil
}

// Copy copies the contents of the file at srcpath to a regular file
// at dstpath. If the file named by dstpath already exists, it is
// truncated. The function does not copy the file mode, file
// permission bits, or file attributes.
func (lfs *LocalFS) Copy(srcpath, dstpath string) error {
	r, err := os.Open(lfs.Resolve(srcpath))
	if err != nil {
		return fmt.Errorf("opening src file: %w", err)
	}
	defer func() {
		if err = r.Close(); err != nil {
			// the error is not fatal as we are only reading
			slog.Error("err closing src file",
				"err", err)
		}
	}()

	w, err := os.Create(lfs.Resolve(dstpath))
	if err != nil {
		return fmt.Errorf("creating dst file: %w", err)
	}

	if _, err = io.Copy(w, r); err != nil {
		// close the destination, or every failed copy leaks a file descriptor
		return errors.Join(fmt.Errorf("copying file: %w", err), w.Close())
	}

	if err = w.Close(); err != nil {
		return fmt.Errorf("closing dist file: %w", err)
	}
	return nil
}

func (lfs *LocalFS) Move(src string, dst string) error {
	return os.Rename(lfs.Resolve(src), lfs.Resolve(dst))
}
