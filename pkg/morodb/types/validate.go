package types

import (
	"fmt"
	"unicode/utf8"
)

func ValidateKeyspace(value string) error {
	const maxKeyspaceLength = 1_024

	if len(value) == 0 {
		return fmt.Errorf("invalid keyspace: must not be empty")
	}

	if len(value) > maxKeyspaceLength {
		return fmt.Errorf("invalid keyspace length: %d (max %d)", len(value), maxKeyspaceLength)
	}

	if !utf8.ValidString(value) {
		return fmt.Errorf("invalid keyspace: must be valid UTF-8")
	}
	return nil
}

func ValidateKey(value string) error {
	const maxKeyLength = 10_240

	if len(value) == 0 {
		return fmt.Errorf("invalid key: must not be empty")
	}

	if len(value) > maxKeyLength {
		return fmt.Errorf("invalid key length: %d (max %d)", len(value), maxKeyLength)
	}

	if !utf8.ValidString(value) {
		return fmt.Errorf("invalid key: must be valid UTF-8")
	}
	return nil
}
