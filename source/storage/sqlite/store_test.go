package sqlite_test

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"path/filepath"
	"reflect"
	"slices"
	"sync"
	"testing"
	"time"

	_ "modernc.org/sqlite" // Register the SQLite test driver.

	"github.com/vitaliipsl/crappy-memory/source"
	"github.com/vitaliipsl/crappy-memory/source/storage/sqlite"
)

func TestStorePersistsDocumentsWithTheirChunks(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "sources.db")
	store := newStore(t, path)

	createdAt := time.Date(2026, 1, 1, 12, 30, 1, 123456789, time.UTC)
	document := source.Document{
		ID:        "notes",
		Scope:     "project",
		Content:   "# Setup\n多言語",
		Metadata:  map[string]json.RawMessage{"path": json.RawMessage(`"notes/setup.md"`)},
		CreatedAt: createdAt,
		UpdatedAt: createdAt.Add(time.Hour),
		Version:   1,
	}
	chunks := []source.Chunk{
		{ID: "b", DocumentID: document.ID, Scope: document.Scope, Position: 0, Location: "line 2", Content: "多言語"},
		{ID: "a", DocumentID: document.ID, Scope: document.Scope, Position: 1, Location: "line 3", Content: "second"},
	}

	if err := store.Create(ctx, document, chunks); err != nil {
		t.Fatal(err)
	}

	reopened := newStore(t, path)

	got, err := reopened.Get(ctx, document.ID)
	if err != nil || !reflect.DeepEqual(got, document) {
		t.Fatalf("Get() = %+v, %v, want %+v", got, err, document)
	}

	page, err := reopened.Chunks(ctx, source.ChunkFilter{DocumentIDs: []string{document.ID}})
	if err != nil || !slices.Equal(page.Chunks, []source.Chunk{chunks[1], chunks[0]}) {
		t.Fatalf("Chunks() = %+v, %v, want chunks in ID order", page.Chunks, err)
	}
}

func TestStoreMetadataPreservesDocumentAndChunks(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	store := newStore(t, filepath.Join(t.TempDir(), "sources.db"))
	document := newDocument("notes", 1, "first")
	chunks := []source.Chunk{{ID: "a", DocumentID: document.ID, Scope: document.Scope, Content: document.Content}}

	if err := store.Create(ctx, document, chunks); err != nil {
		t.Fatal(err)
	}

	fields := store.Metadata(document)
	if err := fields.Create(ctx, "path", "notes.md"); err != nil {
		t.Fatal(err)
	}

	if err := store.Metadata(document).Put(ctx, "path", "stale.md"); !errors.Is(err, source.ErrConflict) {
		t.Fatalf("stale metadata write = %v, want ErrConflict", err)
	}

	if _, err := store.Update(ctx, newDocument("notes", 2, "stale"), nil, 1, document.Metadata); !errors.Is(err, source.ErrConflict) {
		t.Fatalf("stale content update = %v, want ErrConflict", err)
	}

	document.Metadata = fields.Values()
	if got, err := fields.Get("path"); err != nil || string(got) != `"notes.md"` {
		t.Fatalf("Get() = %s, %v", got, err)
	}

	if got, err := store.Get(ctx, document.ID); err != nil || !reflect.DeepEqual(got, document) {
		t.Fatalf("Get() = %+v, %v, want updated metadata", got, err)
	}

	if got, err := store.Chunks(ctx, source.ChunkFilter{}); err != nil || !slices.Equal(got.Chunks, chunks) {
		t.Fatalf("chunks after metadata update = %+v, %v, want %+v", got, err, chunks)
	}
}

func TestStoreCreateRejectsDuplicatesAndMissingIdentity(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	store := newStore(t, filepath.Join(t.TempDir(), "sources.db"))

	if err := store.Create(ctx, newDocument("doc", 1, "first"), nil); err != nil {
		t.Fatal(err)
	}

	if err := store.Create(ctx, newDocument("doc", 1, "second"), nil); !errors.Is(err, source.ErrAlreadyExists) {
		t.Fatalf("Create(duplicate) error = %v, want ErrAlreadyExists", err)
	}

	for _, document := range []source.Document{newDocument("", 1, "content"), newDocument("other", 0, "content")} {
		if err := store.Create(ctx, document, nil); err == nil {
			t.Fatalf("Create(%+v) error = nil", document)
		}
	}
}

func TestStoreUpdateReplacesTheWholeChunkSet(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	store := newStore(t, filepath.Join(t.TempDir(), "sources.db"))

	if err := store.Create(ctx, newDocument("doc", 1, "old"), []source.Chunk{
		{ID: "kept", DocumentID: "doc", Scope: "project", Position: 0, Content: "kept"},
		{ID: "dropped", DocumentID: "doc", Scope: "project", Position: 1, Content: "dropped"},
	}); err != nil {
		t.Fatal(err)
	}

	replacement := []source.Chunk{
		{ID: "added", DocumentID: "doc", Scope: "project", Position: 0, Content: "added"},
		{ID: "kept", DocumentID: "doc", Scope: "project", Position: 1, Location: "moved", Content: "kept"},
	}

	replaced, err := store.Update(ctx, newDocument("doc", 2, "new"), replacement, 1, nil)
	if err != nil || !slices.Equal(replaced, []string{"dropped", "kept"}) {
		t.Fatalf("Update() = %v, %v, want the previous chunk IDs", replaced, err)
	}

	if err := store.Metadata(newDocument("doc", 1, "old")).Put(ctx, "progress", 1); !errors.Is(err, source.ErrConflict) {
		t.Fatalf("metadata for a previous version = %v, want ErrConflict", err)
	}

	page, err := store.Chunks(ctx, source.ChunkFilter{})
	if err != nil || !slices.Equal(page.Chunks, replacement) {
		t.Fatalf("Chunks() = %+v, %v, want %+v", page.Chunks, err, replacement)
	}

	got, err := store.Get(ctx, "doc")
	if err != nil || got.Content != "new" || got.Version != 2 {
		t.Fatalf("Get() = %+v, %v, want the updated document", got, err)
	}

	replaced, err = store.Update(ctx, newDocument("doc", 3, "empty"), nil, 2, nil)
	if err != nil || !slices.Equal(replaced, []string{"added", "kept"}) {
		t.Fatalf("Update(empty chunks) = %v, %v, want all previous chunk IDs", replaced, err)
	}

	if page, err := store.Chunks(ctx, source.ChunkFilter{}); err != nil || len(page.Chunks) != 0 {
		t.Fatalf("Chunks() = %+v, %v, want no chunks", page, err)
	}
}

func TestStoreUpdateChecksExpectedVersion(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	store := newStore(t, filepath.Join(t.TempDir(), "sources.db"))

	original := []source.Chunk{{ID: "a", DocumentID: "doc", Scope: "project", Content: "old"}}
	if err := store.Create(ctx, newDocument("doc", 1, "old"), original); err != nil {
		t.Fatal(err)
	}

	if _, err := store.Update(ctx, newDocument("doc", 1, "new"), nil, 1, nil); err == nil {
		t.Fatal("Update() accepted a replacement at the same version")
	}

	if _, err := store.Update(ctx, newDocument("doc", 3, "new"), nil, 2, nil); !errors.Is(err, source.ErrConflict) {
		t.Fatalf("Update(stale version) error = %v, want ErrConflict", err)
	}

	if _, err := store.Update(ctx, newDocument("missing", 2, "new"), nil, 1, nil); !errors.Is(err, source.ErrNotFound) {
		t.Fatalf("Update(missing) error = %v, want ErrNotFound", err)
	}

	duplicate := source.Chunk{ID: "same", DocumentID: "doc", Scope: "project", Content: "new"}
	if _, err := store.Update(ctx, newDocument("doc", 2, "new"), []source.Chunk{duplicate, duplicate}, 1, nil); err == nil {
		t.Fatal("Update(duplicate chunk IDs) error = nil")
	}

	got, err := store.Get(ctx, "doc")
	if err != nil || got.Content != "old" || got.Version != 1 {
		t.Fatalf("Get() after failed updates = %+v, %v, want the previous document", got, err)
	}

	page, err := store.Chunks(ctx, source.ChunkFilter{})
	if err != nil || !slices.Equal(page.Chunks, original) {
		t.Fatalf("Chunks() after failed updates = %+v, %v, want the previous chunks", page.Chunks, err)
	}
}

func TestStoreDeletesDocumentsWithTheirChunks(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	store := newStore(t, filepath.Join(t.TempDir(), "sources.db"))

	for _, id := range []string{"deleted", "kept"} {
		if err := store.Create(ctx, newDocument(id, 1, id), []source.Chunk{
			{ID: id + "-chunk", DocumentID: id, Scope: "project", Content: id},
		}); err != nil {
			t.Fatal(err)
		}
	}

	if _, err := store.Delete(ctx, "deleted", 2); !errors.Is(err, source.ErrConflict) {
		t.Fatalf("Delete(stale version) error = %v, want ErrConflict", err)
	}

	removed, err := store.Delete(ctx, "deleted", 1)
	if err != nil || !slices.Equal(removed, []string{"deleted-chunk"}) {
		t.Fatalf("Delete() = %v, %v, want the deleted chunk IDs", removed, err)
	}

	if _, err := store.Get(ctx, "deleted"); !errors.Is(err, source.ErrNotFound) {
		t.Fatalf("Get(deleted) error = %v, want ErrNotFound", err)
	}

	page, err := store.Chunks(ctx, source.ChunkFilter{})
	if err != nil || len(page.Chunks) != 1 || page.Chunks[0].ID != "kept-chunk" {
		t.Fatalf("Chunks() after delete = %+v, %v", page.Chunks, err)
	}

	if _, err := store.Delete(ctx, "deleted", 1); !errors.Is(err, source.ErrNotFound) {
		t.Fatalf("Delete(deleted) error = %v, want ErrNotFound", err)
	}
}

func TestStoreDeletesDifferentDocumentsConcurrently(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	db := openDatabase(t, filepath.Join(t.TempDir(), "sources.db"))
	db.SetMaxOpenConns(8)

	store, err := sqlite.New(db)
	if err != nil {
		t.Fatal(err)
	}

	ids := make(chan string, 100)
	for n := range cap(ids) {
		id := fmt.Sprintf("doc-%d", n)
		chunks := []source.Chunk{{ID: id, DocumentID: id, Content: "notes"}}

		if err := store.Create(ctx, newDocument(id, 1, "notes"), chunks); err != nil {
			t.Fatal(err)
		}

		ids <- id
	}

	close(ids)

	var workers sync.WaitGroup
	for range 8 {
		workers.Go(func() {
			for id := range ids {
				removed, err := store.Delete(ctx, id, 1)
				if err != nil || !slices.Equal(removed, []string{id}) {
					t.Errorf("Delete(%q) = %v, %v", id, removed, err)

					return
				}
			}
		})
	}

	workers.Wait()
}

func TestStoreListsFilteredDocumentPages(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	store := newStore(t, filepath.Join(t.TempDir(), "sources.db"))

	for id, scope := range map[string]string{"c": "personal", "a": "project", "b": "personal", "x' OR 1=1 --": "scope' ?"} {
		document := newDocument(id, 1, id)
		document.Scope = scope

		if err := store.Create(ctx, document, nil); err != nil {
			t.Fatal(err)
		}
	}

	for _, test := range []struct {
		filter source.Filter
		want   []string
		nextID string
	}{
		{filter: source.Filter{Limit: 2}, want: []string{"a", "b"}, nextID: "b"},
		{filter: source.Filter{AfterID: "b"}, want: []string{"c", "x' OR 1=1 --"}},
		{filter: source.Filter{Scopes: []string{"personal"}}, want: []string{"b", "c"}},
		{filter: source.Filter{IDs: []string{"c", "a", "missing"}}, want: []string{"a", "c"}},
		{filter: source.Filter{IDs: []string{"c", "a"}, Scopes: []string{"project"}}, want: []string{"a"}},
		{filter: source.Filter{Scopes: []string{"scope' ?"}}, want: []string{"x' OR 1=1 --"}},
		{filter: source.Filter{Limit: 4}, want: []string{"a", "b", "c", "x' OR 1=1 --"}},
	} {
		page, err := store.List(ctx, test.filter)
		if err != nil {
			t.Fatal(err)
		}

		got := make([]string, 0, len(page.Documents))
		for _, document := range page.Documents {
			got = append(got, document.ID)
		}

		if !slices.Equal(got, test.want) || page.NextID != test.nextID {
			t.Fatalf("List(%+v) = %v next %q, want %v next %q", test.filter, got, page.NextID, test.want, test.nextID)
		}
	}
}

func TestStoreListsFilteredChunkPages(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	store := newStore(t, filepath.Join(t.TempDir(), "sources.db"))

	for id, chunkIDs := range map[string][]string{"first": {"a", "c"}, "second": {"b", "d"}} {
		chunks := make([]source.Chunk, len(chunkIDs))
		for position, chunkID := range chunkIDs {
			chunks[position] = source.Chunk{ID: chunkID, DocumentID: id, Scope: "project", Position: position}
		}

		if err := store.Create(ctx, newDocument(id, 1, id), chunks); err != nil {
			t.Fatal(err)
		}
	}

	for _, test := range []struct {
		filter source.ChunkFilter
		want   []string
		nextID string
	}{
		{filter: source.ChunkFilter{Limit: 3}, want: []string{"a", "b", "c"}, nextID: "c"},
		{filter: source.ChunkFilter{AfterID: "c"}, want: []string{"d"}},
		{filter: source.ChunkFilter{DocumentIDs: []string{"second"}}, want: []string{"b", "d"}},
		{filter: source.ChunkFilter{IDs: []string{"d", "a", "missing"}}, want: []string{"a", "d"}},
		{filter: source.ChunkFilter{DocumentIDs: []string{"first"}, IDs: []string{"b", "c"}}, want: []string{"c"}},
	} {
		page, err := store.Chunks(ctx, test.filter)
		if err != nil {
			t.Fatal(err)
		}

		got := make([]string, 0, len(page.Chunks))
		for _, chunk := range page.Chunks {
			got = append(got, chunk.ID)
		}

		if !slices.Equal(got, test.want) || page.NextID != test.nextID {
			t.Fatalf("Chunks(%+v) = %v next %q, want %v next %q", test.filter, got, page.NextID, test.want, test.nextID)
		}
	}
}

func TestStoreRejectsNegativeLimits(t *testing.T) {
	t.Parallel()

	store := newStore(t, filepath.Join(t.TempDir(), "sources.db"))

	if _, err := store.List(t.Context(), source.Filter{Limit: -1}); err == nil {
		t.Fatal("List(negative limit) error = nil")
	}

	if _, err := store.Chunks(t.Context(), source.ChunkFilter{Limit: -1}); err == nil {
		t.Fatal("Chunks(negative limit) error = nil")
	}
}

func newDocument(id string, version uint64, content string) source.Document {
	return source.Document{ID: id, Scope: "project", Content: content, Version: version}
}

func newStore(t *testing.T, path string) *sqlite.Store {
	t.Helper()

	store, err := sqlite.New(openDatabase(t, path))
	if err != nil {
		t.Fatal(err)
	}

	return store
}

func openDatabase(t *testing.T, path string) *sql.DB {
	t.Helper()

	dsn := url.URL{Scheme: "file", Path: filepath.ToSlash(path)}
	parameters := url.Values{}
	parameters.Add("_pragma", "busy_timeout(5000)")
	parameters.Add("_pragma", "journal_mode(WAL)")
	dsn.RawQuery = parameters.Encode()

	db, err := sql.Open("sqlite", dsn.String())
	if err != nil {
		t.Fatal(err)
	}

	db.SetMaxOpenConns(1)
	t.Cleanup(func() {
		if err := db.Close(); err != nil {
			t.Error(err)
		}
	})

	return db
}
