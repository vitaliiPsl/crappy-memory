package metadata

import (
	"bytes"
	"database/sql/driver"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
)

type Values map[string]json.RawMessage

func (v Values) Clone() Values {
	values := maps.Clone(v)
	for key, value := range values {
		values[key] = bytes.Clone(value)
	}

	return values
}

func (v Values) Equal(other Values) bool {
	return maps.EqualFunc(v, other, slices.Equal[json.RawMessage])
}

func (v *Values) Put(key string, value any) error {
	data, err := json.Marshal(value)
	if err != nil {
		return fmt.Errorf("encode metadata %q: %w", key, err)
	}

	if *v == nil {
		*v = make(Values)
	}

	(*v)[key] = data

	return nil
}

func (v Values) Value() (driver.Value, error) {
	return json.Marshal(v)
}

func (v *Values) Scan(value any) error {
	data, ok := value.([]byte)
	if !ok {
		return fmt.Errorf("expected JSON metadata bytes, got %T", value)
	}

	var values Values
	if err := json.Unmarshal(data, &values); err != nil {
		return fmt.Errorf("decode metadata: %w", err)
	}

	*v = values

	return nil
}
