package endpoints

import (
	"encoding/base64"
	"fmt"

	"github.com/fxamacker/cbor/v2"
)

type ContinuationToken struct {
	StartKey string `cbor:"1,keyasint"`

	// only for snapshot listings, the snapshot query parameter decides if it is read or frozen
	SnapshotId *string `cbor:"2,keyasint,omitempty"`
}

func parseCT(value string) (*ContinuationToken, error) {
	b, err := base64.RawURLEncoding.DecodeString(value)
	if err != nil {
		return nil, fmt.Errorf("decoding: %w", err)
	}

	var ct ContinuationToken
	if err = cbor.Unmarshal(b, &ct); err != nil {
		return nil, fmt.Errorf("unmarshaling: %w", err)
	}

	return &ct, nil
}

func serializeCT(ct ContinuationToken) (*string, error) {
	b, err := cbor.Marshal(ct)
	if err != nil {
		return nil, fmt.Errorf("marshaling: %w", err)
	}
	return new(base64.RawURLEncoding.EncodeToString(b)), nil
}
