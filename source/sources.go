package source

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"golang.org/x/sync/semaphore"

	"github.com/vitaliipsl/crappy-memory/retrieval"
)

const (
	IngestedVersionKey  = "ingested_version"
	maxConcurrentWrites = math.MaxInt64
)

var (
	ErrRetrieverRequired = errors.New("source search requires a retriever")
	ErrIngestorRequired  = errors.New("source reconciliation requires an ingestor")
)

type SearchResult struct {
	Chunk Chunk   `json:"chunk"`
	Score float64 `json:"score"`
}

type indexer struct {
	index   retrieval.Indexer
	onError func(context.Context, error)
}

type Option func(*Sources)

func WithIndexer(index retrieval.Indexer, onError func(context.Context, error)) Option {
	return func(s *Sources) {
		s.indexers = append(s.indexers, indexer{index: index, onError: onError})
	}
}

func WithRetriever(retriever retrieval.Retriever) Option {
	return func(s *Sources) {
		s.retriever = retriever
	}
}

func WithIngestor(ingestor Ingestor, onError func(context.Context, error)) Option {
	return func(s *Sources) {
		s.ingestor = ingestor
		s.onIngestError = onError
	}
}

type Sources struct {
	writeSlots    *semaphore.Weighted
	documentLocks sync.Map

	store         Store
	chunker       Chunker
	indexers      []indexer
	retriever     retrieval.Retriever
	ingestor      Ingestor
	onIngestError func(context.Context, error)
}

func New(store Store, chunker Chunker, options ...Option) *Sources {
	s := &Sources{
		store:      store,
		chunker:    chunker,
		writeSlots: semaphore.NewWeighted(maxConcurrentWrites),
	}
	for _, option := range options {
		option(s)
	}

	return s
}

func (s *Sources) Create(ctx context.Context, scope, content string, options ...DocumentOption) (Document, error) {
	if strings.TrimSpace(scope) == "" || strings.TrimSpace(content) == "" {
		return Document{}, errors.New("source document scope and content are required")
	}

	now := time.Now().UTC()

	document := Document{
		ID:        uuid.Must(uuid.NewV7()).String(),
		Scope:     scope,
		Content:   content,
		CreatedAt: now,
		UpdatedAt: now,
		Version:   1,
	}

	if err := applyDocumentOptions(&document, options); err != nil {
		return Document{}, err
	}

	chunks, err := s.chunk(document)
	if err != nil {
		return Document{}, err
	}

	var (
		indexCallbacks []func()
		ingestErr      error
	)

	err = s.withDocumentLock(ctx, document.ID, func() error {
		if err := s.store.Create(ctx, document, chunks); err != nil {
			return err
		}

		indexCallbacks = s.indexChunks(ctx, chunks, nil)
		ingestErr = s.ingest(ctx, &document, chunks, chunks)

		return nil
	})
	if err != nil {
		return Document{}, err
	}

	s.reportErrors(ctx, indexCallbacks, ingestErr)

	return document, nil
}

func (s *Sources) Update(ctx context.Context, id string, expectedVersion uint64, content string, options ...DocumentOption) (Document, error) {
	if strings.TrimSpace(content) == "" {
		return Document{}, errors.New("source document content is required")
	}

	var (
		document       Document
		indexCallbacks []func()
		ingestErr      error
	)

	err := s.withDocumentLock(ctx, id, func() error {
		current, err := s.store.Get(ctx, id)
		if err != nil {
			return err
		}

		if err := applyDocumentOptions(&current, options); err != nil {
			return err
		}

		current.Content = content
		current.UpdatedAt = time.Now().UTC()
		current.Version = expectedVersion + 1

		chunks, err := s.chunk(current)
		if err != nil {
			return err
		}

		replaced, err := s.store.Update(ctx, current, chunks, expectedVersion)
		if err != nil {
			return err
		}

		document = current
		added, removed := changedChunks(chunks, replaced)
		indexCallbacks = s.indexChunks(ctx, added, removed)

		if s.ingestor != nil && string(document.Metadata[IngestedVersionKey]) != strconv.FormatUint(expectedVersion, 10) {
			added = chunks
		}

		ingestErr = s.ingest(ctx, &document, chunks, added)

		return nil
	})

	s.reportErrors(ctx, indexCallbacks, ingestErr)

	return document, err
}

func (s *Sources) Delete(ctx context.Context, id string, expectedVersion uint64) error {
	var (
		indexCallbacks []func()
		ingestErr      error
	)

	err := s.withDocumentLock(ctx, id, func() error {
		if s.ingestor != nil {
			document, err := s.store.Get(ctx, id)
			if err != nil {
				return err
			}

			if document.Version != expectedVersion {
				return ErrConflict
			}

			if _, found := document.Metadata[IngestedVersionKey]; found {
				document.Metadata = maps.Clone(document.Metadata)
				delete(document.Metadata, IngestedVersionKey)

				if _, err := s.store.Update(ctx, document, nil, expectedVersion); err != nil {
					return err
				}
			}

			if err := s.ingestor.Ingest(ctx, document.clone(), nil, nil); err != nil {
				ingestErr = fmt.Errorf("remove evidence for source document %q: %w", id, err)

				return ingestErr
			}
		}

		removed, err := s.store.Delete(ctx, id, expectedVersion)
		if err != nil {
			return err
		}

		indexCallbacks = s.indexChunks(ctx, nil, removed)

		return nil
	})

	s.reportErrors(ctx, indexCallbacks, ingestErr)

	return err
}

func (s *Sources) Get(ctx context.Context, id string) (Document, error) {
	return s.store.Get(ctx, id)
}

func (s *Sources) List(ctx context.Context, filter Filter) (Page, error) {
	return s.store.List(ctx, filter)
}

func (s *Sources) Search(ctx context.Context, text string, options ...retrieval.QueryOption) ([]SearchResult, error) {
	if s.retriever == nil {
		return nil, ErrRetrieverRequired
	}

	query := retrieval.NewQuery(text, options...)

	candidates, err := s.retriever.Retrieve(ctx, query)
	if err != nil {
		return nil, fmt.Errorf("retrieve source candidates: %w", err)
	}

	if len(candidates) == 0 {
		return []SearchResult{}, nil
	}

	chunks, err := s.loadCandidates(ctx, candidates)
	if err != nil {
		return nil, err
	}

	results := make([]SearchResult, 0, len(candidates))
	for _, candidate := range candidates {
		chunk, found := chunks[candidate.ID]
		if !found || !query.MatchesFilters(chunk.ID, chunk.Scope) {
			continue
		}

		delete(chunks, candidate.ID)
		results = append(results, SearchResult{
			Chunk: chunk,
			Score: candidate.Score,
		})
	}

	return results, nil
}

func (s *Sources) Reconcile(ctx context.Context) error {
	if s.ingestor == nil {
		return ErrIngestorRequired
	}

	if err := s.writeSlots.Acquire(ctx, maxConcurrentWrites); err != nil {
		return err
	}
	defer s.writeSlots.Release(maxConcurrentWrites)

	var (
		failures []error
		filter   Filter
	)

	for {
		page, err := s.store.List(ctx, filter)
		if err != nil {
			return errors.Join(append(failures, err)...)
		}

		for _, document := range page.Documents {
			if err := ctx.Err(); err != nil {
				return errors.Join(append(failures, err)...)
			}

			if err := s.reconcileDocument(ctx, document); err != nil {
				failures = append(failures, err)
			}
		}

		if page.NextID == "" {
			return errors.Join(failures...)
		}

		filter.AfterID = page.NextID
	}
}

func (s *Sources) chunk(document Document) ([]Chunk, error) {
	passages, err := s.chunker.Chunk(document.Content)
	if err != nil {
		return nil, fmt.Errorf("chunk source document %q: %w", document.ID, err)
	}

	return newChunks(document, passages), nil
}

func (s *Sources) indexChunks(ctx context.Context, added []Chunk, removed []string) []func() {
	var callbacks []func()

	for _, chunk := range added {
		for _, indexer := range s.indexers {
			if err := indexer.index.Upsert(ctx, item(chunk)); err != nil && indexer.onError != nil {
				failure := fmt.Errorf("index chunk %q of document %q in %T: %w", chunk.ID, chunk.DocumentID, indexer.index, err)

				callbacks = append(callbacks, func() { indexer.onError(ctx, failure) })
			}
		}
	}

	for _, id := range removed {
		for _, indexer := range s.indexers {
			if err := indexer.index.Remove(ctx, id); err != nil && indexer.onError != nil {
				failure := fmt.Errorf("remove chunk %q from %T: %w", id, indexer.index, err)

				callbacks = append(callbacks, func() { indexer.onError(ctx, failure) })
			}
		}
	}

	return callbacks
}

func (s *Sources) loadCandidates(ctx context.Context, candidates []retrieval.Candidate) (map[string]Chunk, error) {
	ids := make([]string, len(candidates))
	for position, candidate := range candidates {
		ids[position] = candidate.ID
	}

	page, err := s.store.Chunks(ctx, ChunkFilter{IDs: ids, Limit: len(ids)})
	if err != nil {
		return nil, fmt.Errorf("load source candidates: %w", err)
	}

	chunks := make(map[string]Chunk, len(page.Chunks))
	for _, chunk := range page.Chunks {
		chunks[chunk.ID] = chunk
	}

	return chunks, nil
}

func (s *Sources) reconcileDocument(ctx context.Context, document Document) error {
	if string(document.Metadata[IngestedVersionKey]) == strconv.FormatUint(document.Version, 10) {
		return nil
	}

	chunks, err := s.loadChunks(ctx, document.ID)
	if err != nil {
		return err
	}

	return s.ingest(ctx, &document, chunks, chunks)
}

func (s *Sources) loadChunks(ctx context.Context, id string) ([]Chunk, error) {
	var chunks []Chunk

	filter := ChunkFilter{
		DocumentIDs: []string{id},
	}
	for {
		page, err := s.store.Chunks(ctx, filter)
		if err != nil {
			return nil, fmt.Errorf("load chunks for source document %q: %w", id, err)
		}

		chunks = append(chunks, page.Chunks...)
		if page.NextID == "" {
			break
		}

		filter.AfterID = page.NextID
	}

	slices.SortFunc(chunks, func(a, b Chunk) int { return cmp.Compare(a.Position, b.Position) })

	return chunks, nil
}

func (s *Sources) ingest(ctx context.Context, document *Document, chunks, added []Chunk) error {
	if s.ingestor == nil {
		return nil
	}

	if err := s.ingestor.Ingest(ctx, document.clone(), chunks, added); err != nil {
		return fmt.Errorf("ingest source document %q at version %d: %w", document.ID, document.Version, err)
	}

	completed := *document
	completed.Metadata = make(map[string]json.RawMessage, len(document.Metadata)+1)
	maps.Copy(completed.Metadata, document.Metadata)
	completed.Metadata[IngestedVersionKey] = json.RawMessage(strconv.FormatUint(document.Version, 10))

	if _, err := s.store.Update(ctx, completed, nil, document.Version); err != nil {
		return fmt.Errorf("record ingestion of source document %q at version %d: %w", document.ID, document.Version, err)
	}

	*document = completed

	return nil
}

func (s *Sources) withDocumentLock(ctx context.Context, documentID string, run func() error) error {
	done := make(chan struct{})
	for {
		active, busy := s.documentLocks.LoadOrStore(documentID, done)
		if !busy {
			defer close(done)
			defer s.documentLocks.Delete(documentID)

			if err := s.writeSlots.Acquire(ctx, 1); err != nil {
				return err
			}
			defer s.writeSlots.Release(1)

			return run()
		}

		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-active.(chan struct{}):
		}
	}
}

func (s *Sources) reportErrors(ctx context.Context, indexCallbacks []func(), ingestErr error) {
	for _, report := range indexCallbacks {
		report()
	}

	if ingestErr != nil && s.onIngestError != nil {
		s.onIngestError(ctx, ingestErr)
	}
}

func changedChunks(chunks []Chunk, replaced []string) ([]Chunk, []string) {
	previous := make(map[string]bool, len(replaced))
	for _, id := range replaced {
		previous[id] = true
	}

	var added []Chunk

	for _, chunk := range chunks {
		if !previous[chunk.ID] {
			added = append(added, chunk)
		}

		delete(previous, chunk.ID)
	}

	return added, slices.Collect(maps.Keys(previous))
}
