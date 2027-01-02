package types

import "fmt"

type KVGet struct {
	Keyspace string
	Key      string
}

// maxKeys is how many keys can be read by a single operation
const maxKeys = 10_240

// ValidateKeyCount is for keys that are already validated on their own
func ValidateKeyCount(count int) error {
	if count > maxKeys {
		return fmt.Errorf("specify at most %d keys", maxKeys)
	}
	return nil
}

func ValidateKeys(values []KVGet) error {
	if len(values) == 0 {
		return fmt.Errorf("specify at least 1 key")
	}

	if err := ValidateKeyCount(len(values)); err != nil {
		return err
	}

	idx := make(map[KVGet]struct{}, len(values))
	for _, value := range values {
		if err := ValidateKeyspace(value.Keyspace); err != nil {
			return err
		}

		if err := ValidateKey(value.Key); err != nil {
			return err
		}

		if _, ok := idx[value]; ok {
			return fmt.Errorf("duplicate key: %s/%s", value.Keyspace, value.Key)
		}
		idx[value] = struct{}{}
	}
	return nil
}
