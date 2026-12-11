package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"

	"github.com/vitaliipsl/crappy-memory/index/bm25"
	"github.com/vitaliipsl/crappy-memory/index/vector"
	"github.com/vitaliipsl/crappy-memory/index/vector/storage/inmemory"
	"github.com/vitaliipsl/crappy-memory/memory"
	"github.com/vitaliipsl/crappy-memory/retrieval"
	jsonstore "github.com/vitaliipsl/crappy-memory/storage/json"
)

type evaluation struct {
	Mode      string        `json:"mode"`
	Recall    float64       `json:"recall"`
	Precision float64       `json:"precision"`
	MRR       float64       `json:"mrr"`
	Queries   []queryResult `json:"queries"`
}

type queryResult struct {
	ID         string   `json:"id"`
	Retrieved  []string `json:"retrieved"`
	Recall     float64  `json:"recall"`
	Precision  float64  `json:"precision"`
	Reciprocal float64  `json:"reciprocal"`
}

func evaluateDataset(ctx context.Context, corpus dataset, embedder vector.Embedder, limit int) ([]evaluation, error) {
	if limit <= 0 {
		return nil, errors.New("result limit must be positive")
	}

	directory, err := os.MkdirTemp("", "memory-retrieval-*")
	if err != nil {
		return nil, err
	}

	defer func() { _ = os.RemoveAll(directory) }()

	store, err := jsonstore.New(filepath.Join(directory, "entries.json"))
	if err != nil {
		return nil, err
	}

	memories := memory.New(store)
	for _, entry := range corpus.Entries {
		if _, err := memories.Create(ctx, entry.Scope, entry.Content, memory.WithSource(entry.ID)); err != nil {
			return nil, err
		}
	}

	keywords, err := bm25.New(memory.Items(ctx, store))
	if err != nil {
		return nil, err
	}

	baseline, err := evaluate(ctx, "bm25", memory.New(store, memory.WithRetriever(keywords)), corpus.Queries, limit)
	if err != nil {
		return nil, err
	}

	if embedder == nil {
		return []evaluation{baseline}, nil
	}

	semantic, err := vector.New(ctx, memory.Items(ctx, store), inmemory.New(), embedder)
	if err != nil {
		return nil, err
	}

	rrf, err := retrieval.NewRRF()
	if err != nil {
		return nil, err
	}

	hybrid, err := retrieval.NewPipeline(retrieval.WithRetrievers(keywords, semantic), retrieval.WithMerger(rrf))
	if err != nil {
		return nil, err
	}

	reports := []evaluation{baseline}
	for _, mode := range []struct {
		name      string
		retriever retrieval.Retriever
	}{
		{name: "vector", retriever: semantic},
		{name: "hybrid", retriever: hybrid},
	} {
		report, err := evaluate(ctx, mode.name, memory.New(store, memory.WithRetriever(mode.retriever)), corpus.Queries, limit)
		if err != nil {
			return nil, err
		}

		reports = append(reports, report)
	}

	return reports, nil
}

func evaluate(ctx context.Context, mode string, memories *memory.Memory, queries []query, limit int) (evaluation, error) {
	report := evaluation{Mode: mode, Queries: make([]queryResult, 0, len(queries))}

	for _, query := range queries {
		result, err := searchQuery(ctx, memories, query, limit)
		if err != nil {
			return evaluation{}, fmt.Errorf("%s query %q: %w", mode, query.ID, err)
		}

		report.Queries = append(report.Queries, result)
		report.Recall += result.Recall
		report.Precision += result.Precision
		report.MRR += result.Reciprocal
	}

	report.Recall /= float64(len(queries))
	report.Precision /= float64(len(queries))
	report.MRR /= float64(len(queries))

	return report, nil
}

func searchQuery(ctx context.Context, memories *memory.Memory, query query, limit int) (queryResult, error) {
	results, err := memories.Search(ctx, query.Text, retrieval.WithScopes(query.Scopes...), retrieval.WithLimit(limit))
	if err != nil {
		return queryResult{}, err
	}

	ids := make([]string, 0, len(results))
	for _, result := range results {
		if len(query.Scopes) != 0 && !slices.Contains(query.Scopes, result.Entry.Scope) {
			return queryResult{}, fmt.Errorf("entry %q is outside the query's scopes", result.Entry.Source)
		}

		ids = append(ids, result.Entry.Source)
	}

	recall, precision, reciprocal := score(query.Relevant, ids, limit)

	return queryResult{ID: query.ID, Retrieved: ids, Recall: recall, Precision: precision, Reciprocal: reciprocal}, nil
}

func score(relevant, retrieved []string, limit int) (float64, float64, float64) {
	seen := make(map[string]bool)

	var reciprocal float64
	for rank, id := range retrieved[:min(limit, len(retrieved))] {
		if !slices.Contains(relevant, id) {
			continue
		}

		seen[id] = true

		if reciprocal == 0 {
			reciprocal = 1 / float64(rank+1)
		}
	}

	return float64(len(seen)) / float64(len(relevant)), float64(len(seen)) / float64(limit), reciprocal
}
