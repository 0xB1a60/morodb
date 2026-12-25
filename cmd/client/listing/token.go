package listing

import (
	"encoding/base64"
	"fmt"

	"github.com/fxamacker/cbor/v2"
)

type continuationToken struct {
	StartKey string `cbor:"1,keyasint"`

	// only for snapshot listings, the snapshot mode of the request decides if it is read or frozen
	Snapshot *string `cbor:"2,keyasint,omitempty"`
}

func parseToken(value string) (*continuationToken, error) {
	b, err := base64.RawURLEncoding.DecodeString(value)
	if err != nil {
		return nil, fmt.Errorf("decoding: %w", err)
	}

	var token continuationToken
	if err = cbor.Unmarshal(b, &token); err != nil {
		return nil, fmt.Errorf("unmarshaling: %w", err)
	}
	return &token, nil
}

func (t continuationToken) serialize() (string, error) {
	b, err := cbor.Marshal(t)
	if err != nil {
		return "", fmt.Errorf("marshaling: %w", err)
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}
