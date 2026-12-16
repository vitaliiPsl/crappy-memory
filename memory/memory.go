package memory

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/vitaliipsl/crappy-memory/keylock"
	"github.com/vitaliipsl/crappy-memory/metadata"
	"github.com/vitaliipsl/crappy-memory/retrieval"
)

var ErrRetrieverRequired = errors.New("memory search requires a retriever")

type SearchResult struct {
	Entry Entry   `json:"entry"`
	Score float64 `json:"score"`
}

type indexer struct {
	index   retrieval.Indexer
	onError func(context.Context, error)
}

type Option func(*Memory)

func WithIndexer(index retrieval.Indexer, onError func(context.Context, error)) Option {
	return func(m *Memory) {
		m.indexers = append(m.indexers, indexer{index: index, onError: onError})
	}
}

func WithRetriever(retriever retrieval.Retriever) Option {
	return func(m *Memory) {
		m.retriever = retriever
	}
}

type Memory struct {
	locks *keylock.Locker

	store     Store
	indexers  []indexer
	retriever retrieval.Retriever
}

func New(store Store, options ...Option) *Memory {
	m := &Memory{
		store: store,
		locks: keylock.New(),
	}
	for _, option := range options {
		option(m)
	}

	return m
}

func (m *Memory) Metadata(entry Entry) *metadata.Store {
	return m.store.Metadata(entry)
}

func (m *Memory) Create(ctx context.Context, scope, content string, options ...EntryOption) (Entry, error) {
	if strings.TrimSpace(scope) == "" || strings.TrimSpace(content) == "" {
		return Entry{}, errors.New("memory scope and content are required")
	}

	now := time.Now().UTC()

	entry := Entry{
		ID:        uuid.Must(uuid.NewV7()).String(),
		Scope:     scope,
		Content:   content,
		CreatedAt: now,
		UpdatedAt: now,
		Version:   1,
	}

	if err := applyEntryOptions(&entry, options); err != nil {
		return Entry{}, err
	}

	var indexCallbacks []func()

	err := m.locks.With(ctx, entry.ID, func() error {
		if err := m.store.Create(ctx, entry); err != nil {
			return err
		}

		indexCallbacks = m.indexEntry(ctx, entry)

		return nil
	})
	if err != nil {
		return Entry{}, err
	}

	m.reportErrors(indexCallbacks)

	return entry, nil
}

func (m *Memory) Update(ctx context.Context, id string, expectedVersion uint64, content string, options ...EntryOption) (Entry, error) {
	if strings.TrimSpace(content) == "" {
		return Entry{}, errors.New("memory content is required")
	}

	var (
		entry          Entry
		indexCallbacks []func()
	)

	err := m.locks.With(ctx, id, func() error {
		current, err := m.store.Get(ctx, id)
		if err != nil {
			return err
		}

		previous := current.Metadata.Clone()
		if err := applyEntryOptions(&current, options); err != nil {
			return err
		}

		current.Content = content
		current.UpdatedAt = time.Now().UTC()
		current.Version = expectedVersion + 1

		if err := m.store.Update(ctx, current, expectedVersion, previous); err != nil {
			return err
		}

		entry = current
		indexCallbacks = m.indexEntry(ctx, entry)

		return nil
	})

	m.reportErrors(indexCallbacks)

	return entry, err
}

func (m *Memory) Delete(ctx context.Context, id string, expectedVersion uint64, expected ...metadata.Values) error {
	var indexCallbacks []func()

	err := m.locks.With(ctx, id, func() error {
		err := m.store.Delete(ctx, id, expectedVersion, expected...)
		if err != nil && !errors.Is(err, ErrNotFound) {
			return err
		}

		indexCallbacks = m.removeFromIndexes(ctx, id)

		return err
	})

	m.reportErrors(indexCallbacks)

	return err
}

func (m *Memory) Get(ctx context.Context, id string) (Entry, error) {
	return m.store.Get(ctx, id)
}

func (m *Memory) List(ctx context.Context, filter Filter) (Page, error) {
	return m.store.List(ctx, filter)
}

func (m *Memory) Search(ctx context.Context, text string, options ...retrieval.QueryOption) ([]SearchResult, error) {
	if m.retriever == nil {
		return nil, ErrRetrieverRequired
	}

	query := retrieval.NewQuery(text, options...)

	candidates, err := m.retriever.Retrieve(ctx, query)
	if err != nil {
		return nil, fmt.Errorf("retrieve memory candidates: %w", err)
	}

	if len(candidates) == 0 {
		return []SearchResult{}, nil
	}

	entries, err := m.loadCandidates(ctx, candidates)
	if err != nil {
		return nil, err
	}

	results := make([]SearchResult, 0, len(candidates))
	for _, candidate := range candidates {
		entry, found := entries[candidate.ID]
		if !found || (candidate.Version != 0 && candidate.Version != entry.Version) || !query.MatchesFilters(entry.ID, entry.Scope) {
			continue
		}

		delete(entries, candidate.ID)
		results = append(results, SearchResult{
			Entry: entry,
			Score: candidate.Score,
		})
	}

	return results, nil
}

func (m *Memory) indexEntry(ctx context.Context, entry Entry) []func() {
	var callbacks []func()

	for _, indexer := range m.indexers {
		if err := indexer.index.Upsert(ctx, item(entry)); err != nil && indexer.onError != nil {
			failure := fmt.Errorf("index memory %q at version %d in %T: %w", entry.ID, entry.Version, indexer.index, err)

			callbacks = append(callbacks, func() { indexer.onError(ctx, failure) })
		}
	}

	return callbacks
}

func (m *Memory) removeFromIndexes(ctx context.Context, id string) []func() {
	var callbacks []func()

	for _, indexer := range m.indexers {
		if err := indexer.index.Remove(ctx, id); err != nil && indexer.onError != nil {
			failure := fmt.Errorf("remove memory %q from %T: %w", id, indexer.index, err)

			callbacks = append(callbacks, func() { indexer.onError(ctx, failure) })
		}
	}

	return callbacks
}

func (m *Memory) loadCandidates(ctx context.Context, candidates []retrieval.Candidate) (map[string]Entry, error) {
	ids := make([]string, len(candidates))
	for position, candidate := range candidates {
		ids[position] = candidate.ID
	}

	page, err := m.store.List(ctx, Filter{IDs: ids, Limit: len(ids)})
	if err != nil {
		return nil, fmt.Errorf("load memory candidates: %w", err)
	}

	entries := make(map[string]Entry, len(page.Entries))
	for _, entry := range page.Entries {
		entries[entry.ID] = entry
	}

	return entries, nil
}

func (m *Memory) reportErrors(indexCallbacks []func()) {
	for _, report := range indexCallbacks {
		report()
	}
}
