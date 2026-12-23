package changelog

import (
	"bytes"
	"context"
	"encoding/binary"
	"fmt"
	"log/slog"
	"path"

	"github.com/cespare/xxhash/v2"
	"github.com/fxamacker/cbor/v2"

	"github.com/0xB1a60/morodb/internal/checksum"
)

// PendingMetadataFile holds the metadata of downloaded but not yet applied logs
// so the next start can skip stating their objects. Layout: CBOR payload + 8 byte big-endian xxhash64 of the payload
const PendingMetadataFile = "pending.meta"

const pendingMetadataChecksumSize = 8

type pendingMetadataContent struct {
	// position -> MetadataChange.ToObject()
	Entries map[string]map[string]string `cbor:"1,keyasint"`
}

func (c *Client) loadPendingMetadata(ctx context.Context) error {
	filePath := path.Join(Dir, PendingMetadataFile)

	exist, err := c.vfsClient.Exist(filePath)
	if err != nil {
		return fmt.Errorf("checking if pending metadata exists: %w", err)
	}
	if !exist {
		return nil
	}

	raw, err := c.vfsClient.Read(filePath)
	if err != nil {
		return fmt.Errorf("reading pending metadata: %w", err)
	}

	if err = c.vfsClient.Remove(filePath); err != nil {
		return fmt.Errorf("removing pending metadata: %w", err)
	}

	if len(raw) < pendingMetadataChecksumSize {
		slog.WarnContext(ctx, "ignoring pending metadata: file too short", "size", len(raw))
		return nil
	}

	payload := raw[:len(raw)-pendingMetadataChecksumSize]
	expected := binary.BigEndian.Uint64(raw[len(raw)-pendingMetadataChecksumSize:])
	if actual := xxhash.Sum64(payload); actual != expected {
		slog.WarnContext(ctx, "ignoring pending metadata: checksum mismatch", "expected", expected, "actual", actual)
		return nil
	}

	var content pendingMetadataContent
	if err = cbor.Unmarshal(payload, &content); err != nil {
		return fmt.Errorf("unmarshaling pending metadata: %w", err)
	}

	for position, values := range content.Entries {
		// already applied to the storage
		if DecodePosition(position) <= c.currentChangelog.Version {
			continue
		}

		mc := ParseObjectMetadata(values)

		logPath := path.Join(Dir, position) + LogExtension
		exist, err = c.vfsClient.Exist(logPath)
		if err != nil {
			return fmt.Errorf("checking if log %s exists: %w", position, err)
		}
		if !exist {
			continue
		}

		// the log might have been written partially
		if err = checksum.Verify(c.vfsClient.Resolve(logPath), *mc.Checksum); err != nil {
			continue
		}
		c.pendingMetadata.Store(position, mc)
	}
	return nil
}

func (c *Client) persistPendingMetadata() error {
	entries := make(map[string]map[string]string)
	c.pendingMetadata.Range(func(position string, mc MetadataChange) bool {
		entries[position] = mc.ToObject()
		return true
	})
	if len(entries) == 0 {
		return nil
	}

	payload, err := cbor.Marshal(pendingMetadataContent{Entries: entries})
	if err != nil {
		return fmt.Errorf("marshaling pending metadata: %w", err)
	}
	raw := binary.BigEndian.AppendUint64(payload, xxhash.Sum64(payload))

	if err = c.vfsClient.Write(path.Join(Dir, PendingMetadataFile), bytes.NewReader(raw)); err != nil {
		return fmt.Errorf("writing pending metadata: %w", err)
	}
	return nil
}
