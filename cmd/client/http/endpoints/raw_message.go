package endpoints

import (
	"fmt"
)

// NilNoCopyRawMessage is a copy of sonic.NoCopyRawMessage, except that a nil value marshals to nil instead of "null".
// Unmarshaling keeps a reference to the input instead of copying it.
type NilNoCopyRawMessage []byte

func (m NilNoCopyRawMessage) MarshalJSON() ([]byte, error) {
	if m == nil {
		return nil, nil
	}
	return m, nil
}

func (m *NilNoCopyRawMessage) UnmarshalJSON(data []byte) error {
	if m == nil {
		return fmt.Errorf("NilNoCopyRawMessage: UnmarshalJSON on nil pointer")
	}
	*m = data
	return nil
}
