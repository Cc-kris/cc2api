package domain

import "errors"

// RawJSON preserves a JSON value without encoding its bytes as a base64 string.
type RawJSON []byte

func (value RawJSON) MarshalJSON() ([]byte, error) {
	if value == nil {
		return []byte("null"), nil
	}
	return value, nil
}

func (value *RawJSON) UnmarshalJSON(data []byte) error {
	if value == nil {
		return errors.New("domain.RawJSON: UnmarshalJSON on nil pointer")
	}
	*value = append((*value)[:0], data...)
	return nil
}
