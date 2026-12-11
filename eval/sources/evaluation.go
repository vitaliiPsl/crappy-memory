package main

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	_ "modernc.org/sqlite"

	"github.com/vitaliipsl/crappy-memory/index/bm25"
	"github.com/vitaliipsl/crappy-memory/index/vector"
	"github.com/vitaliipsl/crappy-memory/index/vector/storage/inmemory"
	"github.com/vitaliipsl/crappy-memory/retrieval"
	"github.com/vitaliipsl/crappy-memory/source"
	"github.com/vitaliipsl/crappy-memory/source/chunking/recursive"
	"github.com/vitaliipsl/crappy-memory/source/storage/sqlite"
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

func evaluateDataset(ctx context.Context, corpus dataset, embedder vector.Embedder, chunkSize, limit int) ([]evaluation, error) {
	if limit <= 0 {
		return nil, errors.New("result limit must be positive")
	}

	directory, err := os.MkdirTemp("", "memory-sources-*")
	if err != nil {
		return nil, err
	}

	defer func() { _ = os.RemoveAll(directory) }()

	db, err := sql.Open("sqlite", filepath.Join(directory, "sources.db"))
	if err != nil {
		return nil, err
	}

	defer func() { _ = db.Close() }()

	db.SetMaxOpenConns(1)

	store, err := sqlite.New(db)
	if err != nil {
		return nil, err
	}

	chunker, err := recursive.New(recursive.WithSize(chunkSize))
	if err != nil {
		return nil, err
	}

	documents := make(map[string]string, len(corpus.Documents))
	for _, document := range corpus.Documents {
		created, err := source.New(store, chunker).Create(ctx, document.Scope, document.Content)
		if err != nil {
			return nil, err
		}

		documents[created.ID] = document.ID
	}

	keywords, err := bm25.New(source.Items(ctx, store))
	if err != nil {
		return nil, err
	}

	baseline, err := evaluate(ctx, "bm25", source.New(store, chunker, source.WithRetriever(keywords)), corpus.Queries, documents, limit)
	if err != nil {
		return nil, err
	}

	if embedder == nil {
		return []evaluation{baseline}, nil
	}

	semantic, err := vector.New(ctx, source.Items(ctx, store), inmemory.New(), embedder)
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
		report, err := evaluate(ctx, mode.name, source.New(store, chunker, source.WithRetriever(mode.retriever)), corpus.Queries, documents, limit)
		if err != nil {
			return nil, err
		}

		reports = append(reports, report)
	}

	return reports, nil
}

func evaluate(ctx context.Context, mode string, sources *source.Sources, queries []query, documents map[string]string, limit int) (evaluation, error) {
	report := evaluation{Mode: mode, Queries: make([]queryResult, 0, len(queries))}

	for _, query := range queries {
		result, err := searchQuery(ctx, sources, query, documents, limit)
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

func searchQuery(ctx context.Context, sources *source.Sources, query query, documents map[string]string, limit int) (queryResult, error) {
	results, err := sources.Search(ctx, query.Text, retrieval.WithScopes(query.Scopes...), retrieval.WithLimit(limit))
	if err != nil {
		return queryResult{}, err
	}

	chunks := make([]source.Chunk, 0, len(results))
	ids := make([]string, 0, len(results))

	for _, result := range results {
		chunk := result.Chunk
		if len(query.Scopes) != 0 && !slices.Contains(query.Scopes, chunk.Scope) {
			return queryResult{}, fmt.Errorf("chunk %q is outside the query's scopes", chunk.ID)
		}

		chunk.DocumentID = documents[chunk.DocumentID]
		chunks = append(chunks, chunk)
		ids = append(ids, chunk.DocumentID+":"+chunk.Location)
	}

	recall, precision, reciprocal := score(query.Relevant, chunks, limit)

	return queryResult{ID: query.ID, Retrieved: ids, Recall: recall, Precision: precision, Reciprocal: reciprocal}, nil
}

func score(relevant []passage, retrieved []source.Chunk, limit int) (float64, float64, float64) {
	found := make(map[int]bool)

	var (
		hits       int
		reciprocal float64
	)

	for rank, chunk := range retrieved[:min(limit, len(retrieved))] {
		matched := false

		for position, passage := range relevant {
			if passage.Document == chunk.DocumentID && strings.Contains(chunk.Content, passage.Quote) {
				found[position] = true
				matched = true
			}
		}

		if !matched {
			continue
		}

		hits++

		if reciprocal == 0 {
			reciprocal = 1 / float64(rank+1)
		}
	}

	return float64(len(found)) / float64(len(relevant)), float64(hits) / float64(limit), reciprocal
}
