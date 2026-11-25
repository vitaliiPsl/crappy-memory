package source

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/vitaliipsl/crappy-memory/retrieval"
)

var ErrRetrieverRequired = errors.New("source search requires a retriever")

type SearchResult struct {
	Chunk Chunk   `json:"chunk"`
	Score float64 `json:"score"`
}

type Sources struct {
	writes    sync.Mutex
	store     Store
	chunker   Chunker
	indexers  []indexer
	retriever retrieval.Retriever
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

func New(store Store, chunker Chunker, options ...Option) *Sources {
	s := &Sources{store: store, chunker: chunker}
	for _, option := range options {
		option(s)
	}

	return s
}

func (s *Sources) Put(ctx context.Context, id, scope, content string) (Document, error) {
	if strings.TrimSpace(id) == "" || strings.TrimSpace(scope) == "" {
		return Document{}, errors.New("source document ID and scope are required")
	}

	s.writes.Lock()
	defer s.writes.Unlock()

	existing, err := s.store.Get(ctx, id)
	if err != nil && !errors.Is(err, ErrNotFound) {
		return Document{}, err
	}

	found := err == nil
	if found && existing.Scope == scope && existing.Content == content && existing.Chunker == s.chunker.ID() {
		return existing, nil
	}

	passages, err := s.chunker.Chunk(content)
	if err != nil {
		return Document{}, fmt.Errorf("chunk source document %q: %w", id, err)
	}

	now := time.Now().UTC()

	document := Document{
		ID:        id,
		Scope:     scope,
		Content:   content,
		Chunker:   s.chunker.ID(),
		CreatedAt: now,
		UpdatedAt: now,
	}
	if found {
		document.CreatedAt = existing.CreatedAt
	}

	chunks := newChunks(document, passages)

	replaced, err := s.store.Put(ctx, document, chunks)
	if err != nil {
		return Document{}, err
	}

	s.reindex(ctx, chunks, replaced)

	return document, nil
}

func (s *Sources) Delete(ctx context.Context, id string) error {
	s.writes.Lock()
	defer s.writes.Unlock()

	removed, err := s.store.Delete(ctx, id)
	if err != nil {
		return err
	}

	for _, chunkID := range removed {
		s.remove(ctx, chunkID)
	}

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

func (s *Sources) reindex(ctx context.Context, chunks []Chunk, replaced []string) {
	previous := make(map[string]bool, len(replaced))
	for _, id := range replaced {
		previous[id] = true
	}

	for _, chunk := range chunks {
		if !previous[chunk.ID] {
			s.upsert(ctx, chunk)
		}

		delete(previous, chunk.ID)
	}

	for id := range previous {
		s.remove(ctx, id)
	}
}

func (s *Sources) upsert(ctx context.Context, chunk Chunk) {
	for _, indexer := range s.indexers {
		if err := indexer.index.Upsert(ctx, item(chunk)); err != nil {
			indexer.onError(ctx, fmt.Errorf("index chunk %q of document %q in %T: %w", chunk.ID, chunk.DocumentID, indexer.index, err))
		}
	}
}

func (s *Sources) remove(ctx context.Context, id string) {
	for _, indexer := range s.indexers {
		if err := indexer.index.Remove(ctx, id); err != nil {
			indexer.onError(ctx, fmt.Errorf("remove chunk %q from %T: %w", id, indexer.index, err))
		}
	}
}
