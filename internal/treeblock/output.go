package treeblock

import (
	"github.com/cespare/xxhash/v2"
)

// Output describes a written block, everything the metadata of a block needs
type Output struct {
	Path     string
	Checksum string

	Count         uint64
	ExpiringCount uint64

	Low  string
	High string

	// KeyHashes are the hashes the index of the block is built from
	KeyHashes []uint64
}

// added counts a key which was added to the block
func (o *Output) added(key string, rec record) {
	if o.Count == 0 {
		o.Low = key
	}
	o.High = key
	o.Count++
	if rec.hasExpiration {
		o.ExpiringCount++
	}
	o.KeyHashes = append(o.KeyHashes, xxhash.Sum64String(key))
}
