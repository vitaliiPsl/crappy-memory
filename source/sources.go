package source

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/vitaliipsl/crappy-memory/retrieval"
)

var ErrRetrieverRequired = errors.New("source search requires a retriever")

type SearchResult struct {
	Chunk Chunk   `json:"chunk"`
	Score float64 `json:"score"`
}

type Sources struct {
	writes        sync.Mutex
	store         Store
	chunker       Chunker
	indexers      []indexer
	retriever     retrieval.Retriever
	ingestor      Ingestor
	onIngestError func(context.Context, error)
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

func New(store Store, chunker Chunker, options ...Option) *Sources {
	s := &Sources{store: store, chunker: chunker}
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

	if err := s.create(ctx, document, chunks); err != nil {
		return Document{}, err
	}

	s.ingest(ctx, document, chunks, chunks)

	return document, nil
}

func (s *Sources) Update(ctx context.Context, id string, expectedVersion uint64, content string, options ...DocumentOption) (Document, error) {
	if strings.TrimSpace(content) == "" {
		return Document{}, errors.New("source document content is required")
	}

	document, chunks, added, err := s.update(ctx, id, expectedVersion, content, options)
	if err != nil {
		return Document{}, err
	}

	s.ingest(ctx, document, chunks, added)

	return document, nil
}

func (s *Sources) Delete(ctx context.Context, id string, expectedVersion uint64) error {
	document, err := s.delete(ctx, id, expectedVersion)
	if err != nil {
		return err
	}

	s.ingest(ctx, document, nil, nil)

	return nil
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

	chunks, err := s.load(ctx, candidates)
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

func (s *Sources) load(ctx context.Context, candidates []retrieval.Candidate) (map[string]Chunk, error) {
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

func (s *Sources) create(ctx context.Context, document Document, chunks []Chunk) error {
	s.writes.Lock()
	defer s.writes.Unlock()

	if err := s.store.Create(ctx, document, chunks); err != nil {
		return err
	}

	for _, chunk := range chunks {
		s.upsert(ctx, chunk)
	}

	return nil
}

func (s *Sources) update(ctx context.Context, id string, expectedVersion uint64, content string, options []DocumentOption) (Document, []Chunk, []Chunk, error) {
	s.writes.Lock()
	defer s.writes.Unlock()

	document, err := s.store.Get(ctx, id)
	if err != nil {
		return Document{}, nil, nil, err
	}

	if err := applyDocumentOptions(&document, options); err != nil {
		return Document{}, nil, nil, err
	}

	document.Content = content
	document.UpdatedAt = time.Now().UTC()
	document.Version = expectedVersion + 1

	chunks, err := s.chunk(document)
	if err != nil {
		return Document{}, nil, nil, err
	}

	replaced, err := s.store.Update(ctx, document, chunks, expectedVersion)
	if err != nil {
		return Document{}, nil, nil, err
	}

	return document, chunks, s.reindex(ctx, chunks, replaced), nil
}

func (s *Sources) delete(ctx context.Context, id string, expectedVersion uint64) (Document, error) {
	s.writes.Lock()
	defer s.writes.Unlock()

	document, err := s.store.Get(ctx, id)
	if err != nil {
		return Document{}, err
	}

	removed, err := s.store.Delete(ctx, id, expectedVersion)
	if err != nil {
		return Document{}, err
	}

	for _, chunkID := range removed {
		s.remove(ctx, chunkID)
	}

	return document, nil
}

func (s *Sources) chunk(document Document) ([]Chunk, error) {
	passages, err := s.chunker.Chunk(document.Content)
	if err != nil {
		return nil, fmt.Errorf("chunk source document %q: %w", document.ID, err)
	}

	return newChunks(document, passages), nil
}

func (s *Sources) reindex(ctx context.Context, chunks []Chunk, replaced []string) []Chunk {
	previous := make(map[string]bool, len(replaced))
	for _, id := range replaced {
		previous[id] = true
	}

	var added []Chunk

	for _, chunk := range chunks {
		if !previous[chunk.ID] {
			s.upsert(ctx, chunk)
			added = append(added, chunk)
		}

		delete(previous, chunk.ID)
	}

	for id := range previous {
		s.remove(ctx, id)
	}

	return added
}

func (s *Sources) ingest(ctx context.Context, document Document, chunks, added []Chunk) {
	if s.ingestor == nil {
		return
	}

	if err := s.ingestor.Ingest(ctx, document, chunks, added); err != nil && s.onIngestError != nil {
		s.onIngestError(ctx, fmt.Errorf("ingest source document %q at version %d: %w", document.ID, document.Version, err))
	}
}

func (s *Sources) upsert(ctx context.Context, chunk Chunk) {
	for _, indexer := range s.indexers {
		if err := indexer.index.Upsert(ctx, item(chunk)); err != nil && indexer.onError != nil {
			indexer.onError(ctx, fmt.Errorf("index chunk %q of document %q in %T: %w", chunk.ID, chunk.DocumentID, indexer.index, err))
		}
	}
}

func (s *Sources) remove(ctx context.Context, id string) {
	for _, indexer := range s.indexers {
		if err := indexer.index.Remove(ctx, id); err != nil && indexer.onError != nil {
			indexer.onError(ctx, fmt.Errorf("remove chunk %q from %T: %w", id, indexer.index, err))
		}
	}
}
