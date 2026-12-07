package ingestion

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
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

type fact struct {
	content  string
	chunkIDs []string
	known    []string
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
	facts, err := i.extract(ctx, document, window)
	if err != nil {
		return err
	}

	facts, err = i.deduplicate(ctx, document.Scope, facts)
	if err != nil {
		return err
	}

	for _, fact := range facts {
		if _, err := i.memory.Create(ctx, document.Scope, fact.content,
			memory.WithSource(document.ID),
			memory.WithMetadata(EvidenceKey, Evidence{DocumentVersion: document.Version, ChunkIDs: fact.chunkIDs}),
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
