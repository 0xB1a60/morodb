package checksum

import (
	"encoding/hex"
	"fmt"
	"io"
	"log/slog"
	"os"
	"strings"

	"github.com/cespare/xxhash/v2"
)

func Verify(filepath string, expected string) error {
	hash, err := Generate(filepath)
	if err != nil {
		return fmt.Errorf("generating hash: %w", err)
	}

	if !strings.EqualFold(*hash, expected) {
		return fmt.Errorf("checksum mismatch, expected %s, got %s", expected, *hash)
	}
	return nil
}

// Generate generates and returns the xxhash hash of the file at the given path as a
// zero-padded, 16 character lowercase hexadecimal string
func Generate(filepath string) (*string, error) {
	f, err := os.Open(filepath)
	if err != nil {
		return nil, err
	}
	defer func() {
		if err = f.Close(); err != nil {
			slog.Error("err closing read-only file", "file", filepath,
				"err", err)
		}
	}()

	h := xxhash.New()
	if _, err = io.Copy(h, f); err != nil {
		return nil, fmt.Errorf("reading %s: %w", filepath, err)
	}

	hash := hex.EncodeToString(h.Sum(nil))
	return &hash, nil
}
