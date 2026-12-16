package metadata_test

import (
	"encoding/json"
	"testing"

	"github.com/vitaliipsl/crappy-memory/metadata"
)

func TestValuesScanReplacesOnlyOnSuccess(t *testing.T) {
	t.Parallel()

	values := metadata.Values{"old": json.RawMessage("true")}
	want := metadata.Values{"count": json.RawMessage("9007199254740993")}

	data, err := want.Value()
	if err != nil {
		t.Fatal(err)
	}

	if err := values.Scan(data); err != nil || !values.Equal(want) {
		t.Fatalf("Scan() = %s, %v, want %s", values, err, want)
	}

	for _, invalid := range []any{nil, []byte(`{"count":`), []byte(`["invalid"]`)} {
		if err := values.Scan(invalid); err == nil || !values.Equal(want) {
			t.Fatalf("Scan(%v) = %s, %v, want an error and unchanged values", invalid, values, err)
		}
	}
}
