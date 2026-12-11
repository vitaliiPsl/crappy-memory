package ingestion

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/vitaliipsl/crappy-memory/memory"
	"github.com/vitaliipsl/crappy-memory/retrieval"
	"github.com/vitaliipsl/crappy-memory/source"
)

var _ source.Ingestor = (*Ingestor)(nil)

const (
	DefaultWindowSize = 12000
	nearbyGap         = 2
)

const EvidenceKey = "evidence"

type Evidence struct {
	DocumentID string   `json:"document_id"`
	Quotes     []string `json:"quotes"`
}

type Memory interface {
	Create(ctx context.Context, scope, content string, options ...memory.EntryOption) (memory.Entry, error)
	Update(ctx context.Context, id string, expectedVersion uint64, content string, options ...memory.EntryOption) (memory.Entry, error)
	Delete(ctx context.Context, id string, expectedVersion uint64) error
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
}

func New(memory Memory, model Model, options ...Option) (*Ingestor, error) {
	ingestor := &Ingestor{
		windowSize: DefaultWindowSize,
		memory:     memory,
		model:      model,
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
	for _, window := range i.splitIntoWindows(chunks, added) {
		if err := i.learn(ctx, document, withContext(chunks, window), window); err != nil {
			return err
		}
	}

	return i.dropStaleEvidence(ctx, document, chunks)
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

	return i.rememberFacts(ctx, document, matches)
}

func (i *Ingestor) rememberFacts(ctx context.Context, document source.Document, matches []factMatch) error {
	for _, match := range matches {
		if match.duplicateOf != "" {
			if err := i.addEvidence(ctx, match.duplicateOf, document.ID, match.quotes); err != nil {
				return err
			}

			continue
		}

		if _, err := i.memory.Create(ctx, document.Scope, match.content,
			memory.WithMetadata(EvidenceKey, []Evidence{{DocumentID: document.ID, Quotes: match.quotes}}),
		); err != nil {
			return fmt.Errorf("remember fact: %w", err)
		}
	}

	return nil
}

func (i *Ingestor) addEvidence(ctx context.Context, id, documentID string, quotes []string) error {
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

	record := indexOfDocument(evidence, documentID)
	if record < 0 {
		evidence = append(evidence, Evidence{DocumentID: documentID})
		record = len(evidence) - 1
	}

	merged := appendUniqueQuotes(evidence[record].Quotes, quotes)
	if len(merged) == len(evidence[record].Quotes) {
		return nil
	}

	evidence[record].Quotes = merged

	return i.updateEvidence(ctx, entry, evidence)
}

func (i *Ingestor) dropStaleEvidence(ctx context.Context, document source.Document, chunks []source.Chunk) error {
	text := joinContents(chunks)
	filter := memory.Filter{Scopes: []string{document.Scope}}

	for {
		page, err := i.memory.List(ctx, filter)
		if err != nil {
			return fmt.Errorf("list memories: %w", err)
		}

		for _, entry := range page.Entries {
			if err := i.dropStaleQuotes(ctx, entry, document.ID, text); err != nil {
				return err
			}
		}

		if page.NextID == "" {
			return nil
		}

		filter.AfterID = page.NextID
	}
}

func (i *Ingestor) dropStaleQuotes(ctx context.Context, entry memory.Entry, documentID, text string) error {
	evidence, err := decodeEvidence(entry)
	if err != nil {
		return err
	}

	record := indexOfDocument(evidence, documentID)
	if record < 0 {
		return nil
	}

	quotes := slices.DeleteFunc(slices.Clone(evidence[record].Quotes), func(quote string) bool {
		return !containsQuote(text, quote)
	})
	if len(quotes) == len(evidence[record].Quotes) {
		return nil
	}

	evidence[record].Quotes = quotes
	evidence = slices.DeleteFunc(evidence, func(support Evidence) bool {
		return len(support.Quotes) == 0
	})

	if len(evidence) == 0 {
		if err := i.memory.Delete(ctx, entry.ID, entry.Version); err != nil {
			return fmt.Errorf("delete memory %q: %w", entry.ID, err)
		}

		return nil
	}

	return i.updateEvidence(ctx, entry, evidence)
}

func (i *Ingestor) updateEvidence(ctx context.Context, entry memory.Entry, evidence []Evidence) error {
	if _, err := i.memory.Update(ctx, entry.ID, entry.Version, entry.Content, memory.WithMetadata(EvidenceKey, evidence)); err != nil {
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

func indexOfDocument(evidence []Evidence, documentID string) int {
	return slices.IndexFunc(evidence, func(support Evidence) bool { return support.DocumentID == documentID })
}

func appendUniqueQuotes(quotes, added []string) []string {
	for _, quote := range added {
		if !slices.Contains(quotes, quote) {
			quotes = append(quotes, quote)
		}
	}

	return quotes
}

func joinContents(chunks []source.Chunk) string {
	contents := make([]string, len(chunks))
	for position, chunk := range chunks {
		contents[position] = chunk.Content
	}

	return strings.Join(contents, "\n")
}
