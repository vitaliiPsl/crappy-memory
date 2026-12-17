package ingestion

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/vitaliipsl/crappy-memory/keylock"
	"github.com/vitaliipsl/crappy-memory/memory"
	"github.com/vitaliipsl/crappy-memory/metadata"
	"github.com/vitaliipsl/crappy-memory/retrieval"
	"github.com/vitaliipsl/crappy-memory/source"
)

var _ source.Ingestor = (*Ingestor)(nil)

const (
	DefaultWindowSize = 12000
	nearbyGap         = 2
)

const EvidenceKey = "evidence"

// Evidence is one independent justification for a fact. All its quotes are required.
type Evidence struct {
	DocumentID string   `json:"document_id"`
	Quotes     []string `json:"quotes"`
}

func (e Evidence) sameAs(other Evidence) bool {
	if e.DocumentID != other.DocumentID || len(e.Quotes) != len(other.Quotes) {
		return false
	}

	for _, quote := range e.Quotes {
		if !slices.Contains(other.Quotes, quote) {
			return false
		}
	}

	return true
}

func (e Evidence) supportedBy(text string) bool {
	for _, quote := range e.Quotes {
		if !containsQuote(text, quote) {
			return false
		}
	}

	return len(e.Quotes) > 0
}

type Memory interface {
	Metadata(entry memory.Entry) *metadata.Store

	Create(ctx context.Context, scope, content string, options ...memory.EntryOption) (memory.Entry, error)
	Delete(ctx context.Context, id string, expectedVersion uint64, expected ...metadata.Values) error
	Get(ctx context.Context, id string) (memory.Entry, error)
	List(ctx context.Context, filter memory.Filter) (memory.Page, error)
	Search(ctx context.Context, text string, options ...retrieval.QueryOption) ([]memory.SearchResult, error)
}

type Model interface {
	Generate(ctx context.Context, system, prompt string, schema json.RawMessage) (string, error)
}

type Option func(*Ingestor)

func WithWindowSize(size int) Option {
	return func(ingestor *Ingestor) {
		ingestor.windowSize = size
	}
}

type Ingestor struct {
	windowSize int

	memory Memory
	model  Model
	locks  *keylock.Locker
}

func New(memory Memory, model Model, options ...Option) (*Ingestor, error) {
	ingestor := &Ingestor{
		windowSize: DefaultWindowSize,
		memory:     memory,
		model:      model,
		locks:      keylock.New(),
	}
	for _, option := range options {
		option(ingestor)
	}

	if ingestor.windowSize <= 0 {
		return nil, errors.New("window size must be positive")
	}

	return ingestor, nil
}

func (i *Ingestor) Ingest(ctx context.Context, document source.Document, chunks, added []source.Chunk) error {
	return i.locks.With(ctx, document.Scope, func() error {
		return i.ingest(ctx, document, chunks, added)
	})
}

func (i *Ingestor) ingest(ctx context.Context, document source.Document, chunks, added []source.Chunk) error {
	if err := i.invalidate(ctx, document, chunks); err != nil {
		return err
	}

	for _, window := range i.splitIntoWindows(chunks, added) {
		if err := i.learn(ctx, document, withContext(chunks, window), window); err != nil {
			return err
		}
	}

	return nil
}

func (i *Ingestor) learn(ctx context.Context, document source.Document, passages, added []source.Chunk) error {
	facts, err := i.extractFacts(ctx, document, passages, added)
	if err != nil {
		return err
	}

	matches, err := i.deduplicateFacts(ctx, document.Scope, facts)
	if err != nil {
		return err
	}

	return i.rememberFacts(ctx, document.Scope, matches)
}

func (i *Ingestor) rememberFacts(ctx context.Context, scope string, matches []factMatch) error {
	for _, match := range matches {
		if match.duplicateOf != "" {
			if err := i.addEvidence(ctx, match.duplicateOf, match.evidence); err != nil {
				return err
			}

			continue
		}

		if _, err := i.memory.Create(ctx, scope, match.content, memory.WithMetadata(EvidenceKey, match.evidence)); err != nil {
			return fmt.Errorf("remember fact: %w", err)
		}
	}

	return nil
}

func (i *Ingestor) addEvidence(ctx context.Context, id string, added []Evidence) error {
	entry, err := i.memory.Get(ctx, id)
	if err != nil {
		return fmt.Errorf("get memory %q: %w", id, err)
	}

	evidence, err := decodeEvidence(entry)
	if err != nil {
		return err
	}

	if len(evidence) == 0 {
		return nil
	}

	merged := appendUniqueEvidence(evidence, added)
	if len(merged) == len(evidence) {
		return nil
	}

	return i.updateEvidence(ctx, entry, merged)
}

func (i *Ingestor) invalidate(ctx context.Context, document source.Document, chunks []source.Chunk) error {
	text := joinContents(chunks)
	filter := memory.Filter{Scopes: []string{document.Scope}}

	for {
		page, err := i.memory.List(ctx, filter)
		if err != nil {
			return fmt.Errorf("list memories: %w", err)
		}

		for _, entry := range page.Entries {
			if err := i.revalidateEvidence(ctx, entry, document.ID, text); err != nil {
				return err
			}
		}

		if page.NextID == "" {
			return nil
		}

		filter.AfterID = page.NextID
	}
}

func (i *Ingestor) revalidateEvidence(ctx context.Context, entry memory.Entry, documentID, text string) error {
	evidence, err := decodeEvidence(entry)
	if err != nil {
		return err
	}

	remaining := slices.DeleteFunc(evidence, func(support Evidence) bool {
		return support.DocumentID == documentID && !support.supportedBy(text)
	})
	if len(remaining) == len(evidence) {
		return nil
	}

	if len(remaining) == 0 {
		if err := i.memory.Delete(ctx, entry.ID, entry.Version, entry.Metadata); err != nil {
			return fmt.Errorf("delete memory %q: %w", entry.ID, err)
		}

		return nil
	}

	return i.updateEvidence(ctx, entry, remaining)
}

func (i *Ingestor) updateEvidence(ctx context.Context, entry memory.Entry, evidence []Evidence) error {
	if err := i.memory.Metadata(entry).Update(ctx, EvidenceKey, evidence); err != nil {
		return fmt.Errorf("update evidence of memory %q: %w", entry.ID, err)
	}

	return nil
}

func decodeEvidence(entry memory.Entry) ([]Evidence, error) {
	data, found := entry.Metadata[EvidenceKey]
	if !found {
		return nil, nil
	}

	var evidence []Evidence
	if err := json.Unmarshal(data, &evidence); err != nil {
		return nil, fmt.Errorf("decode evidence of memory %q: %w", entry.ID, err)
	}

	return evidence, nil
}

func appendUniqueEvidence(evidence, added []Evidence) []Evidence {
	for _, support := range added {
		if !slices.ContainsFunc(evidence, support.sameAs) {
			evidence = append(evidence, support)
		}
	}

	return evidence
}

func joinContents(chunks []source.Chunk) string {
	contents := make([]string, len(chunks))
	for position, chunk := range chunks {
		contents[position] = chunk.Content
	}

	return strings.Join(contents, "\n")
}
