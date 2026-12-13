package source_test

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/vitaliipsl/crappy-memory/retrieval"
	"github.com/vitaliipsl/crappy-memory/source"
)

func TestSourcesCreateStoresAndIndexesChunks(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	store := newFakeStore()
	index := newRecordingIndex()
	sources := newSources(store, source.WithIndexer(index, failOnError(t)))

	document, err := sources.Create(ctx, "project", "alpha\n\nbeta", source.WithMetadata("path", "notes.md"))
	if err != nil {
		t.Fatal(err)
	}

	if document.ID == "" || document.Scope != "project" || document.Content != "alpha\n\nbeta" || string(document.Metadata["path"]) != `"notes.md"` {
		t.Fatalf("document = %+v", document)
	}

	if document.Version != 1 || document.CreatedAt.Location() != time.UTC || document.UpdatedAt != document.CreatedAt {
		t.Fatalf("document bookkeeping = %+v", document)
	}

	stored, err := sources.Get(ctx, document.ID)
	if err != nil || !reflect.DeepEqual(stored, document) {
		t.Fatalf("Get() = %+v, %v", stored, err)
	}

	chunks := store.documentChunks(document.ID)
	if len(chunks) != 2 {
		t.Fatalf("stored chunks = %+v", chunks)
	}

	for position, content := range []string{"alpha", "beta"} {
		chunk := chunks[position]
		if chunk.ID == "" || chunk.DocumentID != document.ID || chunk.Scope != "project" || chunk.Position != position || chunk.Content != content || chunk.Location != fmt.Sprintf("part %d", position+1) {
			t.Fatalf("chunk %d = %+v", position, chunk)
		}

		want := retrieval.Item{ID: chunk.ID, Scope: "project", Version: 1, Text: content}
		if got := index.item(chunk.ID); got != want {
			t.Fatalf("indexed item = %+v, want %+v", got, want)
		}
	}
}

func TestSourcesCreateRejectsInvalidDocumentsWithoutWriting(t *testing.T) {
	t.Parallel()

	failure := errors.New("unreadable")
	store := newFakeStore()
	index := newRecordingIndex()
	sources := newSources(store, source.WithIndexer(index, failOnError(t)))

	for _, test := range []struct {
		scope, content string
		options        []source.DocumentOption
	}{
		{scope: " ", content: "alpha"},
		{scope: "project", content: "\n"},
		{scope: "project", content: "alpha", options: []source.DocumentOption{source.WithMetadata("bad", func() {})}},
	} {
		if _, err := sources.Create(t.Context(), test.scope, test.content, test.options...); err == nil {
			t.Fatalf("Create(%q, %q) error = nil", test.scope, test.content)
		}
	}

	broken := source.New(store, paragraphChunker{id: "broken", err: failure}, source.WithIndexer(index, failOnError(t)))
	if _, err := broken.Create(t.Context(), "project", "alpha"); !errors.Is(err, failure) {
		t.Fatalf("Create(chunker failure) error = %v, want %v", err, failure)
	}

	if store.writeCount() != 0 || len(index.upserted()) != 0 {
		t.Fatalf("writes = %d, upserts = %v, want nothing written", store.writeCount(), index.upserted())
	}
}

func TestSourcesUpdateReindexesOnlyChangedPassages(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	store := newFakeStore()
	index := newRecordingIndex()
	sources := newSources(store, source.WithIndexer(index, failOnError(t)))

	original, err := sources.Create(ctx, "project", "alpha\n\nbeta", source.WithMetadata("path", "notes.md"))
	if err != nil {
		t.Fatal(err)
	}

	before := chunkIDs(store.documentChunks(original.ID))

	edited, err := sources.Update(ctx, original.ID, original.Version, "alpha\n\ngamma\n\nbeta")
	if err != nil {
		t.Fatal(err)
	}

	if edited.Version != 2 || edited.CreatedAt != original.CreatedAt || edited.UpdatedAt.Before(original.UpdatedAt) || !reflect.DeepEqual(edited.Metadata, original.Metadata) {
		t.Fatalf("edited = %+v, original = %+v", edited, original)
	}

	after := store.documentChunks(original.ID)
	if after[0].ID != before[0] || after[2].ID != before[1] || after[2].Position != 2 || after[2].Location != "part 3" {
		t.Fatalf("chunks after inserting a passage = %+v, want unchanged passages to keep their IDs", after)
	}

	if upserts := index.upserted(); len(upserts) != 3 || upserts[2] != after[1].ID || len(index.removed()) != 0 {
		t.Fatalf("upserts = %v, removes = %v, want only the inserted passage indexed", upserts, index.removed())
	}

	if _, err := sources.Update(ctx, original.ID, edited.Version, "alpha"); err != nil {
		t.Fatal(err)
	}

	if removes := index.removed(); !sameIDs(removes, []string{after[1].ID, after[2].ID}) || !sameIDs(index.ids(), []string{before[0]}) {
		t.Fatalf("removes = %v, indexed = %v, want dropped passages removed", removes, index.ids())
	}
}

func TestSourcesUpdateRejectsStaleVersionsWithoutIndexing(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	index := newRecordingIndex()
	sources := newSources(newFakeStore(), source.WithIndexer(index, failOnError(t)))

	document, err := sources.Create(ctx, "project", "alpha")
	if err != nil {
		t.Fatal(err)
	}

	if _, err := sources.Update(ctx, document.ID, document.Version+1, "beta"); !errors.Is(err, source.ErrConflict) {
		t.Fatalf("Update(stale version) error = %v, want ErrConflict", err)
	}

	if _, err := sources.Update(ctx, "missing", 1, "beta"); !errors.Is(err, source.ErrNotFound) {
		t.Fatalf("Update(missing) error = %v, want ErrNotFound", err)
	}

	if _, err := sources.Update(ctx, document.ID, document.Version, " "); err == nil {
		t.Fatal("Update(blank content) error = nil")
	}

	if len(index.upserted()) != 1 || len(index.removed()) != 0 {
		t.Fatalf("upserts = %v, removes = %v, want only the created passage indexed", index.upserted(), index.removed())
	}
}

func TestSourcesUpdateRechunksWithTheCurrentChunker(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	store := newFakeStore()
	index := newRecordingIndex()

	document, err := newSources(store, source.WithIndexer(index, failOnError(t))).Create(ctx, "project", "alpha\n\nbeta")
	if err != nil {
		t.Fatal(err)
	}

	stale := chunkIDs(store.documentChunks(document.ID))

	if _, err := source.New(store, wholeChunker{}, source.WithIndexer(index, failOnError(t))).Update(ctx, document.ID, document.Version, document.Content); err != nil {
		t.Fatal(err)
	}

	chunks := store.documentChunks(document.ID)
	if len(chunks) != 1 || chunks[0].Content != "alpha\n\nbeta" || !index.contains(chunks[0].ID) || slices.ContainsFunc(stale, index.contains) {
		t.Fatalf("rechunked chunks = %+v, indexed = %v", chunks, index.ids())
	}
}

func TestSourcesChunkIDsDependOnDocumentAndRepetition(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	store := newFakeStore()
	sources := newSources(store)

	var ids [][]string

	for range 2 {
		document, err := sources.Create(ctx, "project", "same\n\nsame")
		if err != nil {
			t.Fatal(err)
		}

		ids = append(ids, chunkIDs(store.documentChunks(document.ID)))
	}

	first, second := ids[0], ids[1]
	if first[0] == first[1] || slices.Contains(second, first[0]) || slices.Contains(second, first[1]) {
		t.Fatalf("chunk IDs = %v and %v, want repeats and documents to differ", first, second)
	}
}

func TestSourcesReportsIndexErrorsWithoutFailingWrites(t *testing.T) {
	t.Parallel()

	failure := errors.New("index unavailable")
	index := newRecordingIndex()
	index.fail(failure)

	var reported []error

	store := newFakeStore()
	sources := newSources(store,
		source.WithIndexer(index, nil),
		source.WithIngestor(newRecordingIngestor(store, failure), nil),
		source.WithIndexer(index, func(_ context.Context, err error) {
			reported = append(reported, err)
		}),
	)

	document, err := sources.Create(t.Context(), "project", "alpha\n\nbeta")
	if err != nil {
		t.Fatal(err)
	}

	if len(reported) != 2 || !errors.Is(reported[0], failure) || len(store.documentChunks(document.ID)) != 2 {
		t.Fatalf("reported = %v, stored = %+v", reported, store.documentChunks(document.ID))
	}

	if err := sources.Delete(t.Context(), document.ID, document.Version); err != nil {
		t.Fatal(err)
	}

	if len(reported) != 4 || !errors.Is(reported[2], failure) || len(store.documentChunks(document.ID)) != 0 {
		t.Fatalf("after delete, reported = %v, stored = %+v", reported, store.documentChunks(document.ID))
	}
}

func TestSourcesDeleteRemovesChunksFromIndexes(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	index := newRecordingIndex()
	sources := newSources(newFakeStore(), source.WithIndexer(index, failOnError(t)))

	deleted, err := sources.Create(ctx, "project", "deleted\n\npassage")
	if err != nil {
		t.Fatal(err)
	}

	if _, err := sources.Create(ctx, "project", "kept\n\npassage"); err != nil {
		t.Fatal(err)
	}

	if err := sources.Delete(ctx, deleted.ID, deleted.Version+1); !errors.Is(err, source.ErrConflict) {
		t.Fatalf("Delete(stale version) error = %v, want ErrConflict", err)
	}

	if err := sources.Delete(ctx, deleted.ID, deleted.Version); err != nil {
		t.Fatal(err)
	}

	if _, err := sources.Get(ctx, deleted.ID); !errors.Is(err, source.ErrNotFound) {
		t.Fatalf("Get(deleted) error = %v, want ErrNotFound", err)
	}

	if len(index.ids()) != 2 || len(index.removed()) != 2 {
		t.Fatalf("indexed = %v, removed = %v, want only the kept document indexed", index.ids(), index.removed())
	}

	if err := sources.Delete(ctx, deleted.ID, deleted.Version); !errors.Is(err, source.ErrNotFound) {
		t.Fatalf("Delete(deleted) error = %v, want ErrNotFound", err)
	}
}

func TestSourcesIngestsCreatedDocumentsAfterStoringThem(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	store := newFakeStore()
	ingestor := newRecordingIngestor(store, nil)
	sources := newSources(store, source.WithIngestor(ingestor, failOnError(t)))

	document, err := sources.Create(ctx, "project", "alpha\n\nbeta")
	if err != nil {
		t.Fatal(err)
	}

	chunks := chunkIDs(store.documentChunks(document.ID))

	want := []ingestion{{document: document, chunks: chunks, added: chunks, stored: true}}
	if got := ingestor.ingested(); !reflect.DeepEqual(got, want) {
		t.Fatalf("ingested = %+v, want %+v", got, want)
	}
}

func TestSourcesIngestsEveryUpdateWithThePassagesItAdded(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	store := newFakeStore()
	ingestor := newRecordingIngestor(store, nil)
	sources := newSources(store, source.WithIngestor(ingestor, failOnError(t)))

	created, err := sources.Create(ctx, "project", "alpha\n\nbeta")
	if err != nil {
		t.Fatal(err)
	}

	edited, err := sources.Update(ctx, created.ID, created.Version, "alpha\n\ngamma\n\nbeta")
	if err != nil {
		t.Fatal(err)
	}

	chunks := chunkIDs(store.documentChunks(edited.ID))

	shortened, err := sources.Update(ctx, edited.ID, edited.Version, "alpha\n\ngamma")
	if err != nil {
		t.Fatal(err)
	}

	ingested := ingestor.ingested()
	if len(ingested) != 3 || ingested[1].document.Version != edited.Version || !ingested[1].stored {
		t.Fatalf("ingested = %+v, want the created document and both edits", ingested)
	}

	if !slices.Equal(ingested[1].chunks, chunks) {
		t.Fatalf("ingested chunks = %q, want every current chunk %q", ingested[1].chunks, chunks)
	}

	if added := ingested[1].added; len(added) != 1 || slices.Contains(ingested[0].chunks, added[0]) {
		t.Fatalf("ingested added chunks = %q, want only the passage the edit added", added)
	}

	if last := ingested[2]; last.document.Version != shortened.Version || !last.stored || len(last.chunks) != 2 || len(last.added) != 0 {
		t.Fatalf("ingested shortened document = %+v, want its chunks without added passages", last)
	}
}

func TestSourcesIngestsDeletedDocumentsWithoutChunks(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	store := newFakeStore()
	ingestor := newRecordingIngestor(store, nil)
	sources := newSources(store, source.WithIngestor(ingestor, failOnError(t)))

	document, err := sources.Create(ctx, "project", "alpha")
	if err != nil {
		t.Fatal(err)
	}

	if err := sources.Delete(ctx, document.ID, document.Version+1); !errors.Is(err, source.ErrConflict) {
		t.Fatalf("Delete(stale version) error = %v, want ErrConflict", err)
	}

	if err := sources.Delete(ctx, document.ID, document.Version); err != nil {
		t.Fatal(err)
	}

	ingested := ingestor.ingested()
	if len(ingested) != 2 || !reflect.DeepEqual(ingested[1].document, document) || ingested[1].stored || len(ingested[1].chunks) != 0 || len(ingested[1].added) != 0 {
		t.Fatalf("ingested = %+v, want the deleted document without chunks after its deletion", ingested)
	}
}

func TestSourcesReportsIngestErrorsWithoutFailingWrites(t *testing.T) {
	t.Parallel()

	failure := errors.New("model unavailable")
	store := newFakeStore()

	var reported []error

	sources := newSources(store, source.WithIngestor(newRecordingIngestor(store, failure), func(_ context.Context, err error) {
		reported = append(reported, err)
	}))

	document, err := sources.Create(t.Context(), "project", "alpha")
	if err != nil {
		t.Fatal(err)
	}

	if _, err := sources.Get(t.Context(), document.ID); err != nil || len(reported) != 1 || !errors.Is(reported[0], failure) {
		t.Fatalf("Get() error = %v, reported = %v, want the stored document and one ingest error", err, reported)
	}

	if err := sources.Delete(t.Context(), document.ID, document.Version); err != nil || len(reported) != 2 || !errors.Is(reported[1], failure) {
		t.Fatalf("Delete() error = %v, reported = %v, want the deletion and a second ingest error", err, reported)
	}
}

func TestSourcesListsDocuments(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	sources := newSources(newFakeStore())

	var created []string

	for _, content := range []string{"first", "second"} {
		document, err := sources.Create(ctx, "project", content)
		if err != nil {
			t.Fatal(err)
		}

		created = append(created, document.ID)
	}

	page, err := sources.List(ctx, source.Filter{})
	if err != nil || len(page.Documents) != 2 || page.Documents[0].ID != created[0] {
		t.Fatalf("List() = %+v, %v, want documents in creation order", page, err)
	}
}

func TestSourcesSearchRequiresRetriever(t *testing.T) {
	t.Parallel()

	if _, err := newSources(newFakeStore()).Search(t.Context(), "alpha"); !errors.Is(err, source.ErrRetrieverRequired) {
		t.Fatalf("Search() error = %v, want ErrRetrieverRequired", err)
	}
}

func TestSourcesSearchResolvesCandidatesWithOneStoreRead(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	store := newFakeStore()

	var candidates []retrieval.Candidate

	retriever := retrieverFunc(func(context.Context, retrieval.Query) ([]retrieval.Candidate, error) {
		return candidates, nil
	})
	sources := newSources(store, source.WithRetriever(retriever))

	projectDocument, err := sources.Create(ctx, "project", "project notes")
	if err != nil {
		t.Fatal(err)
	}

	personalDocument, err := sources.Create(ctx, "personal", "personal notes")
	if err != nil {
		t.Fatal(err)
	}

	project, personal := store.documentChunks(projectDocument.ID)[0], store.documentChunks(personalDocument.ID)[0]
	candidates = []retrieval.Candidate{
		{ID: project.ID, Version: 1, Score: 3},
		{ID: "deleted", Version: 1, Score: 2},
		{ID: personal.ID, Version: 1, Score: 1.5},
		{ID: project.ID, Version: 1, Score: 1},
	}
	reads := store.chunkReadCount()

	results, err := sources.Search(ctx, "notes", retrieval.WithScopes("project"))
	if err != nil {
		t.Fatal(err)
	}

	if len(results) != 1 || results[0].Chunk != project || results[0].Score != 3 {
		t.Fatalf("results = %+v, want the project chunk once", results)
	}

	if store.chunkReadCount()-reads != 1 {
		t.Fatalf("store chunk reads = %d, want 1", store.chunkReadCount()-reads)
	}
}

func TestSourcesSearchWithoutCandidatesSkipsStore(t *testing.T) {
	t.Parallel()

	store := newFakeStore()
	sources := newSources(store, source.WithRetriever(retrieverFunc(func(context.Context, retrieval.Query) ([]retrieval.Candidate, error) {
		return nil, nil
	})))

	results, err := sources.Search(t.Context(), "alpha")
	if err != nil || results == nil || len(results) != 0 || store.chunkReadCount() != 0 {
		t.Fatalf("Search() = %#v, %v, chunk reads = %d", results, err, store.chunkReadCount())
	}
}

func TestSourcesSearchPropagatesFailures(t *testing.T) {
	t.Parallel()

	failure := errors.New("unavailable")

	failing := newSources(newFakeStore(), source.WithRetriever(retrieverFunc(func(context.Context, retrieval.Query) ([]retrieval.Candidate, error) {
		return nil, failure
	})))
	if _, err := failing.Search(t.Context(), "alpha"); !errors.Is(err, failure) {
		t.Fatalf("Search(retriever failure) error = %v, want %v", err, failure)
	}

	store := newFakeStore()
	store.failChunks(failure)

	unreadable := newSources(store, source.WithRetriever(retrieverFunc(func(context.Context, retrieval.Query) ([]retrieval.Candidate, error) {
		return []retrieval.Candidate{{ID: "a", Score: 1}}, nil
	})))
	if results, err := unreadable.Search(t.Context(), "alpha"); !errors.Is(err, failure) || results != nil {
		t.Fatalf("Search(store failure) = %+v, %v, want %v without results", results, err, failure)
	}
}

func TestSourcesSerializesIndexUpdatesOfOneDocument(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	store := newFakeStore()
	index := newRecordingIndex()
	sources := newSources(store, source.WithIndexer(index, failOnError(t)))

	document, err := sources.Create(ctx, "project", "shared\n\nold")
	if err != nil {
		t.Fatal(err)
	}

	restored := make(chan error, 1)

	index.beforeFirstRemove(func() {
		go func() {
			_, err := sources.Update(ctx, document.ID, 2, "shared\n\nold")
			restored <- err
		}()

		select {
		case err := <-restored:
			restored <- err
		case <-time.After(100 * time.Millisecond):
		}
	})

	if _, err := sources.Update(ctx, document.ID, 1, "shared"); err != nil {
		t.Fatal(err)
	}

	if err := <-restored; err != nil {
		t.Fatal(err)
	}

	if stored := chunkIDs(store.documentChunks(document.ID)); !sameIDs(index.ids(), stored) {
		t.Fatalf("indexed = %v, stored = %v, want the index to match the last write", index.ids(), stored)
	}
}

func newSources(store source.Store, options ...source.Option) *source.Sources {
	return source.New(store, paragraphChunker{id: "paragraphs/v1"}, options...)
}

func failOnError(t *testing.T) func(context.Context, error) {
	t.Helper()

	return func(_ context.Context, err error) {
		t.Errorf("unexpected error: %v", err)
	}
}

func chunkIDs(chunks []source.Chunk) []string {
	ids := make([]string, len(chunks))
	for position, chunk := range chunks {
		ids[position] = chunk.ID
	}

	return ids
}

func sameIDs(got, want []string) bool {
	return slices.Equal(slices.Sorted(slices.Values(got)), slices.Sorted(slices.Values(want)))
}

type paragraphChunker struct {
	id  string
	err error
}

func (c paragraphChunker) ID() string {
	return c.id
}

func (c paragraphChunker) Chunk(content string) ([]source.Passage, error) {
	if c.err != nil {
		return nil, c.err
	}

	var passages []source.Passage

	for position, text := range strings.Split(content, "\n\n") {
		passages = append(passages, source.Passage{Content: text, Location: fmt.Sprintf("part %d", position+1)})
	}

	return passages, nil
}

type wholeChunker struct{}

func (wholeChunker) ID() string {
	return "whole/v1"
}

func (wholeChunker) Chunk(content string) ([]source.Passage, error) {
	return []source.Passage{{Content: content, Location: "whole"}}, nil
}

type retrieverFunc func(context.Context, retrieval.Query) ([]retrieval.Candidate, error)

func (f retrieverFunc) Retrieve(ctx context.Context, query retrieval.Query) ([]retrieval.Candidate, error) {
	return f(ctx, query)
}

type recordingIndex struct {
	mu           sync.Mutex
	items        map[string]retrieval.Item
	upserts      []string
	removes      []string
	err          error
	beforeRemove func()
}

func newRecordingIndex() *recordingIndex {
	return &recordingIndex{items: make(map[string]retrieval.Item)}
}

func (i *recordingIndex) Upsert(_ context.Context, item retrieval.Item) error {
	i.mu.Lock()
	defer i.mu.Unlock()

	if i.err != nil {
		return i.err
	}

	i.items[item.ID] = item
	i.upserts = append(i.upserts, item.ID)

	return nil
}

func (i *recordingIndex) Remove(_ context.Context, id string) error {
	i.mu.Lock()
	hook := i.beforeRemove
	i.beforeRemove = nil
	i.mu.Unlock()

	if hook != nil {
		hook()
	}

	i.mu.Lock()
	defer i.mu.Unlock()

	if i.err != nil {
		return i.err
	}

	delete(i.items, id)
	i.removes = append(i.removes, id)

	return nil
}

func (i *recordingIndex) beforeFirstRemove(hook func()) {
	i.mu.Lock()
	defer i.mu.Unlock()

	i.beforeRemove = hook
}

func (i *recordingIndex) fail(err error) {
	i.mu.Lock()
	defer i.mu.Unlock()

	i.err = err
}

func (i *recordingIndex) item(id string) retrieval.Item {
	i.mu.Lock()
	defer i.mu.Unlock()

	return i.items[id]
}

func (i *recordingIndex) contains(id string) bool {
	i.mu.Lock()
	defer i.mu.Unlock()

	_, found := i.items[id]

	return found
}

func (i *recordingIndex) ids() []string {
	i.mu.Lock()
	defer i.mu.Unlock()

	return slices.Sorted(maps.Keys(i.items))
}

func (i *recordingIndex) upserted() []string {
	i.mu.Lock()
	defer i.mu.Unlock()

	return slices.Clone(i.upserts)
}

func (i *recordingIndex) removed() []string {
	i.mu.Lock()
	defer i.mu.Unlock()

	return slices.Clone(i.removes)
}

type ingestion struct {
	document source.Document
	chunks   []string
	added    []string
	stored   bool
}

type recordingIngestor struct {
	mu         sync.Mutex
	store      source.Store
	ingestions []ingestion
	err        error
}

func newRecordingIngestor(store source.Store, err error) *recordingIngestor {
	return &recordingIngestor{store: store, err: err}
}

func (i *recordingIngestor) Ingest(ctx context.Context, document source.Document, chunks, added []source.Chunk) error {
	stored, err := i.store.Get(ctx, document.ID)

	i.mu.Lock()
	defer i.mu.Unlock()

	i.ingestions = append(i.ingestions, ingestion{
		document: document,
		chunks:   chunkIDs(chunks),
		added:    chunkIDs(added),
		stored:   err == nil && stored.Version == document.Version,
	})

	return i.err
}

func (i *recordingIngestor) ingested() []ingestion {
	i.mu.Lock()
	defer i.mu.Unlock()

	return slices.Clone(i.ingestions)
}

type fakeStore struct {
	mu         sync.Mutex
	documents  map[string]source.Document
	chunks     map[string][]source.Chunk
	writes     int
	chunkReads int
	chunksErr  error
}

func newFakeStore() *fakeStore {
	return &fakeStore{
		documents: make(map[string]source.Document),
		chunks:    make(map[string][]source.Chunk),
	}
}

func (s *fakeStore) Get(_ context.Context, id string) (source.Document, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	document, found := s.documents[id]
	if !found {
		return source.Document{}, source.ErrNotFound
	}

	return document, nil
}

func (s *fakeStore) List(_ context.Context, filter source.Filter) (source.Page, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	limit := cmp.Or(filter.Limit, source.DefaultPageSize)

	page := source.Page{Documents: []source.Document{}}
	for _, id := range slices.Sorted(maps.Keys(s.documents)) {
		document := s.documents[id]
		if id <= filter.AfterID || !matches(filter.Scopes, document.Scope) || !matches(filter.IDs, id) {
			continue
		}

		if len(page.Documents) == limit {
			page.NextID = page.Documents[limit-1].ID

			break
		}

		page.Documents = append(page.Documents, document)
	}

	return page, nil
}

func (s *fakeStore) Create(_ context.Context, document source.Document, chunks []source.Chunk) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	if _, found := s.documents[document.ID]; found {
		return source.ErrAlreadyExists
	}

	s.writes++
	s.documents[document.ID] = document
	s.chunks[document.ID] = slices.Clone(chunks)

	return nil
}

func (s *fakeStore) Update(_ context.Context, document source.Document, chunks []source.Chunk, expectedVersion uint64) ([]string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if err := s.checkVersion(document.ID, expectedVersion); err != nil {
		return nil, err
	}

	replaced := chunkIDs(s.chunks[document.ID])

	s.writes++
	s.documents[document.ID] = document
	s.chunks[document.ID] = slices.Clone(chunks)

	return replaced, nil
}

func (s *fakeStore) Delete(_ context.Context, id string, expectedVersion uint64) ([]string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if err := s.checkVersion(id, expectedVersion); err != nil {
		return nil, err
	}

	removed := chunkIDs(s.chunks[id])

	delete(s.documents, id)
	delete(s.chunks, id)

	return removed, nil
}

func (s *fakeStore) Chunks(_ context.Context, filter source.ChunkFilter) (source.ChunkPage, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.chunkReads++
	if s.chunksErr != nil {
		return source.ChunkPage{}, s.chunksErr
	}

	var all []source.Chunk
	for _, chunks := range s.chunks {
		all = append(all, chunks...)
	}

	slices.SortFunc(all, func(a, b source.Chunk) int {
		return strings.Compare(a.ID, b.ID)
	})

	limit := cmp.Or(filter.Limit, source.DefaultPageSize)

	page := source.ChunkPage{Chunks: []source.Chunk{}}
	for _, chunk := range all {
		if chunk.ID <= filter.AfterID || !matches(filter.DocumentIDs, chunk.DocumentID) || !matches(filter.IDs, chunk.ID) {
			continue
		}

		if len(page.Chunks) == limit {
			page.NextID = page.Chunks[limit-1].ID

			break
		}

		page.Chunks = append(page.Chunks, chunk)
	}

	return page, nil
}

func (s *fakeStore) checkVersion(id string, expectedVersion uint64) error {
	document, found := s.documents[id]
	if !found {
		return source.ErrNotFound
	}

	if document.Version != expectedVersion {
		return source.ErrConflict
	}

	return nil
}

func (s *fakeStore) documentChunks(id string) []source.Chunk {
	s.mu.Lock()
	defer s.mu.Unlock()

	return slices.Clone(s.chunks[id])
}

func (s *fakeStore) writeCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()

	return s.writes
}

func (s *fakeStore) chunkReadCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()

	return s.chunkReads
}

func (s *fakeStore) failChunks(err error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.chunksErr = err
}

func matches(allowed []string, value string) bool {
	return len(allowed) == 0 || slices.Contains(allowed, value)
}
