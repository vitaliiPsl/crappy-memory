package metadata_test

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/vitaliipsl/crappy-memory/metadata"
)

func TestStoreRejectsInvalidChangesBeforeWriting(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	store := metadata.NewStore(metadata.Values{"owner": json.RawMessage("null")}, func(context.Context, metadata.Values, metadata.Values) error {
		t.Fatal("invalid change reached storage")

		return nil
	})

	if err := store.Create(ctx, "owner", "team"); !errors.Is(err, metadata.ErrAlreadyExists) {
		t.Fatalf("Create(existing) = %v", err)
	}

	if err := store.Update(ctx, "missing", "value"); !errors.Is(err, metadata.ErrNotFound) {
		t.Fatalf("Update(missing) = %v", err)
	}

	if err := store.Delete(ctx, "missing"); !errors.Is(err, metadata.ErrNotFound) {
		t.Fatalf("Delete(missing) = %v", err)
	}

	if err := store.Put(ctx, "invalid", make(chan int)); err == nil {
		t.Fatal("Put accepted a channel")
	}

	store.WithReadOnly("owner")

	if err := store.Delete(ctx, "owner"); !errors.Is(err, metadata.ErrReadOnly) {
		t.Fatalf("Delete(read-only) = %v", err)
	}
}

func TestStoreAdvancesSnapshotOnlyAfterSuccessfulWrites(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	input := metadata.Values{"count": json.RawMessage("1")}
	failure := errors.New("write failed")
	attempts := 0

	store := metadata.NewStore(input, func(_ context.Context, previous, next metadata.Values) error {
		if string(previous["count"]) != "1" || string(next["count"]) != "2" {
			t.Fatalf("write = %s -> %s, want count 1 -> 2", previous, next)
		}

		attempts++
		if attempts == 1 {
			return failure
		}

		return nil
	})

	input["count"][0] = '9'

	if err := store.Put(ctx, "count", 2); !errors.Is(err, failure) {
		t.Fatalf("Put() = %v, want write failure", err)
	}

	values := store.Values()
	if string(values["count"]) != "1" {
		t.Fatalf("snapshot after failed write = %s", values)
	}

	values["count"][0] = '8'

	if err := store.Put(ctx, "count", 2); err != nil {
		t.Fatal(err)
	}

	if got, err := store.Get("count"); err != nil || string(got) != "2" {
		t.Fatalf("Get() after retry = %s, %v", got, err)
	}
}
