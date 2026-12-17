package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	_ "modernc.org/sqlite"

	"github.com/vitaliipsl/crappy-memory/index/bm25"
	"github.com/vitaliipsl/crappy-memory/index/vector"
	"github.com/vitaliipsl/crappy-memory/index/vector/storage/inmemory"
	"github.com/vitaliipsl/crappy-memory/ingestion"
	"github.com/vitaliipsl/crappy-memory/memory"
	"github.com/vitaliipsl/crappy-memory/retrieval"
	"github.com/vitaliipsl/crappy-memory/source"
	"github.com/vitaliipsl/crappy-memory/source/chunking/recursive"
	sourcesqlite "github.com/vitaliipsl/crappy-memory/source/storage/sqlite"
	sqlitestore "github.com/vitaliipsl/crappy-memory/storage/sqlite"
)

type searchConfig struct {
	mode     string
	embedder vector.Embedder
}

type evaluation struct {
	Scenario   string       `json:"scenario"`
	Facts      int          `json:"facts"`
	Found      int          `json:"found"`
	Entries    int          `json:"entries"`
	Relevant   int          `json:"relevant"`
	Duplicates int          `json:"duplicates"`
	Matches    int          `json:"matches"`
	Supported  int          `json:"supported"`
	Outdated   int          `json:"outdated"`
	Calls      int          `json:"calls"`
	Missed     []string     `json:"missed,omitempty"`
	Remembered []remembered `json:"remembered,omitempty"`
}

type remembered struct {
	Content  string   `json:"content"`
	Facts    []string `json:"facts,omitempty"`
	Outdated []string `json:"outdated,omitempty"`
}

type countingModel struct {
	model ingestion.Model
	calls int
}

func (m *countingModel) Generate(ctx context.Context, system, prompt string, schema json.RawMessage) (string, error) {
	m.calls++

	return m.model.Generate(ctx, system, prompt, schema)
}

func evaluateScenario(ctx context.Context, scenario scenario, model ingestion.Model, search searchConfig, chunkSize, windowSize int) (evaluation, error) {
	directory, err := os.MkdirTemp("", "memory-ingestion-*")
	if err != nil {
		return evaluation{}, err
	}

	defer func() { _ = os.RemoveAll(directory) }()

	db, err := sql.Open("sqlite", filepath.Join(directory, "context.db"))
	if err != nil {
		return evaluation{}, err
	}

	defer func() { _ = db.Close() }()

	db.SetMaxOpenConns(1)

	var failure error

	onError := func(_ context.Context, err error) {
		failure = errors.Join(failure, err)
	}

	entryStore, err := sqlitestore.New(db)
	if err != nil {
		return evaluation{}, err
	}

	memories, err := openMemory(ctx, entryStore, search, onError)
	if err != nil {
		return evaluation{}, err
	}

	counter := &countingModel{model: model}

	ingestor, err := ingestion.New(memories, counter, ingestion.WithWindowSize(windowSize))
	if err != nil {
		return evaluation{}, err
	}

	sourceStore, err := sourcesqlite.New(db)
	if err != nil {
		return evaluation{}, err
	}

	chunker, err := recursive.New(recursive.WithSize(chunkSize))
	if err != nil {
		return evaluation{}, err
	}

	sources := source.New(sourceStore, chunker, source.WithIngestor(ingestor, onError))

	documents := make(map[string]source.Document)

	for _, step := range scenario.Steps {
		if err := write(ctx, sources, scenario.Scope, step, documents); err != nil {
			return evaluation{}, err
		}

		if failure != nil {
			return evaluation{}, fmt.Errorf("ingest %s: %w", step.Document, failure)
		}
	}

	contents := make(map[string]string, len(documents))
	for _, document := range documents {
		contents[document.ID] = document.Content
	}

	entries, err := list(ctx, memories, scenario.Scope)
	if err != nil {
		return evaluation{}, err
	}

	result, err := score(scenario, entries, contents)
	if err != nil {
		return evaluation{}, err
	}

	result.Calls = counter.calls

	return result, nil
}

func openMemory(ctx context.Context, store memory.Store, search searchConfig, onError func(context.Context, error)) (*memory.Memory, error) {
	var semantic *vector.Index
	if search.embedder != nil {
		var err error

		semantic, err = vector.New(ctx, memory.Items(ctx, store), inmemory.New(), search.embedder)
		if err != nil {
			return nil, err
		}

		if search.mode == "vector" {
			return memory.New(store, memory.WithIndexer(semantic, onError), memory.WithRetriever(semantic)), nil
		}
	}

	keywords, err := bm25.New(memory.Items(ctx, store))
	if err != nil {
		return nil, err
	}

	if semantic == nil {
		return memory.New(store, memory.WithIndexer(keywords, onError), memory.WithRetriever(keywords)), nil
	}

	rrf, err := retrieval.NewRRF()
	if err != nil {
		return nil, err
	}

	hybrid, err := retrieval.NewPipeline(retrieval.WithRetrievers(keywords, semantic), retrieval.WithMerger(rrf))
	if err != nil {
		return nil, err
	}

	return memory.New(store,
		memory.WithIndexer(keywords, onError),
		memory.WithIndexer(semantic, onError),
		memory.WithRetriever(hybrid),
	), nil
}

func write(ctx context.Context, sources *source.Sources, scope string, step step, documents map[string]source.Document) error {
	current, exists := documents[step.Document]

	if step.Delete {
		delete(documents, step.Document)

		return sources.Delete(ctx, current.ID, current.Version)
	}

	var (
		document source.Document
		err      error
	)

	if exists {
		document, err = sources.Update(ctx, current.ID, current.Version, step.Content)
	} else {
		document, err = sources.Create(ctx, scope, step.Content, source.WithMetadata("path", step.Document))
	}

	if err != nil {
		return err
	}

	documents[step.Document] = document

	return nil
}

func list(ctx context.Context, memories *memory.Memory, scope string) ([]memory.Entry, error) {
	var entries []memory.Entry

	filter := memory.Filter{Scopes: []string{scope}}

	for {
		page, err := memories.List(ctx, filter)
		if err != nil {
			return nil, err
		}

		entries = append(entries, page.Entries...)

		if page.NextID == "" {
			return entries, nil
		}

		filter.AfterID = page.NextID
	}
}

func score(scenario scenario, entries []memory.Entry, contents map[string]string) (evaluation, error) {
	result := evaluation{Scenario: scenario.ID, Facts: len(scenario.Facts), Entries: len(entries)}
	matches := make(map[string]int, len(scenario.Facts))

	for _, entry := range entries {
		var evidence []ingestion.Evidence
		if err := json.Unmarshal(entry.Metadata[ingestion.EvidenceKey], &evidence); err != nil {
			return evaluation{}, fmt.Errorf("decode evidence of %q: %w", entry.Content, err)
		}

		item := remembered{Content: entry.Content}

		for _, fact := range scenario.Facts {
			if !fact.matches(entry.Content) {
				continue
			}

			item.Facts = append(item.Facts, fact.ID)
			matches[fact.ID]++
			result.Matches++

			if supported(evidence, contents, fact.Quote) {
				result.Supported++
			}
		}

		for _, fact := range scenario.Outdated {
			if fact.matches(entry.Content) {
				item.Outdated = append(item.Outdated, fact.ID)
			}
		}

		if len(item.Facts) > 0 {
			result.Relevant++
		}

		if len(item.Outdated) > 0 {
			result.Outdated++
		}

		result.Remembered = append(result.Remembered, item)
	}

	for _, fact := range scenario.Facts {
		if count := matches[fact.ID]; count > 0 {
			result.Found++
			result.Duplicates += count - 1
		} else {
			result.Missed = append(result.Missed, fact.ID)
		}
	}

	return result, nil
}

func supported(evidence []ingestion.Evidence, contents map[string]string, expected string) bool {
	expected = normalize(expected)

	for _, support := range evidence {
		content := normalize(contents[support.DocumentID])
		matched := false

		for _, quote := range support.Quotes {
			quote = normalize(quote)
			if quote == "" || !strings.Contains(content, quote) {
				matched = false

				break
			}

			matched = matched || strings.Contains(quote, expected)
		}

		if matched {
			return true
		}
	}

	return false
}

func normalize(text string) string {
	return strings.ToLower(strings.Join(strings.Fields(strings.ReplaceAll(text, "`", "")), " "))
}

func sum(evaluations []evaluation) evaluation {
	total := evaluation{Scenario: "total"}
	for _, evaluation := range evaluations {
		total.Facts += evaluation.Facts
		total.Found += evaluation.Found
		total.Entries += evaluation.Entries
		total.Relevant += evaluation.Relevant
		total.Duplicates += evaluation.Duplicates
		total.Matches += evaluation.Matches
		total.Supported += evaluation.Supported
		total.Outdated += evaluation.Outdated
		total.Calls += evaluation.Calls
	}

	return total
}

func ratio(part, whole int) float64 {
	if whole == 0 {
		return 0
	}

	return float64(part) / float64(whole)
}
