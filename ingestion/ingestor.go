package ingestion

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/vitaliipsl/crappy-memory/memory"
	"github.com/vitaliipsl/crappy-memory/retrieval"
	"github.com/vitaliipsl/crappy-memory/source"
)

var _ source.Ingestor = (*Ingestor)(nil)

const (
	DefaultWindowSize = 6000
	EvidenceKey       = "evidence"
)

type Memory interface {
	Create(ctx context.Context, scope, content string, options ...memory.EntryOption) (memory.Entry, error)
	Search(ctx context.Context, text string, options ...retrieval.QueryOption) ([]memory.SearchResult, error)
}

type Model interface {
	Generate(ctx context.Context, system, prompt string, schema json.RawMessage) (string, error)
}

type Evidence struct {
	DocumentVersion uint64   `json:"document_version"`
	ChunkIDs        []string `json:"chunk_ids"`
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

func (i *Ingestor) Ingest(ctx context.Context, document source.Document, chunks []source.Chunk) error {
	for _, window := range i.windows(chunks) {
		if err := i.learn(ctx, document, window); err != nil {
			return err
		}
	}

	return nil
}

func (i *Ingestor) learn(ctx context.Context, document source.Document, window []source.Chunk) error {
	related, err := i.memory.Search(ctx, text(window), retrieval.WithScopes(document.Scope))
	if err != nil {
		return fmt.Errorf("search related memories: %w", err)
	}

	request, err := prompt(document, window, related)
	if err != nil {
		return err
	}

	response, err := i.model.Generate(ctx, instructions, request, schema)
	if err != nil {
		return fmt.Errorf("extract facts: %w", err)
	}

	facts, err := decode(response)
	if err != nil {
		return err
	}

	for _, fact := range facts {
		chunkIDs := cited(window, fact.Passages)
		if strings.TrimSpace(fact.Content) == "" || len(chunkIDs) == 0 {
			continue
		}

		if _, err := i.memory.Create(ctx, document.Scope, fact.Content,
			memory.WithSource(document.ID),
			memory.WithMetadata(EvidenceKey, Evidence{DocumentVersion: document.Version, ChunkIDs: chunkIDs}),
		); err != nil {
			return fmt.Errorf("remember fact: %w", err)
		}
	}

	return nil
}

func (i *Ingestor) windows(chunks []source.Chunk) [][]source.Chunk {
	var (
		windows [][]source.Chunk
		size    int
	)

	for _, chunk := range chunks {
		length := utf8.RuneCountInString(chunk.Content)
		if last := len(windows) - 1; last >= 0 && size+length <= i.windowSize {
			windows[last] = append(windows[last], chunk)
			size += length

			continue
		}

		windows = append(windows, []source.Chunk{chunk})
		size = length
	}

	return windows
}

func text(window []source.Chunk) string {
	contents := make([]string, len(window))
	for position, chunk := range window {
		contents[position] = chunk.Content
	}

	return strings.Join(contents, "\n\n")
}

func cited(window []source.Chunk, passages []int) []string {
	var ids []string

	for _, passage := range passages {
		if passage < 1 || passage > len(window) {
			continue
		}

		if id := window[passage-1].ID; !slices.Contains(ids, id) {
			ids = append(ids, id)
		}
	}

	return ids
}
