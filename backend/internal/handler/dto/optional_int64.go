package dto

import "encoding/json"

// OptionalInt64 distinguishes an omitted field from an explicit JSON null.
// Use a value field so encoding/json calls UnmarshalJSON for null as well.
type OptionalInt64 struct {
	Present bool
	Value   *int64
}

func (v *OptionalInt64) UnmarshalJSON(data []byte) error {
	var value *int64
	if err := json.Unmarshal(data, &value); err != nil {
		return err
	}
	v.Present = true
	v.Value = value
	return nil
}

// UpdateValue preserves all three states for service update parameters.
func (v OptionalInt64) UpdateValue() **int64 {
	if !v.Present {
		return nil
	}
	return &v.Value
}
